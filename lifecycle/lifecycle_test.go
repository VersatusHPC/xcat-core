package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VersatusHPC/xcat-k8s/xcat"
)

// fakeExec answers commands by substring rules, in order, and records every argv.
// A rule with several answers gives them one per call; the last one repeats.
type rule struct {
	match string
	outs  []string
	errs  []error
	n     int
}

type fakeExec struct {
	calls []string
	rules []*rule
}

func (f *fakeExec) on(match string, out string, err error) *fakeExec {
	f.rules = append(f.rules, &rule{match: match, outs: []string{out}, errs: []error{err}})
	return f
}

func (f *fakeExec) seq(match string, outs ...string) *fakeExec {
	f.rules = append(f.rules, &rule{match: match, outs: outs, errs: make([]error, len(outs))})
	return f
}

func (f *fakeExec) Run(_ context.Context, _ string, name string, args ...string) ([]byte, error) {
	argv := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, argv)
	for _, r := range f.rules {
		if strings.Contains(argv, r.match) {
			i := r.n
			if i >= len(r.outs) {
				i = len(r.outs) - 1
			}
			r.n++
			return []byte(r.outs[i]), r.errs[i]
		}
	}
	return nil, nil
}

// index returns the position of the first call that contains s, or -1.
func (f *fakeExec) index(s string) int {
	for i, c := range f.calls {
		if strings.Contains(c, s) {
			return i
		}
	}
	return -1
}

// inOrder fails unless every fragment was called, each after the one before it.
func (f *fakeExec) inOrder(t *testing.T, frags ...string) {
	t.Helper()
	last := -1
	for _, s := range frags {
		i := -1
		for j := last + 1; j < len(f.calls); j++ {
			if strings.Contains(f.calls[j], s) {
				i = j
				break
			}
		}
		if i < 0 {
			t.Fatalf("no call %q after position %d\ncalls:\n%s", s, last, strings.Join(f.calls, "\n"))
		}
		last = i
	}
}

func (f *fakeExec) never(t *testing.T, frags ...string) {
	t.Helper()
	for _, s := range frags {
		if i := f.index(s); i >= 0 {
			t.Fatalf("unexpected call %q\ncalls:\n%s", f.calls[i], strings.Join(f.calls, "\n"))
		}
	}
}

type fakeXcat struct{ nodes []xcat.Node }

func (c fakeXcat) ListNodes(context.Context, string) ([]xcat.Node, error) { return c.nodes, nil }
func (c fakeXcat) ListNetworks(context.Context) ([]xcat.Network, error)   { return nil, nil }

func mk(name, groups string) xcat.Node {
	return xcat.NodeFromObject(xcat.Object{Name: name, Attrs: map[string]string{
		"groups": groups, "provmethod": "img9", "ip": "192.0.2.10"}})
}

func cluster() fakeXcat {
	return fakeXcat{nodes: []xcat.Node{mk("cp1", "k8s-cp,all"), mk("cp2", "k8s-cp,all"),
		mk("w1", "k8s-worker,all"), mk("w2", "k8s-worker,all"), mk("w3", "k8s-worker,all")}}
}

func nodeJSON(name string, ready bool, boot string) string {
	st := "False"
	if ready {
		st = "True"
	}
	return fmt.Sprintf(`{"metadata":{"name":%q},"status":{"nodeInfo":{"bootID":%q},"conditions":[{"type":"Ready","status":%q}]}}`,
		name, boot, st)
}

func manager(t *testing.T, f *fakeExec) *Manager {
	t.Helper()
	return &Manager{
		Exec: f, Nodes: cluster(), CPGroup: "k8s-cp", WorkerGroup: "k8s-worker",
		StateDir: t.TempDir(), KubesprayDir: "/ks", Ansible: "ansible-playbook", Inventory: "/inv.ini",
		WriteInventory: func(context.Context) error { return nil },
		DrainTimeout:   time.Minute, Tries: 5, Interval: time.Second, Sleep: func(time.Duration) {},
		MaxActive: 1, PID: 4242, Alive: func(pid int) bool { return pid == 4242 },
		Log: os.Stderr,
	}
}

func journalPath(m *Manager, node string) string {
	return filepath.Join(m.StateDir, "ops", node+".json")
}

