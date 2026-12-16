package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/VersatusHPC/xcat-k8s/xcat"
)

func mkIP(name, groups, ip string) xcat.Node {
	return xcat.NodeFromObject(xcat.Object{Name: name, Attrs: map[string]string{
		"groups": groups, "provmethod": "img9", "ip": ip}})
}

// threeCPs is a management cluster with three stacked etcd members.
func threeCPs() fakeXcat {
	return fakeXcat{nodes: []xcat.Node{
		mkIP("cp1", "k8s-cp,all", "192.0.2.11"), mkIP("cp2", "k8s-cp,all", "192.0.2.12"),
		mkIP("cp3", "k8s-cp,all", "192.0.2.13"), mkIP("w1", "k8s-worker,all", "192.0.2.21")}}
}

// etcdHealth is the output of etcdctl endpoint health --cluster -w json.
func etcdHealth(up map[string]bool) string {
	var parts []string
	for _, ip := range []string{"192.0.2.11", "192.0.2.12", "192.0.2.13"} {
		h, ok := up[ip]
		if !ok {
			h = true
		}
		parts = append(parts, fmt.Sprintf(`{"endpoint":"https://%s:2379","health":%v,"took":"1ms"}`, ip, h))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// cpManager adds a last rule: cp3 leads etcd unless the test's own rule says otherwise.
func cpManager(t *testing.T, f *fakeExec) *Manager {
	f.on("endpoint status --cluster -w json", etcdStatus("192.0.2.13"), nil)
	m := manager(t, f)
	m.Nodes = threeCPs()
	return m
}

const healthCmd = "endpoint health --cluster -w json"

func TestControlPlaneRebootChecksEtcdQuorumBeforeTheCordon(t *testing.T) {
	f := (&fakeExec{}).
		seq("kubectl get node cp2", nodeJSON("cp2", true, "old"), nodeJSON("cp2", true, "new")).
		on(healthCmd, etcdHealth(nil), nil)
	m := cpManager(t, f)
	if err := m.Run(context.Background(), Reboot, "cp2", Options{}); err != nil {
		t.Fatal(err)
	}
	f.inOrder(t, healthCmd, "kubectl cordon cp2", "kubectl drain cp2", "cp2 "+softReboot,
		"kubectl get node cp2", healthCmd, "kubectl uncordon cp2")
	if _, ok := readJournal(t, m, "cp2"); ok {
		t.Fatal("journal left after a finished reboot")
	}
}

func TestControlPlaneRebootNeverAsksTheTargetForTheAPIOrEtcd(t *testing.T) {
	f := (&fakeExec{}).
		seq("kubectl get node cp1", nodeJSON("cp1", true, "old"), nodeJSON("cp1", true, "new")).
		on(healthCmd, etcdHealth(nil), nil)
	m := cpManager(t, f)
	if err := m.Run(context.Background(), Reboot, "cp1", Options{}); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls {
		f := strings.Fields(c)
		if f[0] == "ssh" && len(f) > 5 && f[5] == "cp1" && !strings.HasSuffix(c, softReboot) {
			t.Fatalf("ran on the target control plane: %q", c)
		}
	}
}

func TestControlPlaneRebootIsRefusedWhenItWouldBreakQuorum(t *testing.T) {
	for _, force := range []bool{false, true} {
		f := (&fakeExec{}).
			on("kubectl get node cp2", nodeJSON("cp2", true, "old"), nil).
			on(healthCmd, etcdHealth(map[string]bool{"192.0.2.13": false}), errors.New("ssh: exit status 1"))
		m := cpManager(t, f)
		err := m.Run(context.Background(), Reboot, "cp2", Options{Force: force})
		if !errors.Is(err, ErrUnsafe) || !strings.Contains(err.Error(), "etcd") {
			t.Fatalf("force=%v: err = %v", force, err)
		}
		f.never(t, "kubectl cordon", "kubectl drain", "rpower", "reboot")
		if _, ok := readJournal(t, m, "cp2"); ok {
			t.Fatalf("force=%v: journal left after a refusal", force)
		}
	}
}

func TestControlPlaneRebootOfAnUnhealthyMemberKeepsQuorum(t *testing.T) {
	// cp2's own member is down; the other two still make a quorum without it.
	f := (&fakeExec{}).
		seq("kubectl get node cp2", nodeJSON("cp2", true, "old"), nodeJSON("cp2", true, "new")).
		seq(healthCmd, etcdHealth(map[string]bool{"192.0.2.12": false}), etcdHealth(nil))
	m := cpManager(t, f)
	if err := m.Run(context.Background(), Reboot, "cp2", Options{}); err != nil {
		t.Fatal(err)
	}
	f.inOrder(t, "cp2 "+softReboot, "kubectl uncordon cp2")
}

func TestControlPlaneRebootRefusesWhenEtcdCannotBeRead(t *testing.T) {
	f := (&fakeExec{}).
		on("kubectl get node cp2", nodeJSON("cp2", true, "old"), nil).
		on(healthCmd, "", errors.New("ssh: exit status 1: context deadline exceeded"))
	m := cpManager(t, f)
	err := m.Run(context.Background(), Reboot, "cp2", Options{})
	if !errors.Is(err, ErrUnsafe) || !strings.Contains(err.Error(), "etcd") {
		t.Fatalf("err = %v", err)
	}
	f.never(t, "kubectl cordon", "rpower")
}

func TestControlPlaneRebootWaitsForItsEtcdMemberBeforeTheUncordon(t *testing.T) {
	down := etcdHealth(map[string]bool{"192.0.2.12": false})
	f := (&fakeExec{}).
		seq("kubectl get node cp2", nodeJSON("cp2", true, "old"), nodeJSON("cp2", true, "new")).
		seq(healthCmd, etcdHealth(nil), down, down, etcdHealth(nil))
	m := cpManager(t, f)
	if err := m.Run(context.Background(), Reboot, "cp2", Options{}); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range f.calls {
		if strings.Contains(c, healthCmd) {
			n++
		}
	}
	if n != 4 {
		t.Fatalf("etcd health read %d times, want 4 (check + 3 polls)", n)
	}
	f.inOrder(t, "cp2 "+softReboot, healthCmd, "kubectl uncordon cp2")
}

func TestControlPlaneEtcdThatDoesNotRecoverKeepsTheNodeCordoned(t *testing.T) {
	down := etcdHealth(map[string]bool{"192.0.2.12": false})
	f := (&fakeExec{}).
		seq("kubectl get node cp2", nodeJSON("cp2", true, "old"), nodeJSON("cp2", true, "new")).
		seq(healthCmd, etcdHealth(nil), down)
	m := cpManager(t, f)
	err := m.Run(context.Background(), Reboot, "cp2", Options{})
	if err == nil || !strings.Contains(err.Error(), "etcd") {
		t.Fatalf("err = %v", err)
	}
	f.never(t, "kubectl uncordon")
	j, ok := readJournal(t, m, "cp2")
	if !ok || j.Steps[j.Next] != "wait-etcd" {
		t.Fatalf("journal = %+v, %v", j, ok)
	}
}

func TestControlPlaneOperationsOtherThanRebootAreRefused(t *testing.T) {
	f := &fakeExec{}
	m := cpManager(t, f)
	for _, k := range []Kind{Reprovision, PowerOff, PowerOn, Remove, Add, Fence} {
		if err := m.Run(context.Background(), k, "cp1", Options{Force: true}); err == nil || !strings.Contains(err.Error(), "control-plane") {
			t.Fatalf("%s cp1: err = %v", k, err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("commands ran: %v", f.calls)
	}
}

func TestEtcdQuorum(t *testing.T) {
	cases := []struct {
		name   string
		up     map[string]bool
		target string
		ok     bool
	}{
		{"all healthy", nil, "192.0.2.12", true},
		{"other member down", map[string]bool{"192.0.2.11": false}, "192.0.2.12", false},
		{"target down", map[string]bool{"192.0.2.12": false}, "192.0.2.12", true},
		{"two down", map[string]bool{"192.0.2.11": false, "192.0.2.12": false}, "192.0.2.12", false},
		{"target not a member", nil, "192.0.2.99", false},
	}
	for _, c := range cases {
		err := etcdQuorum([]byte(etcdHealth(c.up)), c.target)
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want ok=%v", c.name, err, c.ok)
		}
	}
	if err := etcdQuorum([]byte("not json"), "192.0.2.12"); err == nil {
		t.Error("garbage accepted")
	}
	if err := etcdQuorum([]byte("[]"), "192.0.2.12"); err == nil {
		t.Error("no members accepted")
	}
}

const statusCmd = "endpoint status --cluster -w json"

// Member IDs from xcat141; the one of .11 is above the int64 range.
var memberID = map[string]uint64{"192.0.2.11": 17634423183429405990, "192.0.2.12": 13669764160170479184, "192.0.2.13": 3376878673635343379}

// etcdStatus is the output of etcdctl endpoint status --cluster -w json.
func etcdStatus(leaderIP string) string {
	var parts []string
	for _, ip := range []string{"192.0.2.13", "192.0.2.12", "192.0.2.11"} {
		parts = append(parts, fmt.Sprintf(`{"Endpoint":"https://%s:2379","Status":{"header":{"cluster_id":14423885033121906083,"member_id":%d,"raft_term":4},"leader":%d,"raftTerm":4}}`,
			ip, memberID[ip], memberID[leaderIP]))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func TestControlPlaneRebootMovesEtcdLeadershipBeforeTheReset(t *testing.T) {
	f := (&fakeExec{}).
		seq("kubectl get node cp1", nodeJSON("cp1", true, "old"), nodeJSON("cp1", true, "new")).
		on(healthCmd, etcdHealth(nil), nil).
		seq(statusCmd, etcdStatus("192.0.2.11"), etcdStatus("192.0.2.12"))
	m := cpManager(t, f)
	if err := m.Run(context.Background(), Reboot, "cp1", Options{}); err != nil {
		t.Fatal(err)
	}
	f.inOrder(t, "kubectl drain cp1", statusCmd,
		"--endpoints https://192.0.2.11:2379 move-leader bdb4c2140253ce50", statusCmd, "cp1 "+softReboot)
}

func TestControlPlaneRebootOfAFollowerDoesNotMoveTheLeader(t *testing.T) {
	f := (&fakeExec{}).
		seq("kubectl get node cp2", nodeJSON("cp2", true, "old"), nodeJSON("cp2", true, "new")).
		on(healthCmd, etcdHealth(nil), nil).
		on(statusCmd, etcdStatus("192.0.2.11"), nil)
	m := cpManager(t, f)
	if err := m.Run(context.Background(), Reboot, "cp2", Options{}); err != nil {
		t.Fatal(err)
	}
	f.never(t, "move-leader")
	f.inOrder(t, statusCmd, "cp2 "+softReboot)
}

func TestControlPlaneRebootIsRefusedWhenTheLeaderDoesNotMove(t *testing.T) {
	f := (&fakeExec{}).
		on("kubectl get node cp1", nodeJSON("cp1", true, "old"), nil).
		on(healthCmd, etcdHealth(nil), nil).
		on(statusCmd, etcdStatus("192.0.2.11"), nil)
	m := cpManager(t, f)
	err := m.Run(context.Background(), Reboot, "cp1", Options{})
	if !errors.Is(err, ErrUnsafe) || !strings.Contains(err.Error(), "leader") {
		t.Fatalf("err = %v", err)
	}
	f.never(t, "rpower", "reboot")
	f.inOrder(t, "move-leader", "kubectl uncordon cp1")
	if _, ok := readJournal(t, m, "cp1"); ok {
		t.Fatal("journal left after a refusal")
	}
}

func TestEtcdLeader(t *testing.T) {
	lead, members, err := etcdLeader([]byte(etcdStatus("192.0.2.11")))
	if err != nil {
		t.Fatal(err)
	}
	if lead != "192.0.2.11" {
		t.Fatalf("leader = %q", lead)
	}
	if members["192.0.2.11"] != "f4ba0e7443390d26" || members["192.0.2.13"] != "2edd15431fa07c13" || len(members) != 3 {
		t.Fatalf("members = %v", members)
	}
	if _, _, err := etcdLeader([]byte(`[{"Endpoint":"https://192.0.2.11:2379","Status":{"header":{"member_id":1},"leader":9}}]`)); err == nil {
		t.Error("a leader outside the list accepted")
	}
	if _, _, err := etcdLeader([]byte("[]")); err == nil {
		t.Error("no members accepted")
	}
}

// softReboot is the command a control plane gets over ssh. systemd-run returns before the
// shutdown starts, so its exit status says whether the reboot was scheduled.
const softReboot = "systemd-run --on-active=2 systemctl reboot"

func TestControlPlaneRebootIsAnOSRebootNotAReset(t *testing.T) {
	f := (&fakeExec{}).
		seq("kubectl get node cp2", nodeJSON("cp2", true, "old"), nodeJSON("cp2", true, "new")).
		on(healthCmd, etcdHealth(nil), nil)
	m := cpManager(t, f)
	if err := m.Run(context.Background(), Reboot, "cp2", Options{}); err != nil {
		t.Fatal(err)
	}
	f.inOrder(t, "ssh -o BatchMode=yes -o ConnectTimeout=10 cp2 "+softReboot, "kubectl get node cp2", "kubectl uncordon cp2")
	f.never(t, "rpower")
}

func TestControlPlaneRebootResetsWhenTheOSRebootCannotBeScheduled(t *testing.T) {
	f := (&fakeExec{}).
		seq("kubectl get node cp2", nodeJSON("cp2", true, "old"), nodeJSON("cp2", true, "new")).
		on(healthCmd, etcdHealth(nil), nil).
		on(softReboot, "", errors.New("ssh: exit status 255: Connection timed out"))
	m := cpManager(t, f)
	if err := m.Run(context.Background(), Reboot, "cp2", Options{}); err != nil {
		t.Fatal(err)
	}
	f.inOrder(t, softReboot, "rpower cp2 reset", "kubectl uncordon cp2")
}

func TestWorkerRebootIsStillAReset(t *testing.T) {
	f := (&fakeExec{}).seq("kubectl get node w1", nodeJSON("w1", true, "old"), nodeJSON("w1", true, "new"))
	m := cpManager(t, f)
	if err := m.Run(context.Background(), Reboot, "w1", Options{}); err != nil {
		t.Fatal(err)
	}
	f.inOrder(t, "rpower w1 reset")
	f.never(t, "systemctl reboot", healthCmd)
}
