package capx

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 14, 6, 0, 0, 0, time.UTC)

func cps(names ...string) []CPNode {
	var out []CPNode
	for _, n := range names {
		out = append(out, CPNode{Name: n, Ready: true, VIPRunning: true})
	}
	return out
}

func TestHandoverMovesTheLeaseOffTheDeletedNode(t *testing.T) {
	l := VIPLease{Holder: "w2", Acquire: t0.Add(-time.Hour), Duration: 5 * time.Second}
	s := Handover("w2", l, cps("w2", "w3"), t0, t0.Add(time.Minute))
	if s.Done || s.Target != "w3" {
		t.Fatalf("holder w2 is deleted, w3 can take the VIP: want Target w3, got %+v", s)
	}
}

func TestHandoverSkipsNodesThatCannotHoldTheVIP(t *testing.T) {
	l := VIPLease{Holder: "a", Acquire: t0.Add(-time.Hour), Duration: 5 * time.Second}
	nodes := []CPNode{
		{Name: "a", Ready: true, VIPRunning: true},
		{Name: "b", Ready: false, VIPRunning: true},
		{Name: "c", Ready: true, VIPRunning: false},
		{Name: "d", Ready: true, VIPRunning: true},
	}
	if s := Handover("a", l, nodes, t0, t0.Add(time.Minute)); s.Target != "d" {
		t.Fatalf("b is NotReady and c has no VIP pod: want Target d, got %+v", s)
	}
}

func TestHandoverWaitsOneLeaseAfterTheMove(t *testing.T) {
	// capx wrote holder w3 two seconds ago; the old holder can still announce the VIP
	// until its renew deadline, which is shorter than the lease.
	l := VIPLease{Holder: "w3", Acquire: t0.Add(-2 * time.Second), Duration: 5 * time.Second}
	s := Handover("w2", l, cps("w2", "w3"), t0, t0.Add(time.Minute))
	if s.Done || s.Target != "" {
		t.Fatalf("2 s into a 5 s lease: want wait, got %+v", s)
	}
	if s := Handover("w2", l, cps("w2", "w3"), t0.Add(3*time.Second), t0.Add(time.Minute)); !s.Done {
		t.Fatalf("one lease after the move: want Done, got %+v", s)
	}
}

func TestHandoverIsDoneWhenAnotherNodeHoldsTheVIP(t *testing.T) {
	l := VIPLease{Holder: "w3", Acquire: t0.Add(-time.Hour), Duration: 5 * time.Second}
	if s := Handover("w2", l, cps("w2", "w3"), t0, t0.Add(time.Minute)); !s.Done {
		t.Fatalf("w3 holds the VIP for an hour: want Done, got %+v", s)
	}
}

func TestHandoverGivesUpWithoutATarget(t *testing.T) {
	// The last control plane of a deleted cluster: nothing can take the VIP.
	l := VIPLease{Holder: "w2", Acquire: t0.Add(-time.Hour), Duration: 5 * time.Second}
	s := Handover("w2", l, cps("w2"), t0, t0.Add(time.Minute))
	if !s.Done || s.Reason != "NoTarget" {
		t.Fatalf("no other control plane: want Done NoTarget, got %+v", s)
	}
}

func TestHandoverGivesUpAfterTheDeadline(t *testing.T) {
	// The new holder never renews (its kube-vip is stuck): the hook must not block the
	// delete for ever.
	l := VIPLease{Holder: "w3", Acquire: t0.Add(-1 * time.Second), Duration: 5 * time.Second}
	s := Handover("w2", l, cps("w2", "w3"), t0, t0.Add(-time.Second))
	if !s.Done || s.Reason != "Timeout" {
		t.Fatalf("past the deadline: want Done Timeout, got %+v", s)
	}
	l.Holder = "w2"
	if s := Handover("w2", l, cps("w2", "w3"), t0, t0.Add(-time.Second)); !s.Done || s.Reason != "Timeout" {
		t.Fatalf("past the deadline, holder still w2: want Done Timeout, got %+v", s)
	}
}

func TestHandoverWaitsForAJoiningControlPlane(t *testing.T) {
	// Lab, 2026-12-14: KCP deleted the old machine 11 s after the new node registered;
	// the new node was Ready 17 s later. Its kube-vip pod was Ready before the node.
	l := VIPLease{Holder: "w2", Acquire: t0.Add(-time.Hour), Duration: 5 * time.Second}
	nodes := []CPNode{{Name: "w2", Ready: true, VIPRunning: true}, {Name: "w3", Ready: false, VIPRunning: true}}
	if s := Handover("w2", l, nodes, t0, t0.Add(time.Minute)); s.Done || s.Target != "" {
		t.Fatalf("w3 is a control plane that is not Ready yet: want wait, got %+v", s)
	}
	nodes[1] = CPNode{Name: "w3", Ready: true, VIPRunning: false}
	if s := Handover("w2", l, nodes, t0, t0.Add(time.Minute)); s.Done || s.Target != "" {
		t.Fatalf("w3 has no Ready VIP pod yet: want wait, got %+v", s)
	}
}
