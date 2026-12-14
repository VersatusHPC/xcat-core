package capx

import (
	"sort"
	"time"
)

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

// Handover decides the next step for the deleted control-plane node. The old holder
// keeps the VIP until its renew deadline, which is shorter than the lease, so the hook
// stays one lease duration after the Lease moved.
func Handover(node string, l VIPLease, nodes []CPNode, now, deadline time.Time) HandoverStep {
	if now.After(deadline) {
		return HandoverStep{Done: true, Reason: "Timeout"}
	}
	if l.Holder != node {
		if now.Before(l.Acquire.Add(l.Duration)) {
			return HandoverStep{Reason: "Settling"}
		}
		return HandoverStep{Done: true, Reason: "Moved"}
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Name < nodes[j].Name })
	joining := false
	for _, n := range nodes {
		if n.Name == node {
			continue
		}
		if n.Ready && n.VIPRunning {
			return HandoverStep{Target: n.Name, Reason: "HandOver"}
		}
		joining = true
	}
	// The kubeadm control-plane provider deletes the old machine before the new node is
	// Ready, so a control plane that is not Ready yet is a target to wait for.
	if joining {
		return HandoverStep{Reason: "WaitTarget"}
	}
	return HandoverStep{Done: true, Reason: "NoTarget"}
}
