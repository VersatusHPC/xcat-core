// Package lease keeps the xcat-k8s admission lock and the maintenance records in
// Kubernetes Lease objects (coordination.k8s.io/v1), so that every management node that
// manages the same cluster sees them.
package lease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/VersatusHPC/xcat-k8s/lifecycle"
)

// Store errors.
var (
	ErrNotFound = errors.New("lease not found")
	ErrExists   = errors.New("lease already exists")
	ErrConflict = errors.New("lease changed since it was read")
)

// Lease is the part of a Lease object that xcat-k8s uses.
type Lease struct {
	Name        string
	Holder      string
	Renew       time.Time
	Duration    int // seconds
	RV          string
	Labels      map[string]string
	Annotations map[string]string
}

// Store reads and writes Lease objects. Update fails with ErrConflict when the object
// changed after it was read (compare-and-swap on the resourceVersion).
type Store interface {
	Get(ctx context.Context, name string) (*Lease, error)
	Create(ctx context.Context, l *Lease) error
	Update(ctx context.Context, l *Lease) error
	Delete(ctx context.Context, name string) error
	List(ctx context.Context, selector string) ([]Lease, error)
}

// Names, labels and annotations.
const (
	AdmissionLease = "xcat-k8s-admission"
	NodePrefix     = "xcat-k8s-node-"
	Label          = "xcat-k8s/maintenance"
	Namespace      = "xcat-k8s-system"
	annKind        = "xcat-k8s/kind"
	annParked      = "xcat-k8s/parked"
	annNode        = "xcat-k8s/node"
)

// Coordinator implements lifecycle.Coordinator with Leases.
type Coordinator struct {
	Store Store
	Host  string        // management node name, written to each record
	ID    string        // holder of the admission lock: host and pid
	TTL   time.Duration // a lock older than this is free
	Wait  time.Duration // how long Lock waits for a held lock
	Now   func() time.Time
	Sleep func(time.Duration)
}

var _ lifecycle.Coordinator = (*Coordinator)(nil)

func (c *Coordinator) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Coordinator) sleep(ctx context.Context, d time.Duration) {
	if c.Sleep != nil {
		c.Sleep(d)
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

// Lock takes the admission lease. The lease is free when it has no holder or when its
// holder has not renewed it within its duration; a holder that died is replaced that way.
// Every write is a create or a compare-and-swap, so two callers never both win.
func (c *Coordinator) Lock(ctx context.Context) (func(), error) {
	ttl := int(c.TTL.Seconds())
	if ttl < 1 {
		ttl = 30
	}
	deadline := c.now().Add(c.Wait)
	for {
		l, err := c.Store.Get(ctx, AdmissionLease)
		holder := ""
		switch {
		case errors.Is(err, ErrNotFound):
			err = c.Store.Create(ctx, &Lease{Name: AdmissionLease, Holder: c.ID, Renew: c.now(), Duration: ttl})
			if err == nil {
				return c.unlock, nil
			}
			if !errors.Is(err, ErrExists) {
				return nil, fmt.Errorf("admission lease: %w", err)
			}
		case err != nil:
			return nil, fmt.Errorf("admission lease: %w", err)
		case l.Holder == "" || l.Holder == c.ID || c.now().After(l.Renew.Add(time.Duration(l.Duration)*time.Second)):
			l.Holder, l.Renew, l.Duration = c.ID, c.now(), ttl
			err = c.Store.Update(ctx, l)
			if err == nil {
				return c.unlock, nil
			}
			if !errors.Is(err, ErrConflict) && !errors.Is(err, ErrNotFound) {
				return nil, fmt.Errorf("admission lease: %w", err)
			}
		default:
			holder = l.Holder
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !c.now().Before(deadline) {
			if holder == "" {
				holder = "another writer"
			}
			return nil, fmt.Errorf("admission lease %s/%s is held by %s", Namespace, AdmissionLease, holder)
		}
		c.sleep(ctx, 200*time.Millisecond)
	}
}

// unlock clears the holder, but only while this caller still holds the lease. A caller
// whose lease expired and was taken over must not free the new holder's lock.
func (c *Coordinator) unlock() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for i := 0; i < 5; i++ {
		l, err := c.Store.Get(ctx, AdmissionLease)
		if err != nil || l.Holder != c.ID {
			return
		}
		l.Holder = ""
		if err := c.Store.Update(ctx, l); !errors.Is(err, ErrConflict) {
			return
		}
	}
}

// List returns the maintenance records.
func (c *Coordinator) List(ctx context.Context) ([]lifecycle.Record, error) {
	ls, err := c.Store.List(ctx, Label+"=true")
	if err != nil {
		return nil, err
	}
	rs := make([]lifecycle.Record, 0, len(ls))
	for _, l := range ls {
		node := l.Annotations[annNode]
		if node == "" {
			node = strings.TrimPrefix(l.Name, NodePrefix)
		}
		rs = append(rs, lifecycle.Record{Node: node, Kind: lifecycle.Kind(l.Annotations[annKind]),
			Host: l.Holder, Parked: l.Annotations[annParked] == "true"})
	}
	return rs, nil
}

// Put creates or replaces the record of r.Node.
func (c *Coordinator) Put(ctx context.Context, r lifecycle.Record) error {
	want := &Lease{Name: NodePrefix + r.Node, Holder: r.Host, Renew: c.now(), Duration: 0,
		Labels:      map[string]string{Label: "true"},
		Annotations: map[string]string{annNode: r.Node, annKind: string(r.Kind), annParked: strconv.FormatBool(r.Parked)}}
	for i := 0; i < 5; i++ {
		cur, err := c.Store.Get(ctx, want.Name)
		switch {
		case errors.Is(err, ErrNotFound):
			err = c.Store.Create(ctx, want)
			if !errors.Is(err, ErrExists) {
				return err
			}
		case err != nil:
			return err
		default:
			want.RV = cur.RV
			err = c.Store.Update(ctx, want)
			if !errors.Is(err, ErrConflict) && !errors.Is(err, ErrNotFound) {
				return err
			}
		}
	}
	return fmt.Errorf("maintenance record %s: %w", want.Name, ErrConflict)
}

// Drop deletes the record of node.
func (c *Coordinator) Drop(ctx context.Context, node string) error {
	return c.Store.Delete(ctx, NodePrefix+node)
}

// Kubectl runs kubectl with args; stdin, when not empty, is its standard input.
type Kubectl func(ctx context.Context, stdin string, args ...string) ([]byte, error)

// KubectlStore implements Store with kubectl.
type KubectlStore struct {
	Run       Kubectl
	Namespace string
}

type object struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name            string            `json:"name"`
		Namespace       string            `json:"namespace"`
		ResourceVersion string            `json:"resourceVersion,omitempty"`
		Labels          map[string]string `json:"labels,omitempty"`
		Annotations     map[string]string `json:"annotations,omitempty"`
	} `json:"metadata"`
	Spec struct {
		Holder   string `json:"holderIdentity,omitempty"`
		Duration int    `json:"leaseDurationSeconds,omitempty"`
		Renew    string `json:"renewTime,omitempty"`
	} `json:"spec"`
}

