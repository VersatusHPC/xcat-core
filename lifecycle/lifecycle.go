// Package lifecycle wraps destructive xCAT node operations in Kubernetes maintenance:
// it cordons and drains a node before nodeset or rpower, and rejoins and uncordons it after.
// A journal per node records each finished step, so an interrupted operation resumes, and
// it is also the lock that keeps two operations off one node.
package lifecycle

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/VersatusHPC/xcat-k8s/workflow"
	"github.com/VersatusHPC/xcat-k8s/xcat"
)

// Kind is one xCAT operation that changes a node's state.
type Kind string

// The operations from the Phase 2 table in xcat-internal #462.
const (
	Reboot      Kind = "reboot"
	Reprovision Kind = "reprovision"
	PowerOff    Kind = "poweroff"
	PowerOn     Kind = "poweron"
	Add         Kind = "add"
	Remove      Kind = "remove"
	Fence       Kind = "fence"
)

// Errors that the caller can test with errors.Is.
var (
	ErrUnsafe      = errors.New("Kubernetes cannot confirm the node is ready for maintenance")
	ErrBusy        = errors.New("another operation is running on this node")
	ErrInterrupted = errors.New("an earlier operation on this node was interrupted")
	ErrConflict    = errors.New("another node is in maintenance")
)

// Journal is the state of one operation on one node, kept in <StateDir>/ops/<node>.json.
type Journal struct {
	Kind    Kind      `json:"kind"`
	Node    string    `json:"node"`
	Steps   []string  `json:"steps"`
	Next    int       `json:"next"`
	PID     int       `json:"pid"`
	Force   bool      `json:"force"`
	BootID  string    `json:"boot_id,omitempty"`
	Parked  bool      `json:"parked"`
	Started time.Time `json:"started"`
}

// Options change how one operation runs.
type Options struct {
	Force bool // continue past a Kubernetes check that fails (emergency override)
}

// Manager runs lifecycle operations from the management node.
type Manager struct {
	Exec           workflow.Exec
	Nodes          xcat.Client
	CPGroup        string
	WorkerGroup    string
	StateDir       string
	KubesprayDir   string
	Ansible        string
	Inventory      string
	WriteInventory func(ctx context.Context) error
	DrainTimeout   time.Duration
	Tries          int
	Interval       time.Duration
	Sleep          func(time.Duration)
	MaxActive      int
	PID            int
	Alive          func(pid int) bool
	Log            io.Writer
}

// Run starts operation kind on node.
func (m *Manager) Run(ctx context.Context, kind Kind, node string, o Options) error {
	return errors.New("not implemented")
}

// Resume continues an interrupted operation on node from its first unfinished step.
func (m *Manager) Resume(ctx context.Context, node string) error {
	return errors.New("not implemented")
}

// Abort drops an interrupted operation that has not reached a destructive step, and uncordons the node.
func (m *Manager) Abort(ctx context.Context, node string) error {
	return errors.New("not implemented")
}

// List returns every journal in the state directory.
func (m *Manager) List() ([]Journal, error) {
	return nil, errors.New("not implemented")
}
