// Package infra is the machine-consumable xCAT infrastructure interface of xcat-internal
// #462 Phase 3: inventory, reservation, provisioning and power, with asynchronous
// operations. Local implements it on the management node with xCAT commands and the
// lifecycle package; api.Client implements it over HTTPS for a remote consumer such as
// the Cluster API provider.
package infra

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/VersatusHPC/xcat-k8s/reserve"
)

// Provider is the interface from #462, with these changes: Provision, SetPower, Remove,
// Add and Resume start an operation and return it, because they take minutes; the
// mutating calls name the owner, which must hold the node's reservation; and Reserve takes
// a time limit (0 = the provider default), which the owner renews by reserving again.
type Provider interface {
	ListNodes(ctx context.Context, f Filter) ([]Node, error)
	GetNode(ctx context.Context, id string) (Node, error)
	Reserve(ctx context.Context, id, owner string, ttl time.Duration) (reserve.Reservation, error)
	Release(ctx context.Context, id, owner string) error
	Provision(ctx context.Context, id, image, owner string) (Operation, error)
	// ProvisionWithBootstrap is Provision for a pool node that also delivers bootstrap
	// data (cloud-config, e.g. from the Cluster API kubeadm bootstrap provider).
	ProvisionWithBootstrap(ctx context.Context, id, image, owner string, bootstrap []byte) (Operation, error)
	GetStatus(ctx context.Context, id string) (NodeStatus, error)
	SetPower(ctx context.Context, id string, state PowerState, owner string) (Operation, error)
	Remove(ctx context.Context, id, owner string) (Operation, error)
	Add(ctx context.Context, id, image, owner string) (Operation, error)
	Resume(ctx context.Context, id, owner string) (Operation, error)
	GetOperation(ctx context.Context, id string) (Operation, error)
	ListOperations(ctx context.Context, node string) ([]Operation, error)
	// BootstrapState reads the bootstrap of a pool node on the node itself. It answers
	// after a restart of the service too, when the provision operation is Interrupted.
	BootstrapState(ctx context.Context, id string) (BootstrapStatus, error)
}

// Filter selects nodes. Empty fields match every node.
type Filter struct {
	Groups    []string // the node is in every group
	Available bool     // not reserved and no operation running
}

// Node is one machine, read from xCAT on every call. xCAT stays the only inventory.
type Node struct {
	ID          string               `json:"id"`
	Groups      []string             `json:"groups"`
	IP          string               `json:"ip,omitempty"`
	MAC         string               `json:"mac,omitempty"`
	Arch        string               `json:"arch,omitempty"`
	OSImage     string               `json:"osimage,omitempty"`
	Mgt         string               `json:"mgt,omitempty"`
	Status      string               `json:"xcatStatus,omitempty"` // nodelist.status
	Role        string               `json:"kubernetesRole,omitempty"`
	Reservation *reserve.Reservation `json:"reservation,omitempty"`
	Operation   string               `json:"operation,omitempty"` // id of the running operation
}

// NodeStatus is the live state of one node.
type NodeStatus struct {
	ID          string               `json:"id"`
	Power       string               `json:"power"`
	Status      string               `json:"xcatStatus,omitempty"`
	Reservation *reserve.Reservation `json:"reservation,omitempty"`
	Operation   *Operation           `json:"operation,omitempty"`
}

// PowerState is a requested power action.
type PowerState string

// Power actions.
const (
	PowerOn     PowerState = "on"
	PowerOff    PowerState = "off"
	PowerReboot PowerState = "reboot"
	PowerCut    PowerState = "cut" // rpower off without an OS shutdown first
)

// Kubernetes roles, from the xCAT groups.
const (
	RoleControlPlane = "control-plane"
	RoleWorker       = "worker"
)

// Operation states.
const (
	Pending     = "Pending"
	Running     = "Running"
	Succeeded   = "Succeeded"
	Failed      = "Failed"
	Interrupted = "Interrupted" // the service stopped while the operation ran
)

// Bootstrap states of a pool node.
const (
	BootstrapSucceeded = "Succeeded" // the bootstrap sentinel file exists
	BootstrapRunning   = "Running"   // the bootstrap unit runs on the node
	BootstrapFailed    = "Failed"    // no sentinel and no running unit
)

// BootstrapStatus is the bootstrap state of one pool node.
type BootstrapStatus struct {
	Node  string `json:"node"`
	State string `json:"state"`
}

// Operation is one asynchronous action on one node.
type Operation struct {
	ID             string    `json:"id"`
	Node           string    `json:"node"`
	Kind           string    `json:"kind"` // provision, power-on, power-off, power-reboot, power-cut
	Image          string    `json:"image,omitempty"`
	Owner          string    `json:"owner"`
	Principal      string    `json:"principal"`
	IdempotencyKey string    `json:"idempotencyKey,omitempty"`
	State          string    `json:"state"`
	Step           string    `json:"step,omitempty"`
	Error          *Error    `json:"error,omitempty"`
	Created        time.Time `json:"created"`
	Updated        time.Time `json:"updated"`
}

// Done reports whether the operation has ended.
func (o Operation) Done() bool {
	return o.State == Succeeded || o.State == Failed || o.State == Interrupted
}

// Reasons of an Error.
const (
	ReasonNotFound        = "NotFound"
	ReasonInvalid         = "Invalid"
	ReasonUnauthorized    = "Unauthorized"
	ReasonNotReserved     = "NotReserved"
	ReasonReservedByOther = "ReservedByOther"
	ReasonBusy            = "Busy"
	ReasonUnsafe          = "Unsafe"
	ReasonIdempotency     = "IdempotencyKeyReused"
	ReasonInternal        = "Internal"
	ReasonBootstrapFailed = "BootstrapFailed" // the bootstrap data did not complete on the node
)

// Error is a structured error. Reason is stable; Message is for people.
type Error struct {
	Reason  string `json:"reason"`
	Message string `json:"message"`
	Node    string `json:"node,omitempty"`
}

func (e *Error) Error() string {
	if e.Node != "" {
		return fmt.Sprintf("%s: %s: %s", e.Reason, e.Node, e.Message)
	}
	return e.Reason + ": " + e.Message
}

// Errorf returns an *Error.
func Errorf(reason, node, format string, a ...any) *Error {
	return &Error{Reason: reason, Node: node, Message: fmt.Sprintf(format, a...)}
}

// ReasonOf returns the Reason of err, or Internal.
func ReasonOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Reason
	}
	return ReasonInternal
}

type ctxKey struct{}

// WithPrincipal returns ctx carrying the authenticated caller.
func WithPrincipal(ctx context.Context, p string) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// Principal returns the caller stored by WithPrincipal.
func Principal(ctx context.Context) string {
	p, _ := ctx.Value(ctxKey{}).(string)
	return p
}

type keyKey struct{}

// WithIdempotencyKey returns ctx carrying the client's idempotency key.
func WithIdempotencyKey(ctx context.Context, k string) context.Context {
	return context.WithValue(ctx, keyKey{}, k)
}

// IdempotencyKey returns the key stored by WithIdempotencyKey.
func IdempotencyKey(ctx context.Context) string {
	k, _ := ctx.Value(keyKey{}).(string)
	return k
}