// microTime is the metav1.MicroTime format of renewTime.
const microTime = "2006-01-02T15:04:05.000000Z07:00"

func (k KubectlStore) encode(l *Lease) string {
	var o object
	o.APIVersion, o.Kind = "coordination.k8s.io/v1", "Lease"
	o.Metadata.Name, o.Metadata.Namespace, o.Metadata.ResourceVersion = l.Name, k.Namespace, l.RV
	o.Metadata.Labels, o.Metadata.Annotations = l.Labels, l.Annotations
	o.Spec.Holder, o.Spec.Duration = l.Holder, l.Duration
	if !l.Renew.IsZero() {
		o.Spec.Renew = l.Renew.UTC().Format(microTime)
	}
	b, _ := json.Marshal(o)
	return string(b)
}

func decode(o object) Lease {
	l := Lease{Name: o.Metadata.Name, Holder: o.Spec.Holder, Duration: o.Spec.Duration,
		RV: o.Metadata.ResourceVersion, Labels: o.Metadata.Labels, Annotations: o.Metadata.Annotations}
	if t, err := time.Parse(time.RFC3339Nano, o.Spec.Renew); err == nil {
		l.Renew = t
	}
	return l
}

func classify(err error) error {
	if err == nil {
		return nil
	}
	s := err.Error()
	switch {
	case strings.Contains(s, "(NotFound)"):
		return fmt.Errorf("%w: %v", ErrNotFound, err)
	case strings.Contains(s, "(AlreadyExists)"):
		return fmt.Errorf("%w: %v", ErrExists, err)
	case strings.Contains(s, "(Conflict)"):
		return fmt.Errorf("%w: %v", ErrConflict, err)
	}
	return err
}

// Get reads one lease.
func (k KubectlStore) Get(ctx context.Context, name string) (*Lease, error) {
	out, err := k.Run(ctx, "", "-n", k.Namespace, "get", "lease", name, "-o", "json")
	if err != nil {
		return nil, classify(err)
	}
	var o object
	if err := json.Unmarshal(out, &o); err != nil {
		return nil, fmt.Errorf("parse lease %s: %w", name, err)
	}
	l := decode(o)
	return &l, nil
}

// Create creates a lease, and the namespace on first use.
func (k KubectlStore) Create(ctx context.Context, l *Lease) error {
	_, err := k.Run(ctx, k.encode(l), "-n", k.Namespace, "create", "-f", "-")
	if err != nil && strings.Contains(err.Error(), `namespaces "`+k.Namespace+`" not found`) {
		if _, nerr := k.Run(ctx, "", "create", "namespace", k.Namespace); nerr != nil && !strings.Contains(nerr.Error(), "(AlreadyExists)") {
			return nerr
		}
		_, err = k.Run(ctx, k.encode(l), "-n", k.Namespace, "create", "-f", "-")
	}
	return classify(err)
}

// Update replaces a lease. The resourceVersion in l makes the API server refuse the write
// when the lease changed after l was read.
func (k KubectlStore) Update(ctx context.Context, l *Lease) error {
	if l.RV == "" {
		return errors.New("update without a resourceVersion")
	}
	_, err := k.Run(ctx, k.encode(l), "-n", k.Namespace, "replace", "-f", "-")
	return classify(err)
}

// Delete deletes a lease; a missing lease is not an error.
func (k KubectlStore) Delete(ctx context.Context, name string) error {
	_, err := k.Run(ctx, "", "-n", k.Namespace, "delete", "lease", name, "--ignore-not-found")
	return classify(err)
}

// List returns the leases that match a label selector.
func (k KubectlStore) List(ctx context.Context, selector string) ([]Lease, error) {
	out, err := k.Run(ctx, "", "-n", k.Namespace, "get", "lease", "-l", selector, "-o", "json")
	if err != nil {
		return nil, classify(err)
	}
	var list struct {
		Items []object `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("parse lease list: %w", err)
	}
	ls := make([]Lease, 0, len(list.Items))
	for _, o := range list.Items {
		ls = append(ls, decode(o))
	}
	return ls, nil
}
