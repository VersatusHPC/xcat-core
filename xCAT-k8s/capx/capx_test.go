package capx

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VersatusHPC/xcat-k8s/api"
	"github.com/VersatusHPC/xcat-k8s/infra"
	"github.com/VersatusHPC/xcat-k8s/reserve"
)

// The controller drives the infrastructure API through its HTTPS client.
var _ Infra = (*api.Client)(nil)

// fakeInfra keeps reservations and operations like infra.Local does, in memory.
type fakeInfra struct {
	mu        sync.Mutex
	now       time.Time
	nodes     []infra.Node
	res       map[string]reserve.Reservation
	ops       map[string]*infra.Operation
	bootstrap map[string][]byte
	bootState map[string]string // node -> the state BootstrapState answers
	calls     []string
	seq       int
	beforeRes func(id, owner string) // runs before Reserve takes the lock
}

func newFake(nodes ...infra.Node) *fakeInfra {
	return &fakeInfra{now: time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC), nodes: nodes,
		res: map[string]reserve.Reservation{}, ops: map[string]*infra.Operation{}, bootstrap: map[string][]byte{},
		bootState: map[string]string{}}
}

func node(id, ip string, groups ...string) infra.Node {
	return infra.Node{ID: id, IP: ip, Groups: groups}
}

func (f *fakeInfra) call(s string) { f.calls = append(f.calls, s) }

func (f *fakeInfra) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeInfra) held(id string) (reserve.Reservation, bool) {
	r, ok := f.res[id]
	return r, ok && !r.Expired(f.now)
}

func (f *fakeInfra) running(id string) bool {
	for _, op := range f.ops {
		if op.Node == id && !op.Done() {
			return true
		}
	}
	return false
}

func (f *fakeInfra) ListNodes(_ context.Context, fl infra.Filter) ([]infra.Node, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("list")
	var out []infra.Node
	for _, n := range f.nodes {
		ok := true
		for _, g := range fl.Groups {
			ok = ok && slices.Contains(n.Groups, g)
		}
		r, held := f.held(n.ID)
		if !ok || fl.Available && (held || f.running(n.ID)) {
			continue
		}
		if _, exists := f.res[n.ID]; exists {
			n.Reservation = &r
		}
		out = append(out, n)
	}
	return out, nil
}

