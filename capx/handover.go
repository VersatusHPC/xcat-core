package capx

import "time"

// VIPLease is the leader-election Lease of the control-plane VIP (kube-vip), as capx reads it.
type VIPLease struct {
	Holder   string
	Acquire  time.Time
	Duration time.Duration
}

// CPNode is a control-plane node of the workload cluster.
type CPNode struct {
	Name       string
	Ready      bool
	VIPRunning bool // the VIP pod on the node is Ready
}

// HandoverStep is the next step of the VIP handover of a deleted control-plane machine.
// Done: remove the hook. Target: write the Lease with this holder. Neither: wait.
type HandoverStep struct {
	Done   bool
	Target string
	Reason string
}

// Handover is not implemented: the hook is removed at once.
func Handover(node string, l VIPLease, nodes []CPNode, now, deadline time.Time) HandoverStep {
	return HandoverStep{Done: true}
}
