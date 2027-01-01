package infra

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VersatusHPC/xcat-k8s/lifecycle"
	"github.com/VersatusHPC/xcat-k8s/reserve"
	"github.com/VersatusHPC/xcat-k8s/xcat"
)

// fakeExec records every argv and answers by the first rule whose fragment it contains.
// A rule with a gate blocks until the gate is closed.
type rule struct {
	frag string
	out  string
	err  error
	gate chan struct{}
}

type fakeExec struct {
	mu    sync.Mutex
	calls []string
	rules []rule
	hook  func(argv string) // called for every command, before the rules
}

func (f *fakeExec) on(frag, out string, err error) *fakeExec {
	f.rules = append(f.rules, rule{frag: frag, out: out, err: err})
	return f
}

func (f *fakeExec) Run(ctx context.Context, _ string, name string, args ...string) ([]byte, error) {
	argv := strings.Join(append([]string{name}, args...), " ")
	f.mu.Lock()
	f.calls = append(f.calls, argv)
	rs, hook := f.rules, f.hook
	f.mu.Unlock()
	if hook != nil {
		hook(argv)
	}
	for _, r := range rs {
		if strings.Contains(argv, r.frag) {
			if r.gate != nil {
				select {
				case <-r.gate:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return []byte(r.out), r.err
		}
	}
	return nil, nil
}

func (f *fakeExec) list() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeExec) count(frag string) int {
	n := 0
	for _, c := range f.list() {
		if strings.Contains(c, frag) {
			n++
		}
	}
	return n
}

func (f *fakeExec) inOrder(t *testing.T, frags ...string) {
	t.Helper()
	calls := f.list()
	last := -1
	for _, s := range frags {
		i := -1
		for j := last + 1; j < len(calls); j++ {
			if strings.Contains(calls[j], s) {
				i = j
				break
			}
		}
		if i < 0 {
			t.Fatalf("no call %q after position %d\ncalls:\n%s", s, last, strings.Join(calls, "\n"))
		}
		last = i
	}
}

// fakeXcat answers lsdef from a fixed node set. status, when set, gives the
// nodelist.status of a node for its n-th read.
type fakeXcat struct {
	mu     sync.Mutex
	nodes  []xcat.Node
	status func(node string, n int) string
	reads  map[string]int
}

func (c *fakeXcat) ListNodes(_ context.Context, noderange string) ([]xcat.Node, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reads == nil {
		c.reads = map[string]int{}
	}
	want := map[string]bool{}
	for _, p := range strings.Split(noderange, ",") {
		if p != "" {
			want[p] = true
		}
	}
	var out []xcat.Node
	for _, n := range c.nodes {
		match := len(want) == 0 || want[n.Name]
		for _, g := range n.Groups {
			match = match || want[g]
		}
		if !match {
			continue
		}
		if c.status != nil {
			c.reads[n.Name]++
			attrs := map[string]string{}
			for k, v := range n.Attrs {
				attrs[k] = v
			}
			attrs["status"] = c.status(n.Name, c.reads[n.Name])
			n.Attrs = attrs
		}
		out = append(out, n)
	}
	if len(out) == 0 && len(want) == 1 && !strings.HasPrefix(noderange, "k8s-") {
		return nil, fmt.Errorf("lsdef -t node -z %s: exit status 1: Error: Could not find an object named '%s' of type 'node'.", noderange, noderange)
	}
	return out, nil
}

func (c *fakeXcat) ListNetworks(context.Context) ([]xcat.Network, error) { return nil, nil }

func mk(name, groups string, extra ...string) xcat.Node {
	attrs := map[string]string{"groups": groups, "provmethod": "img9", "ip": "192.0.2.10",
		"mac": "52:54:00:00:00:01", "arch": "x86_64", "mgt": "kvm", "status": "booted"}
	for i := 0; i+1 < len(extra); i += 2 {
		attrs[extra[i]] = extra[i+1]
	}
	return xcat.NodeFromObject(xcat.Object{Name: name, Attrs: attrs})
}

func nodeJSON(name string, ready bool, boot string) string {
	st := "False"
	if ready {
		st = "True"
	}
	return fmt.Sprintf(`{"metadata":{"name":%q},"status":{"nodeInfo":{"bootID":%q},"conditions":[{"type":"Ready","status":%q}]}}`, name, boot, st)
}

type env struct {
	l    *Local
	x    *fakeExec // xCAT commands (xcat-k8s identity)
	e    *fakeExec // ssh, kubectl, ansible
	xc   *fakeXcat
	dir  string
	ctx  context.Context
	stop context.CancelFunc
}

func newEnv(t *testing.T, dir string) *env {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	ev := &env{x: &fakeExec{}, e: &fakeExec{}, dir: dir}
	ev.xc = &fakeXcat{nodes: []xcat.Node{
		mk("cp1", "k8s-cp,all"), mk("w1", "k8s-worker,all"),
		mk("n1", "compute,gpu,all", "arch", "ppc64le", "mac", "52:54:00:aa:bb:cc", "status", "standingby"),
		mk("n2", "compute,all"),
	}}
	ev.l = &Local{
		Nodes: ev.xc, XcatExec: ev.x, Exec: ev.e,
		Reservations: &reserve.Store{Dir: dir + "/reservations"},
		StateDir:     dir, CPGroup: "k8s-cp", WorkerGroup: "k8s-worker",
		Interval: time.Millisecond, Tries: 5, Sleep: func(time.Duration) {},
		NewManager: func(log io.Writer) *lifecycle.Manager {
			return &lifecycle.Manager{Exec: ev.e, XcatExec: ev.x, Nodes: ev.xc, CPGroup: "k8s-cp", WorkerGroup: "k8s-worker",
				StateDir: dir + "/lifecycle", KubesprayDir: "/ks", Ansible: "ansible-playbook", Inventory: "/inv.ini",
				WriteInventory: func(context.Context) error { return nil },
				DrainTimeout:   time.Minute, Tries: 5, Interval: time.Millisecond, Sleep: func(time.Duration) {},
				MaxActive: 1, PID: os.Getpid(), Alive: func(pid int) bool { return pid == os.Getpid() }, Log: log}
		},
	}
	ev.ctx, ev.stop = context.WithCancel(WithPrincipal(context.Background(), "capx"))
	t.Cleanup(ev.stop)
	if err := ev.l.Start(ev.ctx); err != nil {
		t.Fatal(err)
	}
	return ev
}

func (ev *env) wait(t *testing.T, id string) Operation {
	t.Helper()
	ev.l.Wait()
	op, err := ev.l.GetOperation(ev.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return op
}

func reason(t *testing.T, err error, want string) {
	t.Helper()
	if ReasonOf(err) != want {
		t.Fatalf("err = %v, want reason %s", err, want)
	}
}

func TestListNodesReadsXcatAndAddsRoleAndReservation(t *testing.T) {
	ev := newEnv(t, "")
	if _, err := ev.l.Reserve(ev.ctx, "n1", "clusterA", 0); err != nil {
		t.Fatal(err)
	}
	ns, err := ev.l.ListNodes(ev.ctx, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]Node{}
	for _, n := range ns {
		by[n.ID] = n
	}
	if len(ns) != 4 || by["cp1"].Role != RoleControlPlane || by["w1"].Role != RoleWorker || by["n1"].Role != "" {
		t.Fatalf("nodes = %+v", ns)
	}
	n1 := by["n1"]
	if n1.Arch != "ppc64le" || n1.MAC != "52:54:00:aa:bb:cc" || n1.Status != "standingby" || n1.OSImage != "img9" || n1.Mgt != "kvm" {
		t.Fatalf("n1 = %+v", n1)
	}
	if n1.Reservation == nil || n1.Reservation.Owner != "clusterA" || n1.Reservation.Principal != "capx" {
		t.Fatalf("n1 reservation = %+v", n1.Reservation)
	}
	ns, err = ev.l.ListNodes(ev.ctx, Filter{Groups: []string{"compute"}, Available: true})
	if err != nil || len(ns) != 1 || ns[0].ID != "n2" {
		t.Fatalf("available compute = %+v, %v", ns, err)
	}
	ns, _ = ev.l.ListNodes(ev.ctx, Filter{Groups: []string{"compute", "gpu"}})
	if len(ns) != 1 || ns[0].ID != "n1" {
		t.Fatalf("compute+gpu = %+v", ns)
	}
}

func TestUnknownNodeIsNotFound(t *testing.T) {
	ev := newEnv(t, "")
	_, err := ev.l.GetNode(ev.ctx, "nope")
	reason(t, err, ReasonNotFound)
	_, err = ev.l.Reserve(ev.ctx, "nope", "a", 0)
	reason(t, err, ReasonNotFound)
}

func TestReservationConflictsAreStructured(t *testing.T) {
	ev := newEnv(t, "")
	if _, err := ev.l.Reserve(ev.ctx, "n1", "A", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := ev.l.Reserve(ev.ctx, "n1", "A", 0); err != nil {
		t.Fatalf("repeated reserve: %v", err)
	}
	_, err := ev.l.Reserve(ev.ctx, "n1", "B", 0)
	reason(t, err, ReasonReservedByOther)
	reason(t, ev.l.Release(ev.ctx, "n1", "B"), ReasonReservedByOther)
	_, err = ev.l.Reserve(ev.ctx, "n1", "", 0)
	reason(t, err, ReasonInvalid)
}

func TestMutationsNeedTheReservation(t *testing.T) {
	ev := newEnv(t, "")
	_, err := ev.l.Provision(ev.ctx, "n1", "img2", "A")
	reason(t, err, ReasonNotReserved)
	ev.l.Reserve(ev.ctx, "n1", "B", 0)
	_, err = ev.l.Provision(ev.ctx, "n1", "img2", "A")
	reason(t, err, ReasonReservedByOther)
	_, err = ev.l.SetPower(ev.ctx, "n1", PowerOff, "A")
	reason(t, err, ReasonReservedByOther)
	if c := ev.x.list(); len(c) != 0 {
		t.Fatalf("xCAT commands ran: %v", c)
	}
}

func TestProvisionOfAPoolNodeInstallsAndWaitsUntilBooted(t *testing.T) {
	ev := newEnv(t, "")
	// Before rpower boot the node is booted from its old install. The first poll after it
	// can still read that stale "booted"; only a booted after "installing" is the new one.
	polls := 0
	ev.xc.status = func(node string, n int) string {
		if node != "n1" || ev.x.count("rpower n1 boot") == 0 {
			return "booted"
		}
		polls++
		if polls == 2 {
			return "installing"
		}
		return "booted"
	}
	ev.l.Reserve(ev.ctx, "n1", "A", 0)
	op, err := ev.l.Provision(ev.ctx, "n1", "img2", "A")
	if err != nil {
		t.Fatal(err)
	}
	if op.ID == "" || op.Kind != "provision" || op.Principal != "capx" || op.Owner != "A" {
		t.Fatalf("op = %+v", op)
	}
	op = ev.wait(t, op.ID)
	if op.State != Succeeded {
		t.Fatalf("op = %+v", op)
	}
	ev.x.inOrder(t, "nodeset n1 osimage=img2", "rpower n1 boot")
	ev.e.inOrder(t, "n1 true")
	if polls < 3 {
		t.Fatalf("finished on the stale booted status (polls=%d)", polls)
	}
}

// A failed nodeset or rpower boot reaches the operation error in the LocalExec form, with
// the command name once. The lab saw "nodeset: nodeset: exit status 1: ...".
func TestProvisionErrorNamesTheXcatCommandOnce(t *testing.T) {
	for _, c := range []struct{ frag, name string }{{"nodeset n1", "nodeset"}, {"rpower n1 boot", "rpower"}} {
		ev := newEnv(t, "")
		ev.x.on(c.frag, "", errors.New(c.name+": exit status 1: Error: [mn]: Cannot find the OS image"))
		ev.l.Reserve(ev.ctx, "n1", "A", 0)
		op, err := ev.l.Provision(ev.ctx, "n1", "img2", "A")
		if err != nil {
			t.Fatal(err)
		}
		op = ev.wait(t, op.ID)
		if op.State != Failed || op.Error == nil || strings.Count(op.Error.Message, c.name) != 1 ||
			!strings.Contains(op.Error.Message, "Cannot find the OS image") {
			t.Fatalf("%s: op = %+v", c.name, op.Error)
		}
	}
}

func TestProvisionThatNeverBootsFails(t *testing.T) {
	ev := newEnv(t, "")
	ev.xc.status = func(string, int) string { return "installing" }
	ev.l.Reserve(ev.ctx, "n1", "A", 0)
	op, err := ev.l.Provision(ev.ctx, "n1", "img2", "A")
	if err != nil {
		t.Fatal(err)
	}
	op = ev.wait(t, op.ID)
	if op.State != Failed || op.Error == nil || !strings.Contains(op.Error.Message, "installing") {
		t.Fatalf("op = %+v", op)
	}
}

func TestProvisionOfAWorkerDrainsThroughLifecycle(t *testing.T) {
	ev := newEnv(t, "")
	s := &fakeSeq{mu: &sync.Mutex{}, i: new(int),
		outs: []string{nodeJSON("w1", true, "a"), nodeJSON("w1", false, "a"), nodeJSON("w1", true, "b")}}
	ev.l.NewManager = wrapExec(ev, s)
	ev.l.Reserve(ev.ctx, "w1", "A", 0)
	op, err := ev.l.Provision(ev.ctx, "w1", "img3", "A")
	if err != nil {
		t.Fatal(err)
	}
	if op = ev.wait(t, op.ID); op.State != Succeeded {
		t.Fatalf("op = %+v", op)
	}
	s.f.inOrder(t, "kubectl cordon w1", "kubectl drain w1", "kubectl delete node w1")
	ev.x.inOrder(t, "nodeset w1 osimage=img3", "rpower w1 boot")
	s.f.inOrder(t, "scale.yml --limit w1", "kubectl uncordon w1")
}

// fakeSeq answers "kubectl get node" from outs in order, the last one repeating.
type fakeSeq struct {
	mu   *sync.Mutex
	i    *int
	outs []string
	f    fakeExec
}

func (s *fakeSeq) Run(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	out, err := s.f.Run(ctx, dir, name, args...)
	if strings.Contains(strings.Join(args, " "), "kubectl get node") {
		s.mu.Lock()
		defer s.mu.Unlock()
		o := s.outs[len(s.outs)-1]
		if *s.i < len(s.outs) {
			o = s.outs[*s.i]
		}
		*s.i++
		if msg, ok := strings.CutPrefix(o, "ERR:"); ok {
			return nil, errors.New(msg)
		}
		return []byte(o), nil
	}
	return out, err
}

func wrapExec(ev *env, ex *fakeSeq) func(io.Writer) *lifecycle.Manager {
	orig := ev.l.NewManager
	return func(log io.Writer) *lifecycle.Manager {
		m := orig(log)
		m.Exec = ex
		return m
	}
}

func TestPowerOffOfAWorkerDrainsFirst(t *testing.T) {
	ev := newEnv(t, "")
	s := &fakeSeq{mu: &sync.Mutex{}, i: new(int), outs: []string{nodeJSON("w1", true, "a")}}
	ev.l.NewManager = wrapExec(ev, s)
	ev.l.Reserve(ev.ctx, "w1", "A", 0)
	op, err := ev.l.SetPower(ev.ctx, "w1", PowerOff, "A")
	if err != nil {
		t.Fatal(err)
	}
	if op = ev.wait(t, op.ID); op.State != Succeeded || op.Kind != "power-off" {
		t.Fatalf("op = %+v", op)
	}
	s.f.inOrder(t, "kubectl cordon w1", "kubectl drain w1")
	ev.x.inOrder(t, "rpower w1 off")
}

func TestFailedDrainFailsTheOperationWithAReason(t *testing.T) {
	ev := newEnv(t, "")
	s := &fakeSeq{mu: &sync.Mutex{}, i: new(int), outs: []string{nodeJSON("w1", true, "a")}}
	s.f.on("kubectl drain w1", "", errors.New("Cannot evict pod as it would violate the pod's disruption budget"))
	ev.l.NewManager = wrapExec(ev, s)
	ev.l.Reserve(ev.ctx, "w1", "A", 0)
	op, _ := ev.l.SetPower(ev.ctx, "w1", PowerReboot, "A")
	op = ev.wait(t, op.ID)
	if op.State != Failed || op.Error == nil || op.Error.Reason != ReasonUnsafe || !strings.Contains(op.Error.Message, "disruption budget") {
		t.Fatalf("op = %+v", op)
	}
	if ev.x.count("rpower") != 0 {
		t.Fatalf("rpower ran: %v", ev.x.list())
	}
}

func TestPowerOfAPoolNodeIsPlainRpower(t *testing.T) {
	ev := newEnv(t, "")
	ev.l.Reserve(ev.ctx, "n1", "A", 0)
	op, err := ev.l.SetPower(ev.ctx, "n1", PowerReboot, "A")
	if err != nil {
		t.Fatal(err)
	}
	if op = ev.wait(t, op.ID); op.State != Succeeded {
		t.Fatalf("op = %+v", op)
	}
	ev.x.inOrder(t, "rpower n1 reset")
	_, err = ev.l.SetPower(ev.ctx, "n1", PowerState("explode"), "A")
	reason(t, err, ReasonInvalid)
}

func TestControlPlaneIsRefused(t *testing.T) {
	ev := newEnv(t, "")
	ev.l.Reserve(ev.ctx, "cp1", "A", 0)
	_, err := ev.l.SetPower(ev.ctx, "cp1", PowerOff, "A")
	reason(t, err, ReasonUnsafe)
	_, err = ev.l.Provision(ev.ctx, "cp1", "img", "A")
	reason(t, err, ReasonUnsafe)
	if ev.x.count("rpower")+ev.x.count("nodeset") != 0 {
		t.Fatalf("xCAT commands ran: %v", ev.x.list())
	}
}

func TestIdempotencyKeyReturnsTheSameOperation(t *testing.T) {
	ev := newEnv(t, "")
	ev.l.Reserve(ev.ctx, "n1", "A", 0)
	ev.l.Reserve(ev.ctx, "n2", "A", 0)
	ctx := WithIdempotencyKey(ev.ctx, "key-1")
	a, err := ev.l.SetPower(ctx, "n1", PowerReboot, "A")
	if err != nil {
		t.Fatal(err)
	}
	ev.l.Wait()
	b, err := ev.l.SetPower(ctx, "n1", PowerReboot, "A")
	if err != nil || b.ID != a.ID {
		t.Fatalf("second call: %+v, %v (first %s)", b, err, a.ID)
	}
	ev.l.Wait()
	if n := ev.x.count("rpower n1 reset"); n != 1 {
		t.Fatalf("rpower ran %d times", n)
	}
	_, err = ev.l.SetPower(ctx, "n2", PowerReboot, "A")
	reason(t, err, ReasonIdempotency)
}

func TestSecondOperationOnABusyNodeIsRefused(t *testing.T) {
	ev := newEnv(t, "")
	gate := make(chan struct{})
	ev.x.rules = append(ev.x.rules, rule{frag: "rpower n1 off", gate: gate})
	ev.l.Reserve(ev.ctx, "n1", "A", 0)
	op, err := ev.l.SetPower(ev.ctx, "n1", PowerOff, "A")
	if err != nil {
		t.Fatal(err)
	}
	_, err = ev.l.SetPower(ev.ctx, "n1", PowerOn, "A")
	reason(t, err, ReasonBusy)
	reason(t, ev.l.Release(ev.ctx, "n1", "A"), ReasonBusy)
	n, _ := ev.l.GetNode(ev.ctx, "n1")
	if n.Operation != op.ID {
		t.Fatalf("node operation = %q, want %q", n.Operation, op.ID)
	}
	close(gate)
	if op = ev.wait(t, op.ID); op.State != Succeeded {
		t.Fatalf("op = %+v", op)
	}
	if err := ev.l.Release(ev.ctx, "n1", "A"); err != nil {
		t.Fatalf("release after the operation: %v", err)
	}
}

func TestRunningOperationIsInterruptedAfterARestart(t *testing.T) {
	ev := newEnv(t, "")
	gate := make(chan struct{})
	ev.x.rules = append(ev.x.rules, rule{frag: "rpower n1 off", gate: gate})
	ev.l.Reserve(ev.ctx, "n1", "A", 0)
	op, err := ev.l.SetPower(ev.ctx, "n1", PowerOff, "A")
	if err != nil {
		t.Fatal(err)
	}
	// A second service on the same state directory stands for the restarted one.
	ev2 := newEnv(t, ev.dir)
	got, err := ev2.l.GetOperation(ev2.ctx, op.ID)
	if err != nil || got.State != Interrupted || got.Owner != "A" {
		t.Fatalf("after restart: %+v, %v", got, err)
	}
	ops, _ := ev2.l.ListOperations(ev2.ctx, "n1")
	if len(ops) != 1 {
		t.Fatalf("operations of n1 = %+v", ops)
	}
	if _, err := ev2.l.SetPower(ev2.ctx, "n1", PowerOn, "A"); err != nil {
		t.Fatalf("an interrupted operation still blocks the node: %v", err)
	}
	ev2.l.Wait()
	close(gate)
	ev.l.Wait()
}

// A graceful stop of the service cancels the running operation. Its record names the stop,
// as after a hard restart, and not the canceled context.
func TestRunningOperationNamesAGracefulStop(t *testing.T) {
	ev := newEnv(t, "")
	gate := make(chan struct{})
	defer close(gate)
	ev.x.rules = append(ev.x.rules, rule{frag: "rpower n1 off", gate: gate})
	ev.l.Reserve(ev.ctx, "n1", "A", 0)
	op, err := ev.l.SetPower(ev.ctx, "n1", PowerOff, "A")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1000 && ev.x.count("rpower n1 off") == 0; i++ {
		time.Sleep(time.Millisecond)
	}
	ev.stop()
	ev.l.Wait()
	// The next service reads the record that the stopped one wrote.
	ev2 := newEnv(t, ev.dir)
	got, err := ev2.l.GetOperation(ev2.ctx, op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != Interrupted || got.Error == nil {
		t.Fatalf("after a graceful stop: %+v", got)
	}
	if !strings.Contains(got.Error.Message, "the service stopped during step") {
		t.Errorf("message does not name the stop: %q", got.Error.Message)
	}
	if strings.Contains(got.Error.Message, "context canceled") {
		t.Errorf("message names the canceled context: %q", got.Error.Message)
	}
}

func TestStatusReportsPowerReservationAndOperation(t *testing.T) {
	ev := newEnv(t, "")
	ev.x.on("rpower n1 stat", "n1: off\n", nil)
	ev.l.Reserve(ev.ctx, "n1", "A", 0)
	op, _ := ev.l.SetPower(ev.ctx, "n1", PowerOff, "A")
	ev.l.Wait()
	st, err := ev.l.GetStatus(ev.ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if st.Power != "off" || st.Status != "standingby" || st.Reservation == nil || st.Operation == nil || st.Operation.ID != op.ID {
		t.Fatalf("status = %+v", st)
	}
}

// A consumer polls the operation; it must see the lifecycle step, not only the kind.
func TestWorkerOperationReportsTheLifecycleStep(t *testing.T) {
	ev := newEnv(t, "")
	s := &fakeSeq{mu: &sync.Mutex{}, i: new(int), outs: []string{nodeJSON("w1", true, "a")}}
	ev.l.NewManager = wrapExec(ev, s)
	ev.l.Reserve(ev.ctx, "w1", "A", 0)
	op, _ := ev.l.SetPower(ev.ctx, "w1", PowerOff, "A")
	if op = ev.wait(t, op.ID); op.Step != "lifecycle poweroff: off" {
		t.Fatalf("step = %q", op.Step)
	}
}

// chdefHook makes the fake xCAT apply "chdef <node> -p|-m groups=<g>" to its node set.
func chdefHook(ev *env) func(string) {
	return func(argv string) {
		f := strings.Fields(argv)
		if len(f) != 4 || f[0] != "chdef" || !strings.HasPrefix(f[3], "groups=") {
			return
		}
		g := strings.TrimPrefix(f[3], "groups=")
		ev.xc.mu.Lock()
		defer ev.xc.mu.Unlock()
		for i, n := range ev.xc.nodes {
			if n.Name != f[1] {
				continue
			}
			var gs []string
			for _, x := range n.Groups {
				if x != g {
					gs = append(gs, x)
				}
			}
			if f[2] == "-p" {
				gs = append([]string{g}, gs...)
			}
			ev.xc.nodes[i] = mk(n.Name, strings.Join(gs, ","))
		}
	}
}

func clockAt(ev *env) *time.Time {
	t := time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)
	ev.l.Now = func() time.Time { return t }
	ev.l.Reservations.Now = func() time.Time { return t }
	return &t
}

// An expired reservation frees the node: it is available again, its old owner can no
// longer change it, and another owner can take it.
func TestExpiredReservationReturnsTheNodeToThePool(t *testing.T) {
	ev := newEnv(t, "")
	now := clockAt(ev)
	if r, err := ev.l.Reserve(ev.ctx, "n2", "A", time.Minute); err != nil || r.Expires == nil {
		t.Fatalf("reserve: %+v %v", r, err)
	}
	avail := func() bool {
		ns, _ := ev.l.ListNodes(ev.ctx, Filter{Groups: []string{"compute"}, Available: true})
		for _, n := range ns {
			if n.ID == "n2" {
				return true
			}
		}
		return false
	}
	if avail() {
		t.Fatal("n2 available while reserved")
	}
	*now = now.Add(2 * time.Minute)
	if !avail() {
		t.Fatal("n2 not available after expiry")
	}
	_, err := ev.l.SetPower(ev.ctx, "n2", PowerOff, "A")
	reason(t, err, ReasonNotReserved)
	if r, err := ev.l.Reserve(ev.ctx, "n2", "B", time.Minute); err != nil || r.Owner != "B" {
		t.Fatalf("take over: %+v %v", r, err)
	}
	if ev.x.count("rpower") != 0 {
		t.Fatalf("rpower ran: %v", ev.x.list())
	}
}

func TestDefaultReservationLimitApplies(t *testing.T) {
	ev := newEnv(t, "")
	now := clockAt(ev)
	ev.l.DefaultTTL = 10 * time.Minute
	r, err := ev.l.Reserve(ev.ctx, "n2", "A", 0)
	if err != nil || r.Expires == nil || !r.Expires.Equal(now.Add(10*time.Minute)) {
		t.Fatalf("reserve: %+v %v", r, err)
	}
	_, err = ev.l.Reserve(ev.ctx, "n2", "A", -time.Second)
	reason(t, err, ReasonInvalid)
}

// The node of a running operation must not change owner, even when the owner stopped
// renewing: the new owner would act on a node that is still being changed.
func TestReservationCannotBeTakenWhileAnOperationRuns(t *testing.T) {
	ev := newEnv(t, "")
	now := clockAt(ev)
	gate := make(chan struct{})
	ev.x.rules = append(ev.x.rules, rule{frag: "rpower n1 off", gate: gate})
	ev.l.Reserve(ev.ctx, "n1", "A", time.Minute)
	op, err := ev.l.SetPower(ev.ctx, "n1", PowerOff, "A")
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(5 * time.Minute)
	_, err = ev.l.Reserve(ev.ctx, "n1", "B", time.Minute)
	reason(t, err, ReasonBusy)
	if ns, _ := ev.l.ListNodes(ev.ctx, Filter{Groups: []string{"gpu"}, Available: true}); len(ns) != 0 {
		t.Fatalf("available while an operation runs: %+v", ns)
	}
	close(gate)
	if op = ev.wait(t, op.ID); op.State != Succeeded {
		t.Fatalf("op = %+v", op)
	}
	if r, err := ev.l.Reserve(ev.ctx, "n1", "B", time.Minute); err != nil || r.Owner != "B" {
		t.Fatalf("after the operation: %+v %v", r, err)
	}
}

// Remove drains and deletes the worker, then takes it out of the worker group, so the
// node is a pool node again and a later Provision installs it as one.
func TestRemoveReturnsAWorkerToThePool(t *testing.T) {
	ev := newEnv(t, "")
	ev.x.hook = chdefHook(ev)
	s := &fakeSeq{mu: &sync.Mutex{}, i: new(int), outs: []string{nodeJSON("w1", true, "a")}}
	ev.l.NewManager = wrapExec(ev, s)
	ev.l.Reserve(ev.ctx, "w1", "A", 0)
	op, err := ev.l.Remove(ev.ctx, "w1", "A")
	if err != nil {
		t.Fatal(err)
	}
	if op = ev.wait(t, op.ID); op.State != Succeeded || op.Kind != "remove" {
		t.Fatalf("op = %+v", op)
	}
	s.f.inOrder(t, "kubectl cordon w1", "kubectl drain w1", "kubectl delete node w1")
	ev.x.inOrder(t, "rpower w1 off", "chdef w1 -m groups=k8s-worker")
	if n, _ := ev.l.GetNode(ev.ctx, "w1"); n.Role != "" {
		t.Fatalf("role after remove = %q", n.Role)
	}
}

func TestRemoveAndAddRefuseTheWrongKindOfNode(t *testing.T) {
	ev := newEnv(t, "")
	ev.l.Reserve(ev.ctx, "n1", "A", 0)
	ev.l.Reserve(ev.ctx, "w1", "A", 0)
	_, err := ev.l.Remove(ev.ctx, "n1", "A")
	reason(t, err, ReasonInvalid)
	_, err = ev.l.Add(ev.ctx, "w1", "", "A")
	reason(t, err, ReasonInvalid)
	_, err = ev.l.Remove(ev.ctx, "w1", "B")
	reason(t, err, ReasonReservedByOther)
	if c := ev.x.list(); len(c) != 0 {
		t.Fatalf("xCAT commands ran: %v", c)
	}
}

// Add puts a pool node in the worker group, installs it and joins it.
func TestAddJoinsAPoolNode(t *testing.T) {
	ev := newEnv(t, "")
	ev.x.hook = chdefHook(ev)
	s := &fakeSeq{mu: &sync.Mutex{}, i: new(int),
		outs: []string{`ERR:Error from server (NotFound): nodes "n2" not found`, nodeJSON("n2", true, "b")}}
	ev.l.NewManager = wrapExec(ev, s)
	ev.l.Reserve(ev.ctx, "n2", "A", 0)
	op, err := ev.l.Add(ev.ctx, "n2", "img7", "A")
	if err != nil {
		t.Fatal(err)
	}
	if op = ev.wait(t, op.ID); op.State != Succeeded || op.Kind != "add" || op.Image != "img7" {
		t.Fatalf("op = %+v", op)
	}
	ev.x.inOrder(t, "chdef n2 -p groups=k8s-worker", "nodeset n2 osimage=img7", "rpower n2 boot")
	s.f.inOrder(t, "scale.yml --limit n2", "kubectl uncordon n2")
	if n, _ := ev.l.GetNode(ev.ctx, "n2"); n.Role != RoleWorker {
		t.Fatalf("role after add = %q", n.Role)
	}
}

// Resume finishes a worker operation that a service restart interrupted.
func TestResumeFinishesAnInterruptedWorkerOperation(t *testing.T) {
	ev := newEnv(t, "")
	gate := make(chan struct{})
	ev.x.rules = append(ev.x.rules, rule{frag: "rpower w1 reset", gate: gate})
	s := &fakeSeq{mu: &sync.Mutex{}, i: new(int), outs: []string{nodeJSON("w1", true, "a")}}
	ev.l.NewManager = wrapExec(ev, s)
	ev.l.Reserve(ev.ctx, "w1", "A", 0)
	op, err := ev.l.SetPower(ev.ctx, "w1", PowerReboot, "A")
	if err != nil {
		t.Fatal(err)
	}
	for ev.x.count("rpower w1 reset") == 0 {
		time.Sleep(time.Millisecond)
	}
	ev.stop() // the service stops in the middle of the reset step
	if op = ev.wait(t, op.ID); op.State != Interrupted {
		t.Fatalf("op = %+v", op)
	}
	ev2 := newEnv(t, ev.dir)
	s2 := &fakeSeq{mu: &sync.Mutex{}, i: new(int), outs: []string{nodeJSON("w1", true, "b")}}
	orig := wrapExec(ev2, s2)
	ev2.l.NewManager = func(log io.Writer) *lifecycle.Manager {
		m := orig(log)
		m.Alive = func(int) bool { return false } // the old service is gone
		return m
	}
	_, err = ev2.l.Resume(ev2.ctx, "w1", "B")
	reason(t, err, ReasonReservedByOther)
	op2, err := ev2.l.Resume(ev2.ctx, "w1", "A")
	if err != nil {
		t.Fatal(err)
	}
	if op2 = ev2.wait(t, op2.ID); op2.State != Succeeded || op2.Kind != "resume" {
		t.Fatalf("resume op = %+v", op2)
	}
	if ev2.x.count("rpower w1 reset") != 1 {
		t.Fatalf("reset not repeated: %v", ev2.x.list())
	}
	s2.f.inOrder(t, "kubectl uncordon w1")
	_, err = ev2.l.Resume(ev2.ctx, "w1", "A")
	reason(t, err, ReasonInvalid) // nothing left to resume
}

// bootEnv returns an env whose n1 installs and boots like the pool provision test.
func bootEnv(t *testing.T) *env {
	ev := newEnv(t, "")
	polls := 0
	ev.xc.status = func(node string, n int) string {
		if node != "n1" || ev.x.count("rpower n1 boot") == 0 {
			return "booted"
		}
		polls++
		if polls == 2 {
			return "installing"
		}
		return "booted"
	}
	ev.l.Reserve(ev.ctx, "n1", "A", 0)
	return ev
}

// The bootstrap data of a Cluster API machine carries join credentials. It goes to the
// node over ssh as a cloud-init NoCloud seed, after the install, and is not kept in the
// operation record.
func TestProvisionDeliversBootstrapDataAsACloudInitSeed(t *testing.T) {
	ev := bootEnv(t)
	data := "#cloud-config\nruncmd: [kubeadm join secret-token]\n"
	var seen string
	var mode os.FileMode
	ev.e.hook = func(argv string) {
		f := strings.Fields(argv)
		if f[0] != "scp" {
			return
		}
		src := f[len(f)-2]
		b, _ := os.ReadFile(src)
		st, _ := os.Stat(src)
		seen, mode = string(b), st.Mode().Perm()
		t.Cleanup(func() {
			if _, err := os.Stat(src); err == nil {
				t.Errorf("bootstrap file %s left on the management node", src)
			}
		})
	}
	op, err := ev.l.ProvisionWithBootstrap(ev.ctx, "n1", "img2", "A", []byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if op = ev.wait(t, op.ID); op.State != Succeeded || op.Kind != "provision" {
		t.Fatalf("op = %+v", op)
	}
	ev.x.inOrder(t, "nodeset n1 osimage=img2", "rpower n1 boot")
	ev.e.inOrder(t, "n1 true", "n1 mkdir -m 700 -p /var/lib/cloud/seed/nocloud",
		"n1:/var/lib/cloud/seed/nocloud/user-data", "cloud-init init")
	if seen != data || mode != 0o600 {
		t.Fatalf("copied %q mode %o", seen, mode)
	}
	var meta string
	for _, c := range ev.e.list() {
		if strings.Contains(c, "meta-data") {
			meta = c
		}
	}
	if !strings.Contains(meta, "instance-id: n1-"+op.ID) || !strings.Contains(meta, "local-hostname: n1") {
		t.Fatalf("meta-data command: %q", meta)
	}
	files, _ := os.ReadDir(ev.dir + "/ops")
	for _, f := range files {
		if b, _ := os.ReadFile(ev.dir + "/ops/" + f.Name()); strings.Contains(string(b), "secret-token") {
			t.Fatalf("bootstrap data kept in %s", f.Name())
		}
	}
}

func TestFailedBootstrapFailsTheProvision(t *testing.T) {
	ev := bootEnv(t)
	ev.e.on("cloud-init init", "", errors.New("exit status 1: cloud-init: command not found"))
	op, _ := ev.l.ProvisionWithBootstrap(ev.ctx, "n1", "img2", "A", []byte("#cloud-config\n"))
	op = ev.wait(t, op.ID)
	if op.State != Failed || op.Error == nil || !strings.Contains(op.Error.Message, "cloud-init: command not found") {
		t.Fatalf("op = %+v", op)
	}
}

// Cluster API matches a Node to its Machine by spec.providerID. The kubelet reads it from
// the bootstrap data, and the bootstrap data reads it from the NoCloud meta-data.
func TestBootstrapMetaDataCarriesTheProviderID(t *testing.T) {
	ev := bootEnv(t)
	op, _ := ev.l.ProvisionWithBootstrap(ev.ctx, "n1", "img2", "A", []byte("#cloud-config\n"))
	if op = ev.wait(t, op.ID); op.State != Succeeded {
		t.Fatalf("op = %+v", op)
	}
	var meta string
	for _, c := range ev.e.list() {
		if strings.Contains(c, "meta-data") {
			meta = c
		}
	}
	if !strings.Contains(meta, "'provider-id: xcat:///n1'") {
		t.Fatalf("meta-data command: %q", meta)
	}
}

// The Cluster API bootstrap contract: bootstrap data writes the sentinel file when it
// succeeds. kubeadm can fail while cloud-init still exits 0, so the sentinel decides.
func TestBootstrapWithoutTheSentinelFailsTheProvision(t *testing.T) {
	ev := bootEnv(t)
	ev.e.on("test -f /run/cluster-api/bootstrap-success.complete", "", errors.New("exit status 1"))
	op, _ := ev.l.ProvisionWithBootstrap(ev.ctx, "n1", "img2", "A", []byte("#cloud-config\n"))
	op = ev.wait(t, op.ID)
	if op.State != Failed || op.Error == nil || op.Error.Reason != ReasonBootstrapFailed ||
		!strings.Contains(op.Error.Message, "no /run/cluster-api/bootstrap-success.complete") {
		t.Fatalf("op = %+v", op)
	}
	ev.e.inOrder(t, "cloud-init modules --mode=final", "test -f /run/cluster-api/bootstrap-success.complete")
}

// A failed kubeadm leaves its reason in the node's cloud-init log. The operation error
// carries the error lines, without the bootstrap token.
func TestFailedBootstrapReportsTheNodeError(t *testing.T) {
	ev := bootEnv(t)
	ev.e.on("cloud-init init", "", errors.New("exit status 1"))
	ev.e.on("tail -n 20 /var/log/cloud-init-output.log", "[preflight] Running pre-flight checks\n"+
		"error execution phase preflight: none of the public keys \"sha256:00\" are pinned\n"+
		"error: token abcdef.0123456789abcdef rejected\n"+
		"Cloud-init v. 24.4 finished\n", nil)
	op, _ := ev.l.ProvisionWithBootstrap(ev.ctx, "n1", "img2", "A", []byte("#cloud-config\n"))
	op = ev.wait(t, op.ID)
	if op.State != Failed || op.Error == nil || op.Error.Reason != ReasonBootstrapFailed {
		t.Fatalf("op = %+v", op)
	}
	m := op.Error.Message
	if !strings.Contains(m, "none of the public keys") || !strings.Contains(m, "token <redacted> rejected") {
		t.Fatalf("message %q", m)
	}
	if strings.Contains(m, "0123456789abcdef") || strings.Contains(m, "pre-flight checks") || strings.Contains(m, "finished") {
		t.Fatalf("message %q", m)
	}
}

// A restart of the service cancels the ssh session that runs cloud-init. cloud-init
// runs in a transient systemd unit on the node, so kubeadm is not stopped half way.
func TestBootstrapRunsCloudInitInAUnitOnTheNode(t *testing.T) {
	ev := bootEnv(t)
	op, _ := ev.l.ProvisionWithBootstrap(ev.ctx, "n1", "img2", "A", []byte("#cloud-config\n"))
	if op = ev.wait(t, op.ID); op.State != Succeeded {
		t.Fatalf("op = %+v", op)
	}
	var run string
	for _, c := range ev.e.list() {
		if strings.Contains(c, "cloud-init init") {
			run = c
		}
	}
	unit := strings.Index(run, "systemd-run --unit=capx-bootstrap --collect --wait ")
	if unit < 0 || strings.Index(run, "cloud-init clean") < unit || strings.Index(run, "cloud-init modules --mode=final") < unit {
		t.Fatalf("cloud-init does not run in the capx-bootstrap unit: %q", run)
	}
}

// BootstrapState asks the node: the sentinel first, then the bootstrap unit.
func TestBootstrapStateReadsTheNode(t *testing.T) {
	for _, tc := range []struct{ out, want string }{
		{"Succeeded\n", BootstrapSucceeded}, {"Running\n", BootstrapRunning}, {"Failed\n", BootstrapFailed},
	} {
		ev := newEnv(t, "")
		ev.e.on("is-active capx-bootstrap", tc.out, nil)
		st, err := ev.l.BootstrapState(ev.ctx, "n1")
		if err != nil || st.State != tc.want || st.Node != "n1" {
			t.Fatalf("out %q: state %+v err %v", tc.out, st, err)
		}
		c := ev.e.list()
		if len(c) != 1 || !strings.Contains(c[0], "ssh") || !strings.Contains(c[0], " n1 ") ||
			strings.Index(c[0], "test -f "+BootstrapSentinel) > strings.Index(c[0], "is-active capx-bootstrap") {
			t.Fatalf("calls %v", c)
		}
	}
}

// An unreachable node or an answer it cannot read is an error, never a state: capx must
// not install a node again because ssh failed.
func TestBootstrapStateWithoutAnAnswerIsAnError(t *testing.T) {
	ev := newEnv(t, "")
	ev.e.on("is-active capx-bootstrap", "", errors.New("exit status 255: No route to host"))
	_, err := ev.l.BootstrapState(ev.ctx, "n1")
	reason(t, err, ReasonInternal)
	if !strings.Contains(err.Error(), "No route to host") {
		t.Fatalf("err %v", err)
	}
	ev = newEnv(t, "")
	ev.e.on("is-active capx-bootstrap", "bash: systemctl: command not found\n", nil)
	st, err := ev.l.BootstrapState(ev.ctx, "n1")
	if err == nil || !strings.Contains(err.Error(), "unexpected answer") {
		t.Fatalf("state %+v err %v", st, err)
	}
	ev = newEnv(t, "")
	_, err = ev.l.BootstrapState(ev.ctx, "nx")
	reason(t, err, ReasonNotFound)
	if c := ev.e.list(); len(c) != 0 {
		t.Fatalf("ssh to an unknown node: %v", c)
	}
}

func TestBootstrapIsOnlyForPoolNodes(t *testing.T) {
	ev := newEnv(t, "")
	ev.l.Reserve(ev.ctx, "w1", "A", 0)
	_, err := ev.l.ProvisionWithBootstrap(ev.ctx, "w1", "img2", "A", []byte("x"))
	reason(t, err, ReasonInvalid)
	if c := ev.x.list(); len(c) != 0 {
		t.Fatalf("xCAT commands ran: %v", c)
	}
}

// interruptedW1 leaves w1 with an interrupted reboot journal and returns a restarted service.
func interruptedW1(t *testing.T) *env {
	ev := newEnv(t, "")
	gate := make(chan struct{})
	ev.x.rules = append(ev.x.rules, rule{frag: "rpower w1 reset", gate: gate})
	s := &fakeSeq{mu: &sync.Mutex{}, i: new(int), outs: []string{nodeJSON("w1", true, "a")}}
	ev.l.NewManager = wrapExec(ev, s)
	ev.l.Reserve(ev.ctx, "w1", "A", 0)
	op, _ := ev.l.SetPower(ev.ctx, "w1", PowerReboot, "A")
	for ev.x.count("rpower w1 reset") == 0 {
		time.Sleep(time.Millisecond)
	}
	ev.stop()
	ev.wait(t, op.ID)
	ev2 := newEnv(t, ev.dir)
	orig := wrapExec(ev2, &fakeSeq{mu: &sync.Mutex{}, i: new(int), outs: []string{nodeJSON("w1", true, "b")}})
	ev2.l.NewManager = func(log io.Writer) *lifecycle.Manager {
		m := orig(log)
		m.Alive = func(int) bool { return false }
		return m
	}
	return ev2
}

// A new operation on a worker with an interrupted journal fails inside lifecycle. The
// API must refuse it before it answers 202, and name resume.
func TestOperationOnAnInterruptedWorkerIsRefusedAtOnce(t *testing.T) {
	ev := interruptedW1(t)
	before := len(ev.x.list())
	_, err := ev.l.SetPower(ev.ctx, "w1", PowerOff, "A")
	reason(t, err, ReasonBusy)
	if !strings.Contains(err.Error(), "resume") {
		t.Fatalf("err = %v", err)
	}
	_, err = ev.l.Provision(ev.ctx, "w1", "img2", "A")
	reason(t, err, ReasonBusy)
	_, err = ev.l.Remove(ev.ctx, "w1", "A")
	reason(t, err, ReasonBusy)
	if ops, _ := ev.l.ListOperations(ev.ctx, "w1"); len(ops) != 1 {
		t.Fatalf("operations recorded: %+v", ops)
	}
	if len(ev.x.list()) != before {
		t.Fatalf("xCAT commands ran: %v", ev.x.list()[before:])
	}
}

// A powered-off worker is parked, not interrupted: power on must still start.
func TestParkedWorkerCanStillBePoweredOn(t *testing.T) {
	ev := newEnv(t, "")
	s := &fakeSeq{mu: &sync.Mutex{}, i: new(int), outs: []string{nodeJSON("w1", true, "a")}}
	ev.l.NewManager = wrapExec(ev, s)
	ev.l.Reserve(ev.ctx, "w1", "A", 0)
	op, _ := ev.l.SetPower(ev.ctx, "w1", PowerOff, "A")
	ev.wait(t, op.ID)
	s.mu.Lock()
	s.outs, *s.i = []string{nodeJSON("w1", true, "b")}, 0 // the node boots again
	s.mu.Unlock()
	op, err := ev.l.SetPower(ev.ctx, "w1", PowerOn, "A")
	if err != nil {
		t.Fatalf("power on of a parked worker: %v", err)
	}
	if op = ev.wait(t, op.ID); op.State != Succeeded {
		t.Fatalf("op = %+v", op)
	}
}

// statOff makes "rpower n1 stat" answer on, and off from its call number after on.
func statOff(ev *env, after int) *int {
	n := 0
	ev.x.on("rpower n1 stat", "n1: on", nil)
	ev.x.hook = func(argv string) {
		if argv != "rpower n1 stat" {
			return
		}
		n++
		if n == after {
			ev.x.mu.Lock()
			ev.x.rules = append([]rule{{frag: "rpower n1 stat", out: "n1: off"}}, ev.x.rules...)
			ev.x.mu.Unlock()
		}
	}
	return &n
}

// A pool node is shut down by its OS first, so its services stop in order; a control
// plane gives up its virtual IP on the way down. rpower off cuts the power at once.
func TestPowerOffOfAPoolNodeShutsDownFirst(t *testing.T) {
	ev := newEnv(t, "")
	stats := statOff(ev, 2)
	ev.l.Reserve(ev.ctx, "n1", "A", 0)
	op, err := ev.l.SetPower(ev.ctx, "n1", PowerOff, "A")
	if err != nil {
		t.Fatal(err)
	}
	if op = ev.wait(t, op.ID); op.State != Succeeded {
		t.Fatalf("op = %+v", op)
	}
	ev.x.inOrder(t, "rpower n1 softoff", "rpower n1 stat")
	if n := ev.x.count("rpower n1 off"); n != 0 || *stats != 3 {
		t.Fatalf("rpower off %d times, stat %d times\n%s", n, *stats, strings.Join(ev.x.list(), "\n"))
	}
}

// A node that does not stop within the shutdown polls is powered off.
func TestPowerOffOfAPoolNodeThatDoesNotStopCutsThePower(t *testing.T) {
	ev := newEnv(t, "")
	ev.l.ShutdownTries = 3
	stats := statOff(ev, 100)
	ev.l.Reserve(ev.ctx, "n1", "A", 0)
	op, err := ev.l.SetPower(ev.ctx, "n1", PowerOff, "A")
	if err != nil {
		t.Fatal(err)
	}
	if op = ev.wait(t, op.ID); op.State != Succeeded {
		t.Fatalf("op = %+v", op)
	}
	ev.x.inOrder(t, "rpower n1 softoff", "rpower n1 stat", "rpower n1 off")
	if n := ev.x.count("rpower n1 off"); n != 1 || *stats != 3 {
		t.Fatalf("rpower off %d times, stat %d times", n, *stats)
	}
}

// A node that never finished an install has no service to stop in order and no virtual
// IP to give up. Power cut skips the OS shutdown and its polls.
func TestPowerCutOfAPoolNodeSkipsTheShutdown(t *testing.T) {
	ev := newEnv(t, "")
	stats := statOff(ev, 100)
	ev.l.Reserve(ev.ctx, "n1", "A", 0)
	op, err := ev.l.SetPower(ev.ctx, "n1", PowerCut, "A")
	if err != nil {
		t.Fatal(err)
	}
	if op = ev.wait(t, op.ID); op.State != Succeeded || op.Kind != "power-cut" {
		t.Fatalf("op = %+v", op)
	}
	if n := ev.x.count("rpower n1 off"); n != 1 || ev.x.count("softoff") != 0 || *stats != 0 {
		t.Fatalf("rpower off %d times, stat %d times\n%s", n, *stats, strings.Join(ev.x.list(), "\n"))
	}
}

// A Kubernetes worker is drained before it stops; a power cut would skip the drain.
func TestPowerCutOfAWorkerIsRefused(t *testing.T) {
	ev := newEnv(t, "")
	ev.l.Reserve(ev.ctx, "w1", "A", 0)
	_, err := ev.l.SetPower(ev.ctx, "w1", PowerCut, "A")
	reason(t, err, ReasonUnsafe)
	if n := ev.x.count("rpower"); n != 0 {
		t.Fatalf("xCAT commands ran: %v", ev.x.list())
	}
}

// A graceful stop of a provision on a pool node: that operation runs no lifecycle, so the
// record must not send its reader to resume, which refuses a pool node.
func TestStoppedProvisionOfAPoolNodeNamesANewProvision(t *testing.T) {
	ev := newEnv(t, "")
	gate := make(chan struct{})
	defer close(gate)
	ev.x.rules = append(ev.x.rules, rule{frag: "nodeset n1", gate: gate})
	ev.l.Reserve(ev.ctx, "n1", "A", 0)
	op, err := ev.l.ProvisionWithBootstrap(ev.ctx, "n1", "img2", "A", []byte("#cloud-config\n"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1000 && ev.x.count("nodeset n1") == 0; i++ {
		time.Sleep(time.Millisecond)
	}
	ev.stop()
	ev.l.Wait()
	ev2 := newEnv(t, ev.dir)
	got, err := ev2.l.GetOperation(ev2.ctx, op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != Interrupted || got.Error == nil {
		t.Fatalf("after a graceful stop: %+v", got)
	}
	msg := got.Error.Message
	if strings.Contains(msg, "/resume") {
		t.Errorf("message sends a pool node to resume: %q", msg)
	}
	if !strings.Contains(msg, `step "nodeset"`) || !strings.Contains(msg, "POST /v1/nodes/n1/provision") {
		t.Errorf("message does not name the step and a new provision: %q", msg)
	}
	if _, err := ev2.l.Resume(ev2.ctx, "n1", "A"); err == nil {
		t.Errorf("resume of a pool node was accepted")
	}
}

// The stop text names resume only for an operation that stopped inside the lifecycle,
// where a journal exists.
func TestStoppedNamesResumeOnlyInTheLifecycle(t *testing.T) {
	for _, c := range []struct {
		kind, step, want, not string
	}{
		{"add", "lifecycle add: wait-ssh", "POST /v1/nodes/w1/resume)", "/v1/nodes/w1/add"},
		{"resume", "lifecycle resume add: wait-ssh", "POST /v1/nodes/w1/resume)", "/v1/nodes/w1/add"},
		{"add", "chdef -p groups=k8s-worker", "POST /v1/nodes/w1/add)", "/resume"},
		{"provision", "wait booted", "POST /v1/nodes/w1/provision)", "/resume"},
		{"power-off", "rpower softoff", "POST /v1/nodes/w1/power)", "/resume"},
	} {
		msg := stopped(&Operation{Node: "w1", Kind: c.kind, Step: c.step}).Message
		if !strings.Contains(msg, c.want) || strings.Contains(msg, c.not) || !strings.Contains(msg, "the service stopped during step") {
			t.Errorf("%s at %q: %q", c.kind, c.step, msg)
		}
	}
}