func (f *fakeInfra) Reserve(_ context.Context, id, owner string, ttl time.Duration) (reserve.Reservation, error) {
	if f.beforeRes != nil {
		f.beforeRes(id, owner)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("reserve " + id + " " + owner)
	if cur, held := f.held(id); held && cur.Owner != owner || !held && f.running(id) && f.res[id].Owner != owner {
		return reserve.Reservation{}, infra.Errorf(infra.ReasonReservedByOther, id, "%s holds the node", f.res[id].Owner)
	}
	r := reserve.Reservation{Node: id, Owner: owner, Since: f.now}
	if cur, ok := f.res[id]; ok && cur.Owner == owner {
		r.Since = cur.Since
	}
	if ttl > 0 {
		e := f.now.Add(ttl)
		r.Expires = &e
	}
	f.res[id] = r
	return r, nil
}

func (f *fakeInfra) Release(_ context.Context, id, owner string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("release " + id + " " + owner)
	if cur, ok := f.res[id]; ok && cur.Owner == owner {
		delete(f.res, id)
	}
	return nil
}

func (f *fakeInfra) newOp(id, kind, owner string) (infra.Operation, error) {
	if cur, held := f.held(id); !held || cur.Owner != owner {
		return infra.Operation{}, infra.Errorf(infra.ReasonNotReserved, id, "not reserved by %s", owner)
	}
	if f.running(id) {
		return infra.Operation{}, infra.Errorf(infra.ReasonBusy, id, "busy")
	}
	f.seq++
	op := &infra.Operation{ID: fmt.Sprintf("op-%d", f.seq), Node: id, Kind: kind, Owner: owner, State: infra.Running}
	f.ops[op.ID] = op
	return *op, nil
}

func (f *fakeInfra) ProvisionWithBootstrap(_ context.Context, id, image, owner string, b []byte) (infra.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("provision " + id + " " + image)
	op, err := f.newOp(id, "provision", owner)
	if err == nil {
		f.bootstrap[id] = b
	}
	return op, err
}

func (f *fakeInfra) SetPower(_ context.Context, id string, s infra.PowerState, owner string) (infra.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("power " + id + " " + string(s))
	return f.newOp(id, "power-"+string(s), owner)
}

func (f *fakeInfra) GetOperation(_ context.Context, id string) (infra.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	op, ok := f.ops[id]
	if !ok {
		return infra.Operation{}, infra.Errorf(infra.ReasonNotFound, "", "no operation %s", id)
	}
	return *op, nil
}

func (f *fakeInfra) ListOperations(_ context.Context, node string) ([]infra.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []infra.Operation
	for i := 1; i <= f.seq; i++ {
		if op := f.ops[fmt.Sprintf("op-%d", i)]; op != nil && op.Node == node {
			out = append(out, *op)
		}
	}
	return out, nil
}

func (f *fakeInfra) BootstrapState(_ context.Context, id string) (infra.BootstrapStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("bootstrap-state " + id)
	st, ok := f.bootState[id]
	if !ok {
		return infra.BootstrapStatus{}, infra.Errorf(infra.ReasonInternal, id, "ssh: No route to host")
	}
	return infra.BootstrapStatus{Node: id, State: st}, nil
}

// finish ends every running operation with state.
func (f *fakeInfra) finish(state string, e *infra.Error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, op := range f.ops {
		if !op.Done() {
			op.State, op.Error = state, e
		}
	}
}

func machine(name, cluster string, groups ...string) *Machine {
	return &Machine{Namespace: "default", Name: name, UID: "uid-" + name, Cluster: cluster,
		Groups: groups, Image: "alma9-k8s", Cleanup: CleanupPowerOff}
}

func rec(f *fakeInfra) *Reconciler {
	return &Reconciler{Infra: f, TTL: 10 * time.Minute, Poll: 10 * time.Second, Now: func() time.Time { return f.now }}
}

func run(t *testing.T, r *Reconciler, m *Machine) Result {
	t.Helper()
	res, err := r.Reconcile(context.Background(), m)
	if err != nil {
		t.Fatalf("reconcile %s: %v (status %+v)", m.Name, err, m.Status)
	}
	return res
}

func TestMachineWaitsForBootstrapDataWithTheNodeReserved(t *testing.T) {
	f := newFake(node("n1", "192.0.2.11", "compute"))
	m := machine("m1", "c1", "compute")
	res := run(t, rec(f), m)
	if m.Status.Node != "n1" || m.Status.Phase != PhaseWaiting || m.Status.Ready || res.RequeueAfter != 10*time.Second {
		t.Fatalf("status %+v result %+v", m.Status, res)
	}
	if r := f.res["n1"]; r.Owner != Owner(m) || r.Expires == nil || !r.Expires.Equal(f.now.Add(10*time.Minute)) {
		t.Fatalf("reservation %+v", r)
	}
	if f.count("provision") != 0 {
		t.Fatalf("provisioned without bootstrap data: %v", f.calls)
	}
}

func TestMachineProvisionsOnceAndBecomesReady(t *testing.T) {
	f := newFake(node("n1", "192.0.2.11", "compute"))
	m := machine("m1", "c1", "compute")
	m.Bootstrap = []byte("#cloud-config\n")
	r := rec(f)
	run(t, r, m)
	if m.Status.Phase != PhaseProvisioning || m.Status.Operation == "" || string(f.bootstrap["n1"]) != "#cloud-config\n" {
		t.Fatalf("after first reconcile: %+v bootstrap %q", m.Status, f.bootstrap["n1"])
	}
	run(t, r, m)
	if f.count("provision") != 1 || m.Status.Phase != PhaseProvisioning || m.Status.Ready {
		t.Fatalf("while provisioning: %+v calls %v", m.Status, f.calls)
	}
	f.finish(infra.Succeeded, nil)
	res := run(t, r, m)
	want := Status{Node: "n1", ProviderID: "xcat:///n1", Addresses: []string{"192.0.2.11"}, Phase: PhaseProvisioned, Ready: true}
	if fmt.Sprint(m.Status) != fmt.Sprint(want) {
		t.Fatalf("status %+v\nwant   %+v", m.Status, want)
	}
	if res.RequeueAfter <= 0 || res.RequeueAfter > r.TTL/2 {
		t.Fatalf("a ready machine must come back before its reservation expires: %+v", res)
	}
	if f.count("provision") != 1 {
		t.Fatalf("calls %v", f.calls)
	}
}

func TestNodeSelectionHonoursGroupsAndOtherOwners(t *testing.T) {
	f := newFake(node("n1", "", "compute"), node("n2", "", "compute", "gpu"), node("n3", "", "compute", "gpu"))
	f.Reserve(context.Background(), "n2", "someone-else", 0)
	m := machine("m1", "c1", "compute", "gpu")
	run(t, rec(f), m)
	if m.Status.Node != "n3" {
		t.Fatalf("node = %q, want n3", m.Status.Node)
	}
	m2 := machine("m2", "c1", "compute", "gpu")
	res := run(t, rec(f), m2)
	if m2.Status.Node != "" || m2.Status.Phase != PhasePending || res.RequeueAfter == 0 {
		t.Fatalf("no node left: %+v %+v", m2.Status, res)
	}
}

// A Kubernetes node of the management cluster is in the selected groups and has no
// reservation. The machine must not take it: only pool nodes take bootstrap data.
func TestNodeSelectionSkipsKubernetesNodes(t *testing.T) {
	cp := node("cp1", "", "all")
	cp.Role = "control-plane"
	f := newFake(cp, node("n1", "", "all"))
	m := machine("m1", "c1", "all")
	run(t, rec(f), m)
	if m.Status.Node != "n1" {
		t.Fatalf("node = %q, want n1", m.Status.Node)
	}
	if _, ok := f.res["cp1"]; ok {
		t.Fatalf("control plane reserved: %v", f.res)
	}
}

// Two controllers list the same free node before either reserves it. The reservation
// decides: one machine gets the node, the other takes the next one or waits.
func TestTwoControllersNeverGiveOneNodeToTwoMachines(t *testing.T) {
	f := newFake(node("n1", "", "compute"))
	m1, m2 := machine("m1", "c1", "compute"), machine("m2", "c2", "compute")
	r1, r2 := rec(f), rec(f)
	once := true
	f.beforeRes = func(id, owner string) {
		if once && owner == Owner(m1) {
			once = false
			run(t, r2, m2) // the second controller runs between m1's list and its reserve
		}
	}
	run(t, r1, m1)
	if m2.Status.Node != "n1" || m1.Status.Node != "" || m1.Status.Phase != PhasePending {
		t.Fatalf("m1 %+v\nm2 %+v", m1.Status, m2.Status)
	}
	if f.res["n1"].Owner != Owner(m2) {
		t.Fatalf("reservation %+v", f.res["n1"])
	}
}

// The controller can stop after Reserve and before it writes the status. The next
// reconcile must find the node it already holds, not reserve a second one.
func TestRestartBetweenReserveAndStatusWriteAdoptsTheNode(t *testing.T) {
	f := newFake(node("n1", "", "compute"), node("n2", "192.0.2.12", "compute"))
	m := machine("m1", "c1", "compute")
	f.Reserve(context.Background(), "n2", Owner(m), time.Minute)
	run(t, rec(f), m)
	if m.Status.Node != "n2" {
		t.Fatalf("node = %q, want the held n2", m.Status.Node)
	}
	if _, ok := f.res["n1"]; ok || f.count("reserve n1") != 0 {
		t.Fatalf("reserved a second node: %v", f.calls)
	}
}

func TestEachReconcileRenewsTheReservation(t *testing.T) {
	f := newFake(node("n1", "", "compute"))
	m := machine("m1", "c1", "compute")
	r := rec(f)
	for i := 0; i < 4; i++ {
		run(t, r, m)
		f.now = f.now.Add(8 * time.Minute) // less than the 10m limit each time
	}
	if cur, held := f.held("n1"); !held || cur.Owner != Owner(m) {
		t.Fatalf("reservation lost after 32m of renewals: %+v", f.res["n1"])
	}
}

func TestLostReservationFailsTheMachine(t *testing.T) {
	f := newFake(node("n1", "", "compute"))
	m := machine("m1", "c1", "compute")
	m.Bootstrap = []byte("x")
	m.Status = Status{Node: "n1", Phase: PhaseWaiting}
	f.Reserve(context.Background(), "n1", "other", 0)
	run(t, rec(f), m)
	if m.Status.Phase != PhaseFailed || m.Status.FailureReason != "ReservationLost" || m.Status.Ready {
		t.Fatalf("status %+v", m.Status)
	}
	if f.count("provision") != 0 {
		t.Fatalf("calls %v", f.calls)
	}
}

func TestFailedProvisionFailsTheMachine(t *testing.T) {
	f := newFake(node("n1", "", "compute"))
	m := machine("m1", "c1", "compute")
	m.Bootstrap = []byte("x")
	r := rec(f)
	run(t, r, m)
	f.finish(infra.Failed, infra.Errorf(infra.ReasonInternal, "n1", "n1 not booted after 120 polls"))
	run(t, r, m)
	if m.Status.Phase != PhaseFailed || m.Status.FailureReason != "ProvisionFailed" ||
		!strings.Contains(m.Status.FailureMessage, "not booted") || m.Status.Ready {
		t.Fatalf("status %+v", m.Status)
	}
	run(t, r, m)
	if f.count("provision") != 1 {
		t.Fatalf("a failed machine was provisioned again: %v", f.calls)
	}
}

func provisioned(t *testing.T, f *fakeInfra, r *Reconciler, m *Machine) {
	t.Helper()
	m.Bootstrap = []byte("x")
	run(t, r, m)
	f.finish(infra.Succeeded, nil)
	run(t, r, m)
	if !m.Status.Ready {
		t.Fatalf("not ready: %+v", m.Status)
	}
}

func TestDeletePowersOffThenReleases(t *testing.T) {
	f := newFake(node("n1", "", "compute"))
	m := machine("m1", "c1", "compute")
	r := rec(f)
	provisioned(t, f, r, m)
	m.Deleting = true
	res := run(t, r, m)
	if res.Done || m.Status.Phase != PhaseDeleting || f.count("power n1 off") != 1 || f.count("release") != 0 || m.Status.Ready {
		t.Fatalf("first delete reconcile: %+v %+v calls %v", res, m.Status, f.calls)
	}
	run(t, r, m)
	if f.count("power n1 off") != 1 || f.count("release") != 0 {
		t.Fatalf("while powering off: %v", f.calls)
	}
	f.finish(infra.Succeeded, nil)
	res = run(t, r, m)
	if !res.Done || m.Status.Phase != PhaseDeleted || m.Status.Node != "" {
		t.Fatalf("after power off: %+v %+v", res, m.Status)
	}
	if _, ok := f.res["n1"]; ok {
		t.Fatalf("node still reserved: %+v", f.res)
	}
}

// A machine whose install never succeeded has no OS to shut down in order: capx cuts the
// power, so the delete does not wait for softoff polls on a node in the installer.
func TestDeleteOfAMachineThatNeverProvisionedCutsThePower(t *testing.T) {
	f := newFake(node("n1", "", "compute"))
	m := machine("m1", "c1", "compute")
	m.Bootstrap = []byte("x")
	r := rec(f)
	run(t, r, m)
	f.finish(infra.Failed, &infra.Error{Reason: infra.ReasonInternal, Message: "nodeset: exit status 1"})
	run(t, r, m)
	m.Deleting = true
	run(t, r, m)
	if f.count("power n1 cut") != 1 || f.count("power n1 off") != 0 {
		t.Fatalf("calls %v", f.calls)
	}
	f.finish(infra.Succeeded, nil)
	if res := run(t, r, m); !res.Done || f.count("release n1") != 1 || f.count("power") != 1 {
		t.Fatalf("after power cut: %+v calls %v", res, f.calls)
	}
}

func TestDeleteDuringProvisioningWaitsForTheOperation(t *testing.T) {
	f := newFake(node("n1", "", "compute"))
	m := machine("m1", "c1", "compute")
	m.Bootstrap = []byte("x")
	r := rec(f)
	run(t, r, m)
	m.Deleting = true
	res := run(t, r, m)
	if res.Done || f.count("power") != 0 || f.count("release") != 0 || res.RequeueAfter == 0 {
		t.Fatalf("acted on a node that is being installed: %+v calls %v", res, f.calls)
	}
	f.finish(infra.Succeeded, nil)
	run(t, r, m)
	if f.count("power n1 off") != 1 {
		t.Fatalf("calls %v", f.calls)
	}
}

func TestDeleteWithReleasePolicyDoesNotTouchPower(t *testing.T) {
	f := newFake(node("n1", "", "compute"))
	m := machine("m1", "c1", "compute")
	m.Cleanup = CleanupRelease
	r := rec(f)
	provisioned(t, f, r, m)
	m.Deleting = true
	if res := run(t, r, m); !res.Done || f.count("power") != 0 || f.count("release n1") != 1 {
		t.Fatalf("%+v calls %v", res, f.calls)
	}
}

// A machine deleted after Reserve and before its status was written still holds a node.
func TestDeleteReleasesANodeTheStatusDoesNotName(t *testing.T) {
	f := newFake(node("n1", "", "compute"))
	m := machine("m1", "c1", "compute")
	m.Cleanup = CleanupRelease
	f.Reserve(context.Background(), "n1", Owner(m), time.Minute)
	m.Deleting = true
	if res := run(t, rec(f), m); !res.Done {
		t.Fatalf("%+v", res)
	}
	if _, ok := f.res["n1"]; ok {
		t.Fatalf("leaked reservation: %+v", f.res)
	}
}

func TestDeleteWithoutANodeIsDone(t *testing.T) {
	f := newFake(node("n1", "", "gpu"))
	m := machine("m1", "c1", "compute")
	m.Deleting = true
	if res := run(t, rec(f), m); !res.Done || f.count("release") != 0 || f.count("power") != 0 {
		t.Fatalf("%+v calls %v", res, f.calls)
	}
}

// The controller can stop after the provision call and before it writes the status. The
// next reconcile must follow the running operation, not start a second install.
func TestRestartBetweenProvisionAndStatusWriteFollowsTheOperation(t *testing.T) {
	f := newFake(node("n1", "192.0.2.11", "compute"))
	m := machine("m1", "c1", "compute")
	m.Bootstrap = []byte("x")
	r := rec(f)
	run(t, r, m)
	m.Status = Status{Node: "n1", Phase: PhaseWaiting} // the status write was lost
	run(t, r, m)
	if f.count("provision") > 2 || m.Status.Operation != "op-1" || m.Status.Phase != PhaseProvisioning {
		t.Fatalf("status %+v calls %v", m.Status, f.calls)
	}
	f.finish(infra.Succeeded, nil)
	run(t, r, m)
	if !m.Status.Ready {
		t.Fatalf("status %+v", m.Status)
	}
}

// interrupt ends every running operation as infra.Local.Start does after a restart of the
// infrastructure API service: state Interrupted, the step it stopped in kept.
func (f *fakeInfra) interrupt(step string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, op := range f.ops {
		if !op.Done() {
			op.State, op.Step, op.Updated = infra.Interrupted, step, f.now
			op.Error = infra.Errorf(infra.ReasonInternal, op.Node, "the service stopped during step %q", step)
		}
	}
}

// A restart of the infrastructure API stops an install before the node has any cluster
// state. The machine still has its bootstrap data, so it installs the node again.
func TestServiceRestartDuringInstallProvisionsAgain(t *testing.T) {
	for _, step := range []string{"nodeset", "rpower boot", "wait booted", "wait ssh"} {
		t.Run(step, func(t *testing.T) {
			f := newFake(node("n1", "192.0.2.11", "compute"))
			m := machine("m1", "c1", "compute")
			m.Bootstrap = []byte("#cloud-config\n")
			r := rec(f)
			run(t, r, m)
			f.interrupt(step)
			run(t, r, m)
			if m.Status.Phase != PhaseProvisioning || m.Status.Operation != "op-2" || m.Status.FailureReason != "" {
				t.Fatalf("status %+v calls %v", m.Status, f.calls)
			}
			if f.count("provision n1 alma9-k8s") != 2 || string(f.bootstrap["n1"]) != "#cloud-config\n" {
				t.Fatalf("calls %v bootstrap %q", f.calls, f.bootstrap["n1"])
			}
			run(t, r, m)
			if f.count("provision") != 2 {
				t.Fatalf("a running retry was provisioned again: %v", f.calls)
			}
			f.finish(infra.Succeeded, nil)
			run(t, r, m)
			if !m.Status.Ready || m.Status.Phase != PhaseProvisioned {
				t.Fatalf("status %+v", m.Status)
			}
		})
	}
}

// The controller can lose the status write after the second provision call. The next
// reconcile follows the newest operation and does not install a third time.
func TestRetryAfterLostStatusWriteFollowsTheNewestOperation(t *testing.T) {
	f := newFake(node("n1", "192.0.2.11", "compute"))
	m := machine("m1", "c1", "compute")
	m.Bootstrap = []byte("x")
	r := rec(f)
	run(t, r, m)
	f.interrupt("wait booted")
	run(t, r, m)
	m.Status = Status{Node: "n1", Phase: PhaseWaiting} // the status write was lost
	run(t, r, m)
	if f.count("provision") != 2 || m.Status.Operation != "op-2" || m.Status.Phase != PhaseProvisioning {
		t.Fatalf("status %+v calls %v", m.Status, f.calls)
	}
}

// bootInterrupted returns a machine whose provision the service left Interrupted in
// the bootstrap step, with the node answering state.
func bootInterrupted(t *testing.T, state string, controlPlane bool) (*fakeInfra, *Reconciler, *Machine) {
	t.Helper()
	f := newFake(node("n1", "192.0.2.11", "compute"))
	m := machine("m1", "c1", "compute")
	m.Bootstrap, m.ControlPlane = []byte("x"), controlPlane
	r := rec(f)
	run(t, r, m)
	f.interrupt("bootstrap")
	if state != "" {
		f.bootState["n1"] = state
	}
	return f, r, m
}

// cloud-init runs on in its unit after the service stopped. When it wrote the sentinel,
// the machine is ready without a second install, control plane or not.
func TestServiceRestartDuringBootstrapAdoptsACompletedBootstrap(t *testing.T) {
	for _, cp := range []bool{false, true} {
		f, r, m := bootInterrupted(t, infra.BootstrapSucceeded, cp)
		run(t, r, m)
		if !m.Status.Ready || m.Status.Phase != PhaseProvisioned || m.Status.ProviderID != "xcat:///n1" ||
			len(m.Status.Addresses) != 1 || m.Status.Addresses[0] != "192.0.2.11" || f.count("provision") != 1 {
			t.Fatalf("control plane %v: status %+v calls %v", cp, m.Status, f.calls)
		}
	}
}

// While the unit runs, the machine waits: no install, no failure.
func TestServiceRestartDuringBootstrapWaitsForTheRunningUnit(t *testing.T) {
	f, r, m := bootInterrupted(t, infra.BootstrapRunning, true)
	run(t, r, m)
	run(t, r, m)
	if m.Status.Phase != PhaseProvisioning || m.Status.Ready || m.Status.Operation != "op-1" || f.count("provision") != 1 {
		t.Fatalf("status %+v calls %v", m.Status, f.calls)
	}
	f.bootState["n1"] = infra.BootstrapSucceeded
	run(t, r, m)
	if !m.Status.Ready || f.count("provision") != 1 {
		t.Fatalf("status %+v calls %v", m.Status, f.calls)
	}
}

// A worker that never joined has no state in the cluster: kubeadm join adds no etcd member.
// The machine installs the node again with the same bootstrap data.
func TestServiceRestartDuringAFailedWorkerBootstrapProvisionsAgain(t *testing.T) {
	f, r, m := bootInterrupted(t, infra.BootstrapFailed, false)
	run(t, r, m)
	if m.Status.Phase != PhaseProvisioning || m.Status.Operation != "op-2" || f.count("provision") != 2 ||
		string(f.bootstrap["n1"]) != "x" {
		t.Fatalf("status %+v calls %v", m.Status, f.calls)
	}
}

// kubeadm on a control plane can have added an etcd member, which a new install does not
// remove. The machine fails and names the reason.
func TestServiceRestartDuringAFailedControlPlaneBootstrapFailsTheMachine(t *testing.T) {
	f, r, m := bootInterrupted(t, infra.BootstrapFailed, true)
	run(t, r, m)
	run(t, r, m)
	if m.Status.Phase != PhaseFailed || m.Status.FailureReason != "ProvisionFailed" ||
		!strings.Contains(m.Status.FailureMessage, "etcd member") || f.count("provision") != 1 {
		t.Fatalf("status %+v calls %v", m.Status, f.calls)
	}
}

// No answer from the node is not a state. The reconcile returns the error and changes
// nothing, so the controller tries again.
func TestServiceRestartDuringBootstrapWithAnUnreachableNodeRetries(t *testing.T) {
	f, r, m := bootInterrupted(t, "", false)
	_, err := r.Reconcile(context.Background(), m)
	if err == nil || m.Status.Phase != PhaseProvisioning || m.Status.Operation != "op-1" || f.count("provision") != 1 {
		t.Fatalf("err %v status %+v calls %v", err, m.Status, f.calls)
	}
}

// A node that does not answer after the interruption must not hold the machine in a loop
// of retries. Up to the limit the reconcile returns the error; at the limit the machine
// fails, worker or control plane, and no second install starts.
func TestServiceRestartDuringBootstrapWithANodeThatNeverAnswersFailsTheMachine(t *testing.T) {
	for _, cp := range []bool{false, true} {
		f, r, m := bootInterrupted(t, "", cp)
		r.UnreachableLimit = 3 * time.Minute
		at := f.now.Add(3*time.Minute - time.Second)
		r.Now = func() time.Time { return at }
		if _, err := r.Reconcile(context.Background(), m); err == nil || m.Status.Phase != PhaseProvisioning {
			t.Fatalf("control plane %v, before the limit: err %v status %+v", cp, err, m.Status)
		}
		at = f.now.Add(3 * time.Minute)
		run(t, r, m)
		if m.Status.Phase != PhaseFailed || m.Status.FailureReason != "BootstrapUnreachable" ||
			!strings.Contains(m.Status.FailureMessage, "n1") || !strings.Contains(m.Status.FailureMessage, "3m0s") ||
			m.Status.Operation != "" || f.count("provision") != 1 {
			t.Fatalf("control plane %v, at the limit: status %+v calls %v", cp, m.Status, f.calls)
		}
	}
}

// A zero limit takes the default, so a controller built without the flag still stops.
func TestUnreachableLimitDefaultsWhenZero(t *testing.T) {
	f, r, m := bootInterrupted(t, "", false)
	r.Now = func() time.Time { return f.now.Add(DefaultUnreachableLimit) }
	run(t, r, m)
	if m.Status.Phase != PhaseFailed || m.Status.FailureReason != "BootstrapUnreachable" || DefaultUnreachableLimit <= 0 {
		t.Fatalf("status %+v limit %v", m.Status, DefaultUnreachableLimit)
	}
}

// The status write after the adoption can be lost. The next reconcile finds the
// interrupted operation again and adopts it again, without an install.
func TestAdoptionAfterALostStatusWriteDoesNotInstallAgain(t *testing.T) {
	f, r, m := bootInterrupted(t, infra.BootstrapSucceeded, true)
	run(t, r, m)
	m.Status = Status{Node: "n1", Phase: PhaseProvisioning}
	run(t, r, m)
	if !m.Status.Ready || f.count("provision") != 1 {
		t.Fatalf("status %+v calls %v", m.Status, f.calls)
	}
}

// A service that keeps stopping must not hold the node in a loop of installs.
func TestRepeatedServiceRestartsFailTheMachine(t *testing.T) {
	f := newFake(node("n1", "", "compute"))
	m := machine("m1", "c1", "compute")
	m.Bootstrap = []byte("x")
	r := rec(f)
	run(t, r, m)
	for i := 0; i < MaxInterruptedProvisions; i++ {
		f.interrupt("wait booted")
		run(t, r, m)
	}
	run(t, r, m)
	if m.Status.Phase != PhaseFailed || m.Status.FailureReason != "ProvisionFailed" ||
		!strings.Contains(m.Status.FailureMessage, fmt.Sprintf("interrupted %d times", MaxInterruptedProvisions)) ||
		f.count("provision") != MaxInterruptedProvisions {
		t.Fatalf("status %+v calls %v", m.Status, f.calls)
	}
}

// The failure after the last interrupted provision names where and why that provision
// stopped, so the operator can tell a crash loop of the service from a node that hangs.
func TestRepeatedServiceRestartsNameTheLastStop(t *testing.T) {
	f := newFake(node("n1", "", "compute"))
	m := machine("m1", "c1", "compute")
	m.Bootstrap = []byte("x")
	r := rec(f)
	run(t, r, m)
	steps := []string{"nodeset", "rpower boot", "wait ssh"}
	for i := 0; i < MaxInterruptedProvisions; i++ {
		f.interrupt(steps[i%len(steps)])
		run(t, r, m)
	}
	last := steps[(MaxInterruptedProvisions-1)%len(steps)]
	want := fmt.Sprintf("the infrastructure API service stopped in step %q of the last one", last)
	if m.Status.Phase != PhaseFailed || !strings.Contains(m.Status.FailureMessage, want) {
		t.Fatalf("failure message %q, want it to contain %q", m.Status.FailureMessage, want)
	}
}

// The record of a stopped operation tells an API user how to start it again. capx does not
// start a fourth provision, so a failed machine must not repeat that call.
func TestRepeatedServiceRestartsDoNotNameAnAPICall(t *testing.T) {
	f := newFake(node("n1", "", "compute"))
	m := machine("m1", "c1", "compute")
	m.Bootstrap = []byte("x")
	r := rec(f)
	run(t, r, m)
	for i := 0; i < MaxInterruptedProvisions; i++ {
		f.interrupt("wait booted")
		f.mu.Lock()
		for _, op := range f.ops {
			if op.Error != nil {
				op.Error.Message += "; check the node, and start the operation again (POST /v1/nodes/n1/provision)"
			}
		}
		f.mu.Unlock()
		run(t, r, m)
	}
	if m.Status.Phase != PhaseFailed || strings.Contains(m.Status.FailureMessage, "POST") {
		t.Fatalf("phase %s failure message %q", m.Status.Phase, m.Status.FailureMessage)
	}
}

// An operation that another owner left interrupted on the node is not a reason to retry.
func TestInterruptedOperationsOfAnotherOwnerAreNotCounted(t *testing.T) {
	f := newFake(node("n1", "", "compute"))
	for i := 0; i < MaxInterruptedProvisions; i++ {
		f.seq++
		id := fmt.Sprintf("op-%d", f.seq)
		f.ops[id] = &infra.Operation{ID: id, Node: "n1", Kind: "provision", Owner: "capx/default/c0/old/uid-old",
			State: infra.Interrupted, Step: "wait booted"}
	}
	m := machine("m1", "c1", "compute")
	m.Bootstrap = []byte("x")
	r := rec(f)
	run(t, r, m)
	f.interrupt("wait booted")
	run(t, r, m)
	if m.Status.Phase != PhaseProvisioning || f.count("provision") != 2 {
		t.Fatalf("status %+v calls %v", m.Status, f.calls)
	}
}
