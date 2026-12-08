package infra

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/VersatusHPC/xcat-k8s/lifecycle"
	"github.com/VersatusHPC/xcat-k8s/reserve"
	"github.com/VersatusHPC/xcat-k8s/workflow"
	"github.com/VersatusHPC/xcat-k8s/xcat"
)

// Local implements Provider on the management node.
type Local struct {
	Nodes        xcat.Client
	XcatExec     workflow.Exec // nodeset and rpower, as the xcat-k8s identity
	Exec         workflow.Exec // ssh
	Reservations *reserve.Store
	StateDir     string // operations are kept in StateDir/ops
	CPGroup      string
	WorkerGroup  string
	// NewManager returns a lifecycle manager for one operation; log receives its output.
	NewManager func(log io.Writer) *lifecycle.Manager
	Interval   time.Duration
	Tries      int
	Sleep      func(time.Duration)
	Now        func() time.Time
}

var _ Provider = (*Local)(nil)

var errTODO = errors.New("not implemented")

// Start loads the recorded operations; one that was running is marked Interrupted.
func (l *Local) Start(ctx context.Context) error { return errTODO }

// Wait blocks until every started operation has ended.
func (l *Local) Wait() {}

func (l *Local) ListNodes(ctx context.Context, f Filter) ([]Node, error) { return nil, errTODO }
func (l *Local) GetNode(ctx context.Context, id string) (Node, error)    { return Node{}, errTODO }
func (l *Local) Reserve(ctx context.Context, id, owner string) (reserve.Reservation, error) {
	return reserve.Reservation{}, errTODO
}
func (l *Local) Release(ctx context.Context, id, owner string) error { return errTODO }
func (l *Local) Provision(ctx context.Context, id, image, owner string) (Operation, error) {
	return Operation{}, errTODO
}
func (l *Local) GetStatus(ctx context.Context, id string) (NodeStatus, error) {
	return NodeStatus{}, errTODO
}
func (l *Local) SetPower(ctx context.Context, id string, s PowerState, owner string) (Operation, error) {
	return Operation{}, errTODO
}
func (l *Local) GetOperation(ctx context.Context, id string) (Operation, error) {
	return Operation{}, errTODO
}
func (l *Local) ListOperations(ctx context.Context, node string) ([]Operation, error) {
	return nil, errTODO
}