func writeJournal(t *testing.T, m *Manager, j Journal) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(m.StateDir, "ops"), 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(j)
	if err := os.WriteFile(journalPath(m, j.Node), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readJournal(t *testing.T, m *Manager, node string) (Journal, bool) {
	t.Helper()
	b, err := os.ReadFile(journalPath(m, node))
	if errors.Is(err, os.ErrNotExist) {
		return Journal{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	var j Journal
	if err := json.Unmarshal(b, &j); err != nil {
		t.Fatal(err)
	}
	return j, true
}

func TestReprovisionDrainsBeforeInstallAndRejoinsAfter(t *testing.T) {
	f := (&fakeExec{}).
		seq("kubectl get node w1 -o json", nodeJSON("w1", true, "boot-a"), nodeJSON("w1", false, "boot-a"), nodeJSON("w1", true, "boot-b"))
	m := manager(t, f)
	if err := m.Run(context.Background(), Reprovision, "w1", Options{}); err != nil {
		t.Fatal(err)
	}
	f.inOrder(t,
		"cp1 kubectl get node w1 -o json",
		"kubectl cordon w1",
		"kubectl drain w1 --ignore-daemonsets --delete-emptydir-data --timeout=60s",
		"kubectl delete node w1 --ignore-not-found",
		"nodeset w1 osimage=img9",
		"rpower w1 boot",
		"ssh -o BatchMode=yes -o ConnectTimeout=5 -o StrictHostKeyChecking=no w1 true",
		"-i /inv.ini -b playbooks/facts.yml",
		"-i /inv.ini -b scale.yml --limit w1",
		"kubectl get node w1 -o json",
		"kubectl uncordon w1",
	)
	if _, ok := readJournal(t, m, "w1"); ok {
		t.Fatal("journal left behind after a finished operation")
	}
}

func TestDrainBlockedByPDBStopsBeforeAnyDestructiveStep(t *testing.T) {
	f := (&fakeExec{}).
		on("kubectl get node w1", nodeJSON("w1", true, "a"), nil).
		on("kubectl drain w1", "", errors.New("Cannot evict pod as it would violate the pod's disruption budget"))
	m := manager(t, f)
	err := m.Run(context.Background(), Reprovision, "w1", Options{})
	if !errors.Is(err, ErrUnsafe) || !strings.Contains(err.Error(), "Kubernetes cannot confirm") || !strings.Contains(err.Error(), "disruption budget") {
		t.Fatalf("err = %v", err)
	}
	f.never(t, "kubectl delete node", "nodeset", "rpower")
	f.inOrder(t, "kubectl cordon w1", "kubectl drain w1", "kubectl uncordon w1")
	if _, ok := readJournal(t, m, "w1"); ok {
		t.Fatal("a rolled-back operation left its journal")
	}
}

func TestForceContinuesPastFailedDrain(t *testing.T) {
	f := (&fakeExec{}).
		seq("kubectl get node w1", nodeJSON("w1", true, "a"), nodeJSON("w1", true, "b")).
		on("kubectl drain w1", "", errors.New("timed out waiting for the condition"))
	m := manager(t, f)
	if err := m.Run(context.Background(), Reboot, "w1", Options{Force: true}); err != nil {
		t.Fatal(err)
	}
	f.inOrder(t, "kubectl drain w1", "rpower w1 reset", "kubectl uncordon w1")
}

func TestUnreachableAPIRefusesWithoutOverride(t *testing.T) {
	f := (&fakeExec{}).on("kubectl get node w1", "", errors.New("connection refused"))
	m := manager(t, f)
	err := m.Run(context.Background(), PowerOff, "w1", Options{})
	if !errors.Is(err, ErrUnsafe) || !strings.Contains(err.Error(), "Kubernetes cannot confirm") {
		t.Fatalf("err = %v", err)
	}
	f.never(t, "kubectl cordon", "rpower")
}

func TestKubectlFallsBackToTheNextControlPlane(t *testing.T) {
	f := (&fakeExec{}).
		on("cp1 kubectl", "", errors.New("ssh: connect to host cp1: No route to host")).
		seq("cp2 kubectl get node w1", nodeJSON("w1", true, "a"), nodeJSON("w1", true, "b"))
	m := manager(t, f)
	if err := m.Run(context.Background(), Reboot, "w1", Options{}); err != nil {
		t.Fatal(err)
	}
	f.inOrder(t, "cp2 kubectl cordon w1", "rpower w1 reset", "cp2 kubectl uncordon w1")
}

// LocalExec reports a failed ssh as "ssh: exit status N: <stderr>". When kubectl itself
// answered (exit 1), the next control plane would only repeat the same drain.
func TestKubectlErrorIsNotRetriedOnTheNextControlPlane(t *testing.T) {
	f := (&fakeExec{}).
		on("kubectl get node w1", nodeJSON("w1", true, "a"), nil).
		on("kubectl drain w1", "", errors.New("ssh: exit status 1: error: unable to drain node \"w1\": global timeout reached: 1m0s"))
	m := manager(t, f)
	err := m.Run(context.Background(), Reboot, "w1", Options{})
	if !errors.Is(err, ErrUnsafe) {
		t.Fatalf("err = %v", err)
	}
	n := 0
	for _, c := range f.calls {
		if strings.Contains(c, "kubectl drain w1") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("drain ran %d times, want 1\ncalls:\n%s", n, strings.Join(f.calls, "\n"))
	}
}

// ssh exits 255 when it cannot reach the host; that case moves to the next control plane.
func TestSSHExit255FallsBackToTheNextControlPlane(t *testing.T) {
	f := (&fakeExec{}).
		on("cp1 kubectl", "", errors.New("ssh: exit status 255: ssh: connect to host cp1 port 22: Connection timed out")).
		seq("cp2 kubectl get node w1", nodeJSON("w1", true, "a"), nodeJSON("w1", true, "b"))
	m := manager(t, f)
	if err := m.Run(context.Background(), Reboot, "w1", Options{}); err != nil {
		t.Fatal(err)
	}
	f.inOrder(t, "cp2 kubectl cordon w1", "rpower w1 reset", "cp2 kubectl uncordon w1")
}

// The guard denies nodeset and rpower on Kubernetes nodes to every identity but xcat-k8s.
func TestXcatCommandsRunAsTheToolIdentity(t *testing.T) {
	f := (&fakeExec{}).
		seq("kubectl get node w1 -o json", nodeJSON("w1", true, "a"), nodeJSON("w1", false, "a"), nodeJSON("w1", true, "b"))
	x := &fakeExec{}
	m := manager(t, f)
	m.XcatExec = x
	if err := m.Run(context.Background(), Reprovision, "w1", Options{}); err != nil {
		t.Fatal(err)
	}
	f.never(t, "nodeset", "rpower")
	x.inOrder(t, "nodeset w1 osimage=img9", "rpower w1 boot")
}

func TestRebootWaitsForANewBootID(t *testing.T) {
	// The node still reports Ready on the old boot right after the reset.
	f := (&fakeExec{}).seq("kubectl get node w1",
		nodeJSON("w1", true, "old"), nodeJSON("w1", true, "old"), nodeJSON("w1", false, "new"), nodeJSON("w1", true, "new"))
	m := manager(t, f)
	if err := m.Run(context.Background(), Reboot, "w1", Options{}); err != nil {
		t.Fatal(err)
	}
	got := 0
	for _, c := range f.calls {
		if strings.Contains(c, "kubectl get node w1") {
			got++
		}
	}
	if got != 4 {
		t.Fatalf("kubectl get node called %d times, want 4 (precheck + 3 polls)", got)
	}
	f.inOrder(t, "rpower w1 reset", "kubectl uncordon w1")
}

func TestWaitReadyGivesUpAfterTriesAndKeepsNodeCordoned(t *testing.T) {
	f := (&fakeExec{}).seq("kubectl get node w1", nodeJSON("w1", true, "a"), nodeJSON("w1", false, "a"))
	m := manager(t, f)
	err := m.Run(context.Background(), Reboot, "w1", Options{})
	if err == nil || !strings.Contains(err.Error(), "not Ready") {
		t.Fatalf("err = %v", err)
	}
	f.never(t, "kubectl uncordon")
	j, ok := readJournal(t, m, "w1")
	if !ok || j.Steps[j.Next] != "wait-ready" {
		t.Fatalf("journal = %+v, %v", j, ok)
	}
}

func TestSecondOperationOnABusyNodeIsRefused(t *testing.T) {
	f := &fakeExec{}
	m := manager(t, f)
	writeJournal(t, m, Journal{Kind: Reboot, Node: "w1", Steps: []string{"check", "cordon"}, Next: 1, PID: 4242})
	m.PID = 5000
	m.Alive = func(pid int) bool { return pid == 4242 || pid == 5000 }
	err := m.Run(context.Background(), Reprovision, "w1", Options{})
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("commands ran: %v", f.calls)
	}
}

func TestOperationOnAnotherNodeConflicts(t *testing.T) {
	f := &fakeExec{}
	m := manager(t, f)
	writeJournal(t, m, Journal{Kind: Reprovision, Node: "w2", Steps: []string{"check", "nodeset"}, Next: 1, PID: 4242})
	m.PID = 5000
	m.Alive = func(pid int) bool { return pid == 4242 || pid == 5000 }
	err := m.Run(context.Background(), Reboot, "w1", Options{})
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "w2") {
		t.Fatalf("err = %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("commands ran: %v", f.calls)
	}
	m.MaxActive = 2
	f2 := (&fakeExec{}).seq("kubectl get node w1", nodeJSON("w1", true, "a"), nodeJSON("w1", true, "b"))
	m.Exec = f2
	if err := m.Run(context.Background(), Reboot, "w1", Options{}); err != nil {
		t.Fatalf("MaxActive 2: %v", err)
	}
}

func TestInterruptedOperationIsRefusedAndResumes(t *testing.T) {
	steps := []string{"check", "cordon", "drain", "delete", "nodeset", "boot", "wait-ssh", "join", "wait-ready", "uncordon"}
	f := (&fakeExec{}).seq("kubectl get node w1", nodeJSON("w1", true, "new"))
	m := manager(t, f)
	writeJournal(t, m, Journal{Kind: Reprovision, Node: "w1", Steps: steps, Next: 6, PID: 999, BootID: "old"})
	err := m.Run(context.Background(), Reprovision, "w1", Options{})
	if !errors.Is(err, ErrInterrupted) || !strings.Contains(err.Error(), "resume") {
		t.Fatalf("err = %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("commands ran: %v", f.calls)
	}
	if err := m.Resume(context.Background(), "w1"); err != nil {
		t.Fatal(err)
	}
	f.never(t, "kubectl cordon", "kubectl drain", "nodeset", "rpower")
	f.inOrder(t, "w1 true", "scale.yml --limit w1", "kubectl get node w1", "kubectl uncordon w1")
	if _, ok := readJournal(t, m, "w1"); ok {
		t.Fatal("journal left after resume finished")
	}
}

func TestCancelKeepsTheJournalForResume(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := (&fakeExec{}).on("kubectl get node w1", nodeJSON("w1", true, "a"), nil)
	m := manager(t, f)
	m.Exec = cancelOn{f, "rpower w1 boot", cancel}
	err := m.Run(ctx, Reprovision, "w1", Options{})
	if err == nil {
		t.Fatal("cancelled run returned nil")
	}
	j, ok := readJournal(t, m, "w1")
	if !ok || j.Steps[j.Next] != "wait-ssh" {
		t.Fatalf("journal = %+v, %v", j, ok)
	}
	f.never(t, "kubectl uncordon")
}

// cancelOn cancels the context once a matching command has run.
type cancelOn struct {
	f      *fakeExec
	match  string
	cancel func()
}

func (c cancelOn) Run(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	out, err := c.f.Run(ctx, dir, name, args...)
	if strings.Contains(strings.Join(append([]string{name}, args...), " "), c.match) {
		c.cancel()
		return out, err
	}
	if err == nil {
		err = ctx.Err()
	}
	return out, err
}

func TestAbortBeforeDestructiveStepUncordons(t *testing.T) {
	f := &fakeExec{}
	m := manager(t, f)
	writeJournal(t, m, Journal{Kind: Reboot, Node: "w1", Steps: []string{"check", "cordon", "drain", "reset", "wait-ready", "uncordon"}, Next: 2, PID: 999})
	if err := m.Abort(context.Background(), "w1"); err != nil {
		t.Fatal(err)
	}
	f.inOrder(t, "kubectl uncordon w1")
	if _, ok := readJournal(t, m, "w1"); ok {
		t.Fatal("journal left after abort")
	}
	writeJournal(t, m, Journal{Kind: Reboot, Node: "w1", Steps: []string{"check", "cordon", "drain", "reset", "wait-ready", "uncordon"}, Next: 4, PID: 999})
	if err := m.Abort(context.Background(), "w1"); err == nil || !strings.Contains(err.Error(), "resume") {
		t.Fatalf("abort after the reset: err = %v", err)
	}
}

func TestControlPlaneTargetIsRefusedExceptForReboot(t *testing.T) {
	f := &fakeExec{}
	m := manager(t, f)
	for _, k := range []Kind{Reprovision, PowerOff, Remove, Add} {
		if err := m.Run(context.Background(), k, "cp1", Options{Force: true}); err == nil || !strings.Contains(err.Error(), "control-plane") {
			t.Fatalf("%s cp1: err = %v", k, err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("commands ran: %v", f.calls)
	}
}

func TestPowerOffParksAndPowerOnUncordons(t *testing.T) {
	f := (&fakeExec{}).seq("kubectl get node w1", nodeJSON("w1", true, "a"), nodeJSON("w1", false, "a"), nodeJSON("w1", true, "b"))
	m := manager(t, f)
	if err := m.Run(context.Background(), PowerOff, "w1", Options{}); err != nil {
		t.Fatal(err)
	}
	f.inOrder(t, "kubectl cordon w1", "kubectl drain w1", "rpower w1 off")
	f.never(t, "kubectl uncordon")
	j, ok := readJournal(t, m, "w1")
	if !ok || !j.Parked || j.BootID != "a" {
		t.Fatalf("journal = %+v, %v", j, ok)
	}
	// A parked node does not hold the maintenance slot for other nodes.
	f2 := (&fakeExec{}).seq("kubectl get node w2", nodeJSON("w2", true, "x"), nodeJSON("w2", true, "y"))
	m.Exec = f2
	if err := m.Run(context.Background(), Reboot, "w2", Options{}); err != nil {
		t.Fatalf("reboot w2 while w1 is parked: %v", err)
	}
	m.Exec = f
	if err := m.Run(context.Background(), PowerOn, "w1", Options{}); err != nil {
		t.Fatal(err)
	}
	f.inOrder(t, "rpower w1 off", "rpower w1 on", "kubectl uncordon w1")
	if _, ok := readJournal(t, m, "w1"); ok {
		t.Fatal("journal left after poweron")
	}
}

func TestAddJoinsAWorkerThroughKubesprayScale(t *testing.T) {
	f := &fakeExec{rules: []*rule{{match: "kubectl get node w3",
		outs: []string{"", nodeJSON("w3", true, "n")},
		errs: []error{errors.New(`Error from server (NotFound): nodes "w3" not found`), nil}}}}
	m := manager(t, f)
	wrote := false
	m.WriteInventory = func(context.Context) error { wrote = true; return nil }
	if err := m.Run(context.Background(), Add, "w3", Options{}); err != nil {
		t.Fatal(err)
	}
	if !wrote {
		t.Fatal("add did not regenerate the inventory")
	}
	f.inOrder(t, "nodeset w3 osimage=img9", "rpower w3 boot", "w3 true", "playbooks/facts.yml", "scale.yml --limit w3", "kubectl uncordon w3")
	f.never(t, "kubectl drain")
}

func TestAddRefusesANodeOutsideTheWorkerGroup(t *testing.T) {
	f := &fakeExec{}
	m := manager(t, f)
	m.Nodes = fakeXcat{nodes: append(cluster().nodes, mk("w9", "all"))}
	err := m.Run(context.Background(), Add, "w9", Options{})
	if err == nil || !strings.Contains(err.Error(), "k8s-worker") {
		t.Fatalf("err = %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("commands ran: %v", f.calls)
	}
}

func TestRemoveDrainsDeletesAndPowersOff(t *testing.T) {
	f := (&fakeExec{}).on("kubectl get node w2", nodeJSON("w2", true, "a"), nil)
	m := manager(t, f)
	if err := m.Run(context.Background(), Remove, "w2", Options{}); err != nil {
		t.Fatal(err)
	}
	f.inOrder(t, "kubectl cordon w2", "kubectl drain w2", "kubectl delete node w2", "w2 kubeadm reset -f", "rpower w2 off")
	if _, ok := readJournal(t, m, "w2"); ok {
		t.Fatal("journal left after remove")
	}
}

func TestFenceMarksOutOfServiceAfterPowerOff(t *testing.T) {
	// A failed node cannot answer: fence needs no Kubernetes confirmation.
	f := (&fakeExec{}).on("kubectl get node w1", nodeJSON("w1", false, "a"), nil)
	m := manager(t, f)
	if err := m.Run(context.Background(), Fence, "w1", Options{}); err != nil {
		t.Fatal(err)
	}
	f.inOrder(t, "kubectl cordon w1", "rpower w1 off",
		"kubectl taint nodes w1 node.kubernetes.io/out-of-service=nodeshutdown:NoExecute --overwrite")
	f.never(t, "kubectl drain")
	j, ok := readJournal(t, m, "w1")
	if !ok || !j.Parked || j.Kind != Fence {
		t.Fatalf("journal = %+v, %v", j, ok)
	}
	// Reprovision of a fenced node skips the drain and starts from a clean node object.
	f2 := (&fakeExec{}).seq("kubectl get node w1", nodeJSON("w1", true, "z"))
	m.Exec = f2
	if err := m.Run(context.Background(), Reprovision, "w1", Options{}); err != nil {
		t.Fatal(err)
	}
	f2.never(t, "kubectl drain")
	f2.inOrder(t, "kubectl delete node w1", "nodeset w1", "rpower w1 boot", "scale.yml --limit w1", "kubectl uncordon w1")
}

func TestListShowsJournals(t *testing.T) {
	m := manager(t, &fakeExec{})
	writeJournal(t, m, Journal{Kind: PowerOff, Node: "w1", Parked: true})
	writeJournal(t, m, Journal{Kind: Reboot, Node: "w2", PID: 1})
	js, err := m.List()
	if err != nil || len(js) != 2 || js[0].Node != "w1" || js[1].Node != "w2" {
		t.Fatalf("List = %+v, %v", js, err)
	}
}

func TestFailedPowerCommandKeepsNodeCordoned(t *testing.T) {
	// rpower may have reached the node before it failed, so the node is not safe to uncordon.
	f := (&fakeExec{}).
		on("kubectl get node w1", nodeJSON("w1", true, "a"), nil).
		on("rpower w1 reset", "", errors.New("rpower: Error: timeout"))
	m := manager(t, f)
	err := m.Run(context.Background(), Reboot, "w1", Options{})
	if err == nil || !strings.Contains(err.Error(), "resume") {
		t.Fatalf("err = %v", err)
	}
	f.never(t, "kubectl uncordon")
	j, ok := readJournal(t, m, "w1")
	if !ok || j.Steps[j.Next] != "reset" {
		t.Fatalf("journal = %+v, %v", j, ok)
	}
}

func TestRejoinedNodeRegistersTaintedUntilValidated(t *testing.T) {
	// The re-registered node object is new, so the cordon from before the reinstall is gone.
	// The kubelet registers it with a maintenance taint, and only the last step removes it.
	f := (&fakeExec{}).
		seq("kubectl get node w1 -o json", nodeJSON("w1", true, "a"), nodeJSON("w1", true, "b"))
	m := manager(t, f)
	if err := m.Run(context.Background(), Reprovision, "w1", Options{}); err != nil {
		t.Fatal(err)
	}
	f.inOrder(t,
		`scale.yml --limit w1 -e {"kubelet_custom_flags":["--register-with-taints=xcat-k8s/maintenance=true:NoSchedule"]}`,
		"kubectl get node w1 -o json",
		"kubectl uncordon w1",
		"kubectl taint nodes w1 xcat-k8s/maintenance:NoSchedule-",
	)
}

func TestUntaintToleratesAMissingMaintenanceTaint(t *testing.T) {
	f := (&fakeExec{}).
		seq("kubectl get node w1", nodeJSON("w1", true, "a"), nodeJSON("w1", true, "b")).
		on("xcat-k8s/maintenance:NoSchedule-", "", errors.New(`error: taint "xcat-k8s/maintenance:NoSchedule" not found`))
	m := manager(t, f)
	if err := m.Run(context.Background(), Reboot, "w1", Options{}); err != nil {
		t.Fatal(err)
	}
	if _, ok := readJournal(t, m, "w1"); ok {
		t.Fatal("journal left after reboot")
	}
}

func TestCancelStopsTheWaitAtOnce(t *testing.T) {
	// SIGTERM must stop the operation during a poll interval, not after it.
	ctx, cancel := context.WithCancel(context.Background())
	f := (&fakeExec{}).
		on("kubectl get node w1", nodeJSON("w1", true, "a"), nil).
		on("w1 true", "", errors.New("ssh: connect to host w1: No route to host"))
	m := manager(t, f)
	m.Sleep, m.Interval = nil, time.Hour
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	start := time.Now()
	err := m.Run(ctx, Reprovision, "w1", Options{})
	if err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	f2 := (&fakeExec{}).seq("kubectl get node w2", nodeJSON("w2", true, "a"))
	m2 := manager(t, f2)
	m2.Sleep, m2.Interval = nil, time.Hour
	go func() { time.Sleep(200 * time.Millisecond); cancel2() }()
	start = time.Now()
	err = m2.Run(ctx2, Reboot, "w2", Options{})
	if j, ok := readJournal(t, m2, "w2"); !ok || j.Steps[j.Next] != "wait-ready" {
		t.Fatalf("wait-ready: journal = %+v, %v; err = %v", j, ok, err)
	}
	if err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("wait-ready: err = %v after %v", err, time.Since(start))
	}
}

// memCoord is a Coordinator shared by several Managers, as the Kubernetes API is shared by
// several management nodes.
type memCoord struct {
	locks   int
	records map[string]Record
	puts    []Record
}

func newCoord() *memCoord { return &memCoord{records: map[string]Record{}} }

func (c *memCoord) Lock(context.Context) (func(), error) { c.locks++; return func() {}, nil }
func (c *memCoord) List(context.Context) ([]Record, error) {
	var rs []Record
	for _, r := range c.records {
		rs = append(rs, r)
	}
	return rs, nil
}
func (c *memCoord) Put(_ context.Context, r Record) error {
	c.records[r.Node] = r
	c.puts = append(c.puts, r)
	return nil
}
func (c *memCoord) Drop(_ context.Context, node string) error { delete(c.records, node); return nil }

// Two management nodes keep their journals in different state directories; only the
// coordinator is shared.
func TestOperationOnAnotherManagementNodeConflicts(t *testing.T) {
	c := newCoord()
	f1 := (&fakeExec{}).on("kubectl get node", nodeJSON("w1", true, "a"), nil)
	m1 := manager(t, f1)
	m1.Coord, m1.Host = c, "mn1"
	if _, err := m1.admit(Reboot, "w1", false); err != nil {
		t.Fatal(err)
	}
	f2 := (&fakeExec{}).on("kubectl get node", nodeJSON("w2", true, "a"), nil)
	m2 := manager(t, f2)
	m2.Coord, m2.Host, m2.PID = c, "mn2", 9999
	err := m2.Run(context.Background(), Reboot, "w2", Options{})
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "w1") {
		t.Fatalf("other node: err = %v, want ErrConflict naming w1", err)
	}
	err = m2.Run(context.Background(), Reboot, "w1", Options{})
	if !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "mn1") {
		t.Fatalf("same node: err = %v, want ErrBusy naming mn1", err)
	}
	f2.never(t, "kubectl cordon", "rpower")
}

func TestOperationRecordsMaintenanceAndDropsItWhenDone(t *testing.T) {
	c := newCoord()
	f := (&fakeExec{}).seq("kubectl get node w1", nodeJSON("w1", true, "a"), nodeJSON("w1", true, "b"))
	m := manager(t, f)
	m.Coord, m.Host = c, "mn1"
	if err := m.Run(context.Background(), Reboot, "w1", Options{}); err != nil {
		t.Fatal(err)
	}
	if len(c.puts) == 0 || c.puts[0] != (Record{Node: "w1", Kind: Reboot, Host: "mn1"}) {
		t.Fatalf("puts = %+v", c.puts)
	}
	if len(c.records) != 0 {
		t.Fatalf("records left after the operation: %+v", c.records)
	}
	if c.locks == 0 {
		t.Fatal("admission did not take the coordinator's lock")
	}
	if _, err := os.Stat(filepath.Join(m.StateDir, "admit.lock.d")); err == nil {
		t.Fatal("the local lock directory is still used")
	}
}

func TestRolledBackOperationDropsItsRecord(t *testing.T) {
	c := newCoord()
	f := (&fakeExec{}).
		on("kubectl get node w1", nodeJSON("w1", true, "a"), nil).
		on("kubectl drain w1", "", errors.New("Cannot evict pod"))
	m := manager(t, f)
	m.Coord, m.Host = c, "mn1"
	if err := m.Run(context.Background(), Reboot, "w1", Options{}); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("err = %v", err)
	}
	if len(c.records) != 0 {
		t.Fatalf("records left after rollback: %+v", c.records)
	}
}

func TestParkedRecordIsVisibleAndDoesNotCountAsActive(t *testing.T) {
	c := newCoord()
	f1 := (&fakeExec{}).on("kubectl get node w1", nodeJSON("w1", true, "a"), nil)
	m1 := manager(t, f1)
	m1.Coord, m1.Host = c, "mn1"
	if err := m1.Run(context.Background(), PowerOff, "w1", Options{}); err != nil {
		t.Fatal(err)
	}
	if r := c.records["w1"]; !r.Parked || r.Kind != PowerOff {
		t.Fatalf("record = %+v, want parked poweroff", r)
	}
	f2 := (&fakeExec{}).seq("kubectl get node w2", nodeJSON("w2", true, "a"), nodeJSON("w2", true, "b"))
	m2 := manager(t, f2)
	m2.Coord, m2.Host, m2.PID = c, "mn2", 9999
	if err := m2.Run(context.Background(), Reboot, "w2", Options{}); err != nil {
		t.Fatalf("a parked node on another MN blocked a reboot: %v", err)
	}
	if err := m2.Run(context.Background(), PowerOn, "w1", Options{}); !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "mn1") {
		t.Fatalf("poweron of a node parked by mn1 from mn2: err = %v", err)
	}
}

func TestReprovisionUsesTheRequestedImage(t *testing.T) {
	f := (&fakeExec{}).
		seq("kubectl get node w1 -o json", nodeJSON("w1", true, "a"), nodeJSON("w1", false, "a"), nodeJSON("w1", true, "b"))
	m := manager(t, f)
	if err := m.Run(context.Background(), Reprovision, "w1", Options{Image: "img7"}); err != nil {
		t.Fatal(err)
	}
	f.inOrder(t, "nodeset w1 osimage=img7")
	f.never(t, "osimage=img9")
}

func TestImageIsKeptForResume(t *testing.T) {
	f := (&fakeExec{}).on("kubectl get node w1", nodeJSON("w1", true, "a"), nil)
	m := manager(t, f)
	m.PID = 7 // a dead process
	j, err := m.admit(Reprovision, "w1", false)
	if err != nil {
		t.Fatal(err)
	}
	j.Image = "img7"
	j.Next = 4 // nodeset
	if err := m.save(j); err != nil {
		t.Fatal(err)
	}
	m.PID = 4242
	f2 := (&fakeExec{}).seq("kubectl get node w1", nodeJSON("w1", false, "a"), nodeJSON("w1", true, "b"))
	m.Exec = f2
	if err := m.Resume(context.Background(), "w1"); err != nil {
		t.Fatal(err)
	}
	f2.inOrder(t, "nodeset w1 osimage=img7")
}

func TestReservedNodeRefusesAnotherOwner(t *testing.T) {
	f := (&fakeExec{}).seq("kubectl get node w1", nodeJSON("w1", true, "a"), nodeJSON("w1", true, "b"))
	m := manager(t, f)
	m.ReservedBy = func(node string) (string, error) { return "clusterA", nil }
	err := m.Run(context.Background(), Reboot, "w1", Options{})
	if !errors.Is(err, ErrReserved) || !strings.Contains(err.Error(), "clusterA") {
		t.Fatalf("err = %v", err)
	}
	f.never(t, "kubectl cordon", "rpower")
	if err := m.Run(context.Background(), Reboot, "w1", Options{Owner: "clusterA"}); err != nil {
		t.Fatalf("owner: %v", err)
	}
}

func TestOnStepReportsEachStep(t *testing.T) {
	f := (&fakeExec{}).seq("kubectl get node w1", nodeJSON("w1", true, "a"), nodeJSON("w1", true, "b"))
	m := manager(t, f)
	var got []string
	m.OnStep = func(node, step string) { got = append(got, node+":"+step) }
	if err := m.Run(context.Background(), Reboot, "w1", Options{}); err != nil {
		t.Fatal(err)
	}
	want := "w1:check w1:cordon w1:drain w1:reset w1:wait-ready w1:uncordon"
	if strings.Join(got, " ") != want {
		t.Fatalf("steps = %q, want %q", got, want)
	}
}

// hybrid makes w1 a hybrid node: kubelet and a native slurmd (xcat-internal #462 Phase 5).
func hybrid(m *Manager) {
	m.HybridGroup = "slurm-hybrid"
	c := cluster()
	c.nodes[2] = mk("w1", "k8s-worker,slurm-hybrid,all")
	m.Nodes = c
}

// Slurm and Kubernetes both allocate a hybrid node. Slurm drains it first and xCAT waits
// until no Slurm job is left, then Kubernetes drains it; after the rejoin both resume.
func TestReprovisionOfAHybridNodeDrainsSlurmFirst(t *testing.T) {
	f := (&fakeExec{}).
		seq("kubectl get node w1 -o json", nodeJSON("w1", true, "a"), nodeJSON("w1", false, "a"), nodeJSON("w1", true, "b")).
		seq("scontrol show node w1", "NodeName=w1 State=MIXED+DRAIN", "NodeName=w1 State=IDLE+DRAIN",
			"NodeName=w1 State=IDLE+DRAIN")
	m := manager(t, f)
	hybrid(m)
	if err := m.Run(context.Background(), Reprovision, "w1", Options{}); err != nil {
		t.Fatal(err)
	}
	f.inOrder(t,
		"scontrol update nodename=w1 state=drain",
		"scontrol show node w1",
		"scontrol show node w1",
		"kubectl cordon w1",
		"kubectl drain w1",
		"nodeset w1",
		"kubectl uncordon w1",
		"scontrol update nodename=w1 state=resume",
	)
}

func TestReprovisionOfANodeOutsideTheHybridGroupDoesNotUseSlurm(t *testing.T) {
	f := (&fakeExec{}).
		seq("kubectl get node w2 -o json", nodeJSON("w2", true, "a"), nodeJSON("w2", false, "a"), nodeJSON("w2", true, "b"))
	m := manager(t, f)
	hybrid(m)
	if err := m.Run(context.Background(), Reprovision, "w2", Options{}); err != nil {
		t.Fatal(err)
	}
	f.never(t, "scontrol")
}

// A Slurm job that does not end refuses the operation before anything else: Kubernetes
// keeps the node, and Slurm gets it back.
func TestSlurmJobThatDoesNotEndRefusesTheOperation(t *testing.T) {
	f := (&fakeExec{}).
		on("kubectl get node w1", nodeJSON("w1", true, "a"), nil).
		on("scontrol show node w1", "NodeName=w1 State=ALLOCATED+DRAIN", nil)
	m := manager(t, f)
	hybrid(m)
	err := m.Run(context.Background(), Reprovision, "w1", Options{})
	if !errors.Is(err, ErrUnsafe) || !strings.Contains(err.Error(), "Slurm") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "Kubernetes") {
		t.Fatalf("a refusal caused by Slurm names Kubernetes: %v", err)
	}
	f.never(t, "kubectl cordon", "kubectl drain", "nodeset", "rpower")
	f.inOrder(t, "scontrol update nodename=w1 state=drain", "scontrol update nodename=w1 state=resume")
	if _, ok := readJournal(t, m, "w1"); ok {
		t.Fatal("a rolled-back operation left its journal")
	}
}

// A reinstalled hybrid node is a new dynamic Slurm node: it is unknown until its slurmd
// registers. xCAT waits for the registration before it resumes the node.
func TestHybridNodeIsResumedAfterSlurmdRegisters(t *testing.T) {
	f := (&fakeExec{}).
		seq("kubectl get node w1 -o json", nodeJSON("w1", true, "a"), nodeJSON("w1", false, "a"), nodeJSON("w1", true, "b"))
	f.rules = append(f.rules, &rule{match: "scontrol show node w1",
		outs: []string{"NodeName=w1 State=IDLE+DRAIN", "", "", "NodeName=w1 State=IDLE"},
		errs: []error{nil, errors.New("Node w1 not found"), errors.New("Node w1 not found"), nil}})
	m := manager(t, f)
	hybrid(m)
	if err := m.Run(context.Background(), Reprovision, "w1", Options{}); err != nil {
		t.Fatal(err)
	}
	f.inOrder(t, "kubectl uncordon w1", "scontrol show node w1", "scontrol show node w1", "scontrol show node w1",
		"scontrol update nodename=w1 state=resume")
}
