// Package capx is the reconciliation logic of the Cluster API infrastructure provider
// for xCAT (xcat-internal #462 Phase 4). It holds no Kubernetes client: a controller
// reads an XCATMachine, calls Reconcile, and writes the status back. The node choice and
// the reservation live in the xCAT infrastructure API, so two controllers, or two
// clusters, cannot take one node.
package capx

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/VersatusHPC/xcat-k8s/infra"
	"github.com/VersatusHPC/xcat-k8s/reserve"
)

// Infra is the part of the infrastructure API that the reconciler uses.
type Infra interface {
	ListNodes(ctx context.Context, f infra.Filter) ([]infra.Node, error)
	Reserve(ctx context.Context, id, owner string, ttl time.Duration) (reserve.Reservation, error)
	Release(ctx context.Context, id, owner string) error
	// ProvisionWithBootstrap installs image and delivers the bootstrap data to the node.
	ProvisionWithBootstrap(ctx context.Context, id, image, owner string, bootstrap []byte) (infra.Operation, error)
	SetPower(ctx context.Context, id string, s infra.PowerState, owner string) (infra.Operation, error)
	GetOperation(ctx context.Context, id string) (infra.Operation, error)
	ListOperations(ctx context.Context, node string) ([]infra.Operation, error)
	BootstrapState(ctx context.Context, id string) (infra.BootstrapStatus, error)
}

// Cleanup policies for a deleted machine.
const (
	CleanupPowerOff = "PowerOff" // power the node off, then release it (default)
	CleanupRelease  = "Release"  // release the node as it is
)

// Machine is the part of an XCATMachine that the reconciler reads and writes.
type Machine struct {
	Namespace, Name, UID string
	Cluster              string
	Groups               []string // the node must be in every group
	Image                string   // xCAT osimage
	Cleanup              string   // CleanupPowerOff or CleanupRelease
	Bootstrap            []byte   // nil until the bootstrap provider wrote it
	ControlPlane         bool     // the Machine has the cluster.x-k8s.io/control-plane label
	Deleting             bool
	Status               Status
}

// Status is the XCATMachine status.
type Status struct {
	Node           string   `json:"node,omitempty"`
	ProviderID     string   `json:"providerID,omitempty"`
	Addresses      []string `json:"addresses,omitempty"`
	Operation      string   `json:"operation,omitempty"`
	Phase          string   `json:"phase,omitempty"`
	Ready          bool     `json:"ready"`
	FailureReason  string   `json:"failureReason,omitempty"`
	FailureMessage string   `json:"failureMessage,omitempty"`
}

// Phases.
const (
	PhasePending      = "Pending"      // no node yet
	PhaseWaiting      = "Waiting"      // node reserved, no bootstrap data yet
	PhaseProvisioning = "Provisioning" // provision operation running
	PhaseProvisioned  = "Provisioned"
	PhaseDeleting     = "Deleting"
	PhaseDeleted      = "Deleted" // node released; the finalizer can go
	PhaseFailed       = "Failed"
)

// Result tells the controller when to call again. Done is set when a deleted machine
// released its node.
type Result struct {
	RequeueAfter time.Duration
	Done         bool
}

// Reconciler drives one machine at a time.
type Reconciler struct {
	Infra Infra
	TTL   time.Duration // reservation limit; each reconcile renews it
	Poll  time.Duration // requeue interval while waiting
	// UnreachableLimit bounds the wait for a node that gives no bootstrap state after a
	// provision was interrupted in the bootstrap step. Zero means DefaultUnreachableLimit.
	UnreachableLimit time.Duration
	Now              func() time.Time // nil means time.Now
}

// DefaultUnreachableLimit is the UnreachableLimit of a Reconciler that sets none.
const DefaultUnreachableLimit = 10 * time.Minute

// Owner is the reservation owner of m. It names the machine, not the cluster, so two
// machines of one cluster cannot share a node either.
func Owner(m *Machine) string {
	return "capx/" + m.Namespace + "/" + m.Cluster + "/" + m.Name + "/" + m.UID
}

// ProviderID is the Cluster API providerID of an xCAT node.
func ProviderID(node string) string { return infra.ProviderID(node) }

func (r *Reconciler) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

func (r *Reconciler) unreachableLimit() time.Duration {
	if r.UnreachableLimit <= 0 {
		return DefaultUnreachableLimit
	}
	return r.UnreachableLimit
}

func (r *Reconciler) wait() Result { return Result{RequeueAfter: r.Poll} }

// renewal is the requeue of a machine that only has to keep its reservation.
func (r *Reconciler) renewal() Result {
	if r.TTL <= 0 {
		return Result{}
	}
	return Result{RequeueAfter: r.TTL / 3}
}

func reasonIs(err error, reasons ...string) bool {
	var e *infra.Error
	if !errors.As(err, &e) {
		return false
	}
	for _, x := range reasons {
		if e.Reason == x {
			return true
		}
	}
	return false
}

