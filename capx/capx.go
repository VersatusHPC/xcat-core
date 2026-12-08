// Package capx is the reconciliation logic of the Cluster API infrastructure provider
// for xCAT (xcat-internal #462 Phase 4). It holds no Kubernetes client: a controller
// reads an XCATMachine, calls Reconcile, and writes the status back. The node choice and
// the reservation live in the xCAT infrastructure API, so two controllers, or two
// clusters, cannot take one node.
package capx

import (
	"context"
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
}

// Owner is the reservation owner of m. It names the machine, not the cluster, so two
// machines of one cluster cannot share a node either.
func Owner(m *Machine) string {
	return "capx/" + m.Namespace + "/" + m.Cluster + "/" + m.Name + "/" + m.UID
}

// ProviderID is the Cluster API providerID of an xCAT node.
func ProviderID(node string) string { return "xcat:///" + node }

// Reconcile moves m one step towards its desired state and updates m.Status.
func (r *Reconciler) Reconcile(ctx context.Context, m *Machine) (Result, error) {
	return Result{}, nil
}
