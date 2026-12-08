// Package lease keeps the xcat-k8s admission lock and the maintenance records in
// Kubernetes Lease objects (coordination.k8s.io/v1), so that every management node that
// manages the same cluster sees them.
package lease

import (
	"context"
	"errors"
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

// Names and labels.
const (
	AdmissionLease = "xcat-k8s-admission"
	NodePrefix     = "xcat-k8s-node-"
	Label          = "xcat-k8s/maintenance"
	Namespace      = "xcat-k8s-system"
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

// Lock takes the admission lease.
func (c *Coordinator) Lock(ctx context.Context) (func(), error) {
	return nil, errors.New("not implemented")
}

// List returns the maintenance records.
func (c *Coordinator) List(ctx context.Context) ([]lifecycle.Record, error) {
	return nil, errors.New("not implemented")
}

// Put creates or replaces the record of r.Node.
func (c *Coordinator) Put(ctx context.Context, r lifecycle.Record) error {
	return errors.New("not implemented")
}

// Drop deletes the record of node.
func (c *Coordinator) Drop(ctx context.Context, node string) error {
	return errors.New("not implemented")
}

// Kubectl runs kubectl with args; stdin, when not empty, is its standard input.
type Kubectl func(ctx context.Context, stdin string, args ...string) ([]byte, error)

// KubectlStore implements Store with kubectl.
type KubectlStore struct {
	Run       Kubectl
	Namespace string
}

func (k KubectlStore) Get(ctx context.Context, name string) (*Lease, error) {
	return nil, errors.New("not implemented")
}
func (k KubectlStore) Create(ctx context.Context, l *Lease) error {
	return errors.New("not implemented")
}
func (k KubectlStore) Update(ctx context.Context, l *Lease) error {
	return errors.New("not implemented")
}
func (k KubectlStore) Delete(ctx context.Context, name string) error {
	return errors.New("not implemented")
}
func (k KubectlStore) List(ctx context.Context, selector string) ([]Lease, error) {
	return nil, errors.New("not implemented")
}