func fail(m *Machine, reason, format string, a ...any) {
	m.Status.Phase, m.Status.Ready = PhaseFailed, false
	m.Status.FailureReason, m.Status.FailureMessage = reason, fmt.Sprintf(format, a...)
}

// Reconcile moves m one step towards its desired state and updates m.Status. It is
// safe to call again after any error or restart: the reservation owner and the
// operations of the node are read back from the infrastructure API.
func (r *Reconciler) Reconcile(ctx context.Context, m *Machine) (Result, error) {
	if m.Deleting {
		return r.delete(ctx, m)
	}
	owner := Owner(m)
	if m.Status.Node == "" {
		node, err := r.held(ctx, owner)
		if err != nil {
			return Result{}, err
		}
		if node == "" {
			if node, err = r.take(ctx, m, owner); err != nil {
				return Result{}, err
			}
		}
		if node == "" {
			m.Status.Phase = PhasePending
			return r.wait(), nil
		}
		m.Status.Node = node
	}
	if _, err := r.Infra.Reserve(ctx, m.Status.Node, owner, r.TTL); err != nil {
		if reasonIs(err, infra.ReasonReservedByOther) {
			fail(m, "ReservationLost", "%v", err)
			return Result{}, nil
		}
		return Result{}, err
	}
	if m.Status.Ready {
		return r.renewal(), nil
	}
	if m.Status.Operation == "" {
		// A provision started before a lost status write is still this machine's, and
		// a failed one keeps the machine failed instead of installing again.
		ops, err := r.Infra.ListOperations(ctx, m.Status.Node)
		if err != nil {
			return Result{}, err
		}
		for _, op := range ops {
			if op.Owner == owner && op.Kind == "provision" {
				m.Status.Operation = op.ID
			}
		}
	}
	if m.Status.Operation != "" {
		return r.follow(ctx, m)
	}
	if m.Bootstrap == nil {
		m.Status.Phase = PhaseWaiting
		return r.wait(), nil
	}
	op, err := r.Infra.ProvisionWithBootstrap(ctx, m.Status.Node, m.Image, owner, m.Bootstrap)
	if err != nil {
		return Result{}, err
	}
	m.Status.Operation, m.Status.Phase = op.ID, PhaseProvisioning
	return r.wait(), nil
}

// follow reads the provision operation of m.
func (r *Reconciler) follow(ctx context.Context, m *Machine) (Result, error) {
	op, err := r.Infra.GetOperation(ctx, m.Status.Operation)
	if err != nil {
		return Result{}, err
	}
	switch op.State {
	case infra.Succeeded:
		return r.ready(ctx, m)
	case infra.Interrupted:
		retry := op.Step != "bootstrap"
		if !retry {
			// cloud-init runs on in its unit on the node after the service stopped.
			st, err := r.Infra.BootstrapState(ctx, m.Status.Node)
			if err != nil {
				// op.Updated is the time the service marked the operation Interrupted.
				if limit := r.unreachableLimit(); r.now().Sub(op.Updated) >= limit {
					m.Status.Operation = ""
					fail(m, "BootstrapUnreachable", "operation %s on %s: no bootstrap state for %v after the"+
						" interruption: %v", op.ID, m.Status.Node, limit, err)
					return Result{}, nil
				}
				return Result{}, err
			}
			switch st.State {
			case infra.BootstrapSucceeded:
				return r.ready(ctx, m)
			case infra.BootstrapRunning:
				m.Status.Phase = PhaseProvisioning
				return r.wait(), nil
			}
			if m.ControlPlane {
				m.Status.Operation = ""
				fail(m, "ProvisionFailed", "operation %s on %s: bootstrap interrupted and not completed;"+
					" kubeadm can have added an etcd member, which a new install does not remove", op.ID, m.Status.Node)
				return Result{}, nil
			}
			retry = true // a worker that did not join has no cluster state
		}
		if retry && m.Bootstrap != nil {
			n, err := r.interrupted(ctx, m)
			if err != nil {
				return Result{}, err
			}
			if n >= MaxInterruptedProvisions {
				m.Status.Operation = ""
				// The record text tells an API user to start the operation again; capx does not.
				fail(m, "ProvisionFailed", "operation %s on %s: provision interrupted %d times; the infrastructure"+
					" API service stopped in step %q of the last one", op.ID, m.Status.Node, n, op.Step)
				return Result{}, nil
			}
			next, err := r.Infra.ProvisionWithBootstrap(ctx, m.Status.Node, m.Image, Owner(m), m.Bootstrap)
			if err != nil {
				return Result{}, err
			}
			m.Status.Operation, m.Status.Phase = next.ID, PhaseProvisioning
			return r.wait(), nil
		}
		fallthrough
	case infra.Failed:
		msg := op.State
		if op.Error != nil {
			msg = op.Error.Message
		}
		m.Status.Operation = ""
		fail(m, "ProvisionFailed", "operation %s on %s: %s", op.ID, m.Status.Node, msg)
		return Result{}, nil
	}
	m.Status.Phase = PhaseProvisioning
	return r.wait(), nil
}

// ready records the node of m as provisioned.
func (r *Reconciler) ready(ctx context.Context, m *Machine) (Result, error) {
	ns, err := r.Infra.ListNodes(ctx, infra.Filter{})
	if err != nil {
		return Result{}, err
	}
	m.Status.Addresses = nil
	for _, n := range ns {
		if n.ID == m.Status.Node && n.IP != "" {
			m.Status.Addresses = []string{n.IP}
		}
	}
	m.Status.ProviderID = ProviderID(m.Status.Node)
	m.Status.Operation, m.Status.Phase, m.Status.Ready = "", PhaseProvisioned, true
	return r.renewal(), nil
}

// interrupted counts the operations of m on its node. Before a delete, a machine runs only
// provisions, and each one before the current one was interrupted too: a failed or a
// successful provision ends the retries.
func (r *Reconciler) interrupted(ctx context.Context, m *Machine) (int, error) {
	ops, err := r.Infra.ListOperations(ctx, m.Status.Node)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, op := range ops {
		if op.Owner == Owner(m) {
			n++
		}
	}
	return n, nil
}

// held returns the node that owner already holds, or "".
func (r *Reconciler) held(ctx context.Context, owner string) (string, error) {
	ns, err := r.Infra.ListNodes(ctx, infra.Filter{})
	if err != nil {
		return "", err
	}
	for _, n := range ns {
		if n.Reservation != nil && n.Reservation.Owner == owner {
			return n.ID, nil
		}
	}
	return "", nil
}

// take reserves the first available pool node in the groups of m. A node that
// another owner reserved after the list is skipped.
func (r *Reconciler) take(ctx context.Context, m *Machine, owner string) (string, error) {
	ns, err := r.Infra.ListNodes(ctx, infra.Filter{Groups: m.Groups, Available: true})
	if err != nil {
		return "", err
	}
	for _, n := range ns {
		if n.Role != "" {
			continue // a Kubernetes node is not a pool node
		}
		_, err := r.Infra.Reserve(ctx, n.ID, owner, r.TTL)
		switch {
		case err == nil:
			return n.ID, nil
		case reasonIs(err, infra.ReasonReservedByOther, infra.ReasonBusy):
			continue
		default:
			return "", err
		}
	}
	return "", nil
}

// delete applies the cleanup policy and releases the node.
func (r *Reconciler) delete(ctx context.Context, m *Machine) (Result, error) {
	owner := Owner(m)
	if m.Status.Node == "" {
		node, err := r.held(ctx, owner)
		if err != nil {
			return Result{}, err
		}
		if node == "" {
			m.Status = Status{Phase: PhaseDeleted}
			return Result{Done: true}, nil
		}
		m.Status.Node = node
	}
	m.Status.Phase, m.Status.Ready = PhaseDeleting, false
	node := m.Status.Node
	if _, err := r.Infra.Reserve(ctx, node, owner, r.TTL); err != nil {
		if reasonIs(err, infra.ReasonReservedByOther) {
			// Another owner has the node: there is nothing left to give back.
			m.Status = Status{Phase: PhaseDeleted}
			return Result{Done: true}, nil
		}
		return Result{}, err
	}
	poweredOff := m.Cleanup == CleanupRelease
	installed := false
	ops, err := r.Infra.ListOperations(ctx, node)
	if err != nil {
		return Result{}, err
	}
	for _, op := range ops {
		if op.Owner != owner {
			continue
		}
		if !op.Done() {
			m.Status.Operation = op.ID
			return r.wait(), nil // never act on a node that is being changed
		}
		ok := op.State == infra.Succeeded
		poweredOff = poweredOff || ok && (op.Kind == "power-off" || op.Kind == "power-cut")
		installed = installed || ok && op.Kind == "provision"
	}
	if !poweredOff {
		// A node with no completed install runs no cluster service and holds no virtual
		// IP. An OS shutdown there only waits for its polls to end.
		state := infra.PowerOff
		if !installed {
			state = infra.PowerCut
		}
		op, err := r.Infra.SetPower(ctx, node, state, owner)
		if err != nil {
			return Result{}, err
		}
		m.Status.Operation = op.ID
		return r.wait(), nil
	}
	if err := r.Infra.Release(ctx, node, owner); err != nil {
		return Result{}, err
	}
	m.Status = Status{Phase: PhaseDeleted}
	return Result{Done: true}, nil
}

// MaxInterruptedProvisions is the number of provision operations of one machine that a
// restart of the infrastructure API may interrupt before the machine fails. Before the
// bootstrap step the node has no cluster state, so a new install is safe. In that step
// a control plane can have an etcd member that a new install does not remove, so only a
// worker whose bootstrap did not complete installs again.
const MaxInterruptedProvisions = 3
