package workflow

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/VersatusHPC/xcat-k8s/xcat"
)

type call struct {
	Dir  string
	Argv string
}

// fakeExec records commands and answers from a table keyed on the argv.
type fakeExec struct {
	calls []call
	out   map[string]string
	fail  map[string]error
}

func (f *fakeExec) Run(_ context.Context, dir, name string, args ...string) ([]byte, error) {
	argv := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, call{dir, argv})
	return []byte(f.out[argv]), f.fail[argv]
}

func nodes() []xcat.Node {
	mk := func(n, img string) xcat.Node {
		return xcat.NodeFromObject(xcat.Object{Name: n, Attrs: map[string]string{"provmethod": img, "ip": "192.0.2.1"}})
	}
	return []xcat.Node{mk("w1", "imgA"), mk("cp1", "imgA"), mk("w2", "imgB")}
}

func TestProvisionUsesNodesetAndRpower(t *testing.T) {
	f := &fakeExec{}
	if err := (&Driver{Exec: f}).Provision(context.Background(), nodes()); err != nil {
		t.Fatal(err)
	}
	want := []call{
		{"", "nodeset cp1,w1 osimage=imgA"},
		{"", "nodeset w2 osimage=imgB"},
		{"", "rpower cp1,w1,w2 boot"},
	}
	if !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("calls = %v\nwant    %v", f.calls, want)
	}
}

// With the guard installed, xcatd refuses nodeset and rpower on Kubernetes nodes from
// root. They must run through XcatExec, which carries the xcat-k8s identity.
func TestProvisionRunsXcatCommandsThroughXcatExec(t *testing.T) {
	f, x := &fakeExec{}, &fakeExec{}
	if err := (&Driver{Exec: f, XcatExec: x}).Provision(context.Background(), nodes()); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("root ran %v", f.calls)
	}
	if len(x.calls) != 3 {
		t.Fatalf("xcat identity ran %v", x.calls)
	}
}

func TestProvisionRefusesNodeWithoutImage(t *testing.T) {
	n := []xcat.Node{xcat.NodeFromObject(xcat.Object{Name: "x", Attrs: map[string]string{}})}
	err := (&Driver{Exec: &fakeExec{}}).Provision(context.Background(), n)
	if err == nil || !strings.Contains(err.Error(), "x has no provmethod") {
		t.Fatalf("err = %v", err)
	}
}

func TestWaitReachableRetriesUntilAllAnswer(t *testing.T) {
	f := &fakeExec{fail: map[string]error{}}
	probe := func(n string) string {
		return "ssh -o BatchMode=yes -o ConnectTimeout=5 -o StrictHostKeyChecking=no " + n + " true"
	}
	f.fail[probe("w1")] = errors.New("no route")
	d := &Driver{Exec: f, Sleep: func(time.Duration) { delete(f.fail, probe("w1")) }}
	if err := d.WaitReachable(context.Background(), []string{"cp1", "w1"}, 3); err != nil {
		t.Fatalf("WaitReachable: %v", err)
	}
	if got := len(f.calls); got != 3 { // cp1 ok, w1 fails; then only w1 again
		t.Fatalf("probe count = %d, want 3: %v", got, f.calls)
	}
}

func TestWaitReachableGivesUp(t *testing.T) {
	f := &fakeExec{fail: map[string]error{
		"ssh -o BatchMode=yes -o ConnectTimeout=5 -o StrictHostKeyChecking=no w1 true": errors.New("no route")}}
	d := &Driver{Exec: f, Sleep: func(time.Duration) {}}
	err := d.WaitReachable(context.Background(), []string{"w1"}, 2)
	if err == nil || !strings.Contains(err.Error(), "w1") {
		t.Fatalf("err = %v, want it to name w1", err)
	}
}

func TestKubesprayRunsClusterPlaybookInItsDir(t *testing.T) {
	f := &fakeExec{}
	d := &Driver{Exec: f, KubesprayDir: "/k/kubespray", Ansible: "/k/venv/bin/ansible-playbook"}
	if err := d.Kubespray(context.Background(), "/k/inv/hosts.ini", "cluster.yml"); err != nil {
		t.Fatal(err)
	}
	want := call{"/k/kubespray", "/k/venv/bin/ansible-playbook -i /k/inv/hosts.ini -b cluster.yml"}
	if len(f.calls) != 1 || f.calls[0] != want {
		t.Fatalf("calls = %v, want %v", f.calls, want)
	}
}

func TestKubesprayPassesTags(t *testing.T) {
	f := &fakeExec{}
	d := &Driver{Exec: f, KubesprayDir: "/k", Ansible: "ap", Tags: "client,network"}
	if err := d.Kubespray(context.Background(), "/inv", "cluster.yml"); err != nil {
		t.Fatal(err)
	}
	if want := "ap -i /inv -b cluster.yml --tags client,network"; len(f.calls) != 1 || f.calls[0].Argv != want {
		t.Fatalf("calls = %v, want %q", f.calls, want)
	}
}

func TestValidateAsksFirstControlPlane(t *testing.T) {
	f := &fakeExec{out: map[string]string{
		"ssh -o BatchMode=yes cp1 kubectl get nodes -o json": `{"items":[{"metadata":{"name":"cp1"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},{"metadata":{"name":"w1"},"status":{"conditions":[{"type":"Ready","status":"Unknown"}]}}]}`,
	}}
	err := (&Driver{Exec: f}).Validate(context.Background(), "cp1", []string{"cp1", "w1"})
	if err == nil || !strings.Contains(err.Error(), "w1 is not Ready") {
		t.Fatalf("err = %v", err)
	}
}

// A systemd unit starts xcat-k8s without the login profile that puts xCAT on PATH.
func TestXcatPathAddsTheXcatDirectoriesOnce(t *testing.T) {
	for _, c := range []struct{ path, root, want string }{
		{"/usr/bin:/bin", "", "/usr/bin:/bin:/opt/xcat/bin:/opt/xcat/sbin"},
		{"/usr/bin", "/x", "/usr/bin:/x/bin:/x/sbin"},
		{"/opt/xcat/bin:/usr/bin:/opt/xcat/sbin", "/opt/xcat", "/opt/xcat/bin:/usr/bin:/opt/xcat/sbin"},
		{"/opt/xcat/bin:/usr/bin", "", "/opt/xcat/bin:/usr/bin:/opt/xcat/sbin"},
		{"", "", "/opt/xcat/bin:/opt/xcat/sbin"},
	} {
		if got := XcatPath(c.path, c.root); got != c.want {
			t.Errorf("XcatPath(%q, %q) = %q, want %q", c.path, c.root, got, c.want)
		}
	}
}

// The node list that the first control plane gives after kubeadm init, before the network
// plugin: the kubelet reports NotReady because the CNI is not initialised.
const nodesBeforeCNI = `{"items":[{"metadata":{"name":"cp1"},"status":{"conditions":[{"type":"Ready","status":"False","reason":"KubeletNotReady","message":"container runtime network not ready: NetworkReady=false reason:NetworkPluginNotReady message:Network plugin returns error: cni plugin not initialized"}]}}]}`

const probeCP1 = "ssh -o BatchMode=yes -o ConnectTimeout=5 cp1 kubectl --kubeconfig /etc/kubernetes/admin.conf get nodes -o json"

func TestDeployInstallsTheNetworkFirstAfterAStopBeforeIt(t *testing.T) {
	f := &fakeExec{out: map[string]string{probeCP1: nodesBeforeCNI}}
	d := &Driver{Exec: f, KubesprayDir: "/k", Ansible: "ap"}
	if err := d.Deploy(context.Background(), "/inv", "cluster.yml", "cp1"); err != nil {
		t.Fatal(err)
	}
	want := []call{{"", probeCP1},
		{"/k", "ap -i /inv -b cluster.yml --tags client,network --limit cp1"},
		{"/k", "ap -i /inv -b cluster.yml"}}
	if !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("calls =\n%v\nwant\n%v", f.calls, want)
	}
}

func TestDeployRunsOnceOnAClusterWithANetwork(t *testing.T) {
	f := &fakeExec{out: map[string]string{probeCP1: `{"items":[{"metadata":{"name":"cp1"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},{"metadata":{"name":"w1"},"status":{"conditions":[{"type":"Ready","status":"Unknown","message":"Kubelet stopped posting node status."}]}}]}`}}
	d := &Driver{Exec: f, KubesprayDir: "/k", Ansible: "ap"}
	if err := d.Deploy(context.Background(), "/inv", "cluster.yml", "cp1"); err != nil {
		t.Fatal(err)
	}
	want := []call{{"", probeCP1}, {"/k", "ap -i /inv -b cluster.yml"}}
	if !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("calls = %v, want %v", f.calls, want)
	}
}

func TestDeployRunsOnceBeforeKubeadmInit(t *testing.T) {
	f := &fakeExec{fail: map[string]error{probeCP1: errors.New("exit status 1")}}
	d := &Driver{Exec: f, KubesprayDir: "/k", Ansible: "ap"}
	if err := d.Deploy(context.Background(), "/inv", "cluster.yml", "cp1"); err != nil {
		t.Fatal(err)
	}
	want := []call{{"", probeCP1}, {"/k", "ap -i /inv -b cluster.yml"}}
	if !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("calls = %v, want %v", f.calls, want)
	}
}

func TestDeployStopsWhenTheNetworkRunFails(t *testing.T) {
	net := "ap -i /inv -b cluster.yml --tags client,network --limit cp1"
	f := &fakeExec{out: map[string]string{probeCP1: nodesBeforeCNI}, fail: map[string]error{net: errors.New("exit status 2")}}
	d := &Driver{Exec: f, KubesprayDir: "/k", Ansible: "ap"}
	err := d.Deploy(context.Background(), "/inv", "cluster.yml", "cp1")
	if err == nil || !strings.Contains(err.Error(), "client,network") {
		t.Fatalf("err = %v", err)
	}
	if len(f.calls) != 2 {
		t.Fatalf("calls = %v: the full run must not start after a failed network run", f.calls)
	}
}

func TestDeployKeepsTagsAndOtherPlaybooks(t *testing.T) {
	for _, c := range []struct{ tags, playbook, want string }{
		{"client,network", "cluster.yml", "ap -i /inv -b cluster.yml --tags client,network"},
		{"", "scale.yml", "ap -i /inv -b scale.yml"},
	} {
		f := &fakeExec{out: map[string]string{probeCP1: nodesBeforeCNI}}
		d := &Driver{Exec: f, KubesprayDir: "/k", Ansible: "ap", Tags: c.tags}
		if err := d.Deploy(context.Background(), "/inv", c.playbook, "cp1"); err != nil {
			t.Fatal(err)
		}
		if want := []call{{"/k", c.want}}; !reflect.DeepEqual(f.calls, want) {
			t.Fatalf("tags %q %s: calls = %v, want %v", c.tags, c.playbook, f.calls, want)
		}
	}
}

// streamExec models LocalExec{Stream: true}: the output goes to the terminal, Run returns none.
type streamExec struct{ calls []call }

func (s *streamExec) Run(_ context.Context, dir, name string, args ...string) ([]byte, error) {
	s.calls = append(s.calls, call{dir, strings.Join(append([]string{name}, args...), " ")})
	return nil, nil
}

// The deploy command streams Kubespray to the terminal. The probe must still read its output.
func TestDeployProbesThroughExecAndStreamsKubespray(t *testing.T) {
	f := &fakeExec{out: map[string]string{probeCP1: nodesBeforeCNI}}
	s := &streamExec{}
	d := &Driver{Exec: f, AnsibleExec: s, KubesprayDir: "/k", Ansible: "ap"}
	if err := d.Deploy(context.Background(), "/inv", "cluster.yml", "cp1"); err != nil {
		t.Fatal(err)
	}
	if want := []call{{"", probeCP1}}; !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("Exec calls = %v, want %v", f.calls, want)
	}
	want := []call{{"/k", "ap -i /inv -b cluster.yml --tags client,network --limit cp1"}, {"/k", "ap -i /inv -b cluster.yml"}}
	if !reflect.DeepEqual(s.calls, want) {
		t.Fatalf("AnsibleExec calls = %v, want %v", s.calls, want)
	}
}

// A worker that never joined has no calico pod, and the network run waits 300 s on it for
// calico-kubeconfig. Limit that run to the nodes that the cluster lists.
func TestDeployLimitsTheNetworkRunToRegisteredNodes(t *testing.T) {
	two := `{"items":[` +
		`{"metadata":{"name":"cp2"},"status":{"conditions":[{"type":"Ready","status":"False","message":"container runtime network not ready: NetworkReady=false"}]}},` +
		`{"metadata":{"name":"cp1"},"status":{"conditions":[{"type":"Ready","status":"False","message":"container runtime network not ready: NetworkReady=false"}]}}]}`
	f := &fakeExec{out: map[string]string{probeCP1: two}}
	d := &Driver{Exec: f, KubesprayDir: "/k", Ansible: "ap"}
	if err := d.Deploy(context.Background(), "/inv", "cluster.yml", "cp1"); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 3 || f.calls[1].Argv != "ap -i /inv -b cluster.yml --tags client,network --limit cp1,cp2" {
		t.Fatalf("calls = %v", f.calls)
	}
}

const readyCP1W1 = `{"items":[{"metadata":{"name":"cp1"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},{"metadata":{"name":"w1"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`

// Ready nodes are not enough: etcd and the kube-vip lease compare times between nodes.
func TestValidateRefusesANodeWithAnUnsynchronisedClock(t *testing.T) {
	f := &fakeExec{out: map[string]string{
		"ssh -o BatchMode=yes cp1 kubectl get nodes -o json":               readyCP1W1,
		"ssh -o BatchMode=yes -o ConnectTimeout=5 cp1 chronyc -c tracking": "C0A88D01,mn,4,1.0,0.0002,0,0,0,0,0,0,0,64,Normal\n",
		"ssh -o BatchMode=yes -o ConnectTimeout=5 w1 chronyc -c tracking":  "00000000,,0,0,0,0,0,0,0,0,1,1,0.0,Not synchronised\n",
	}}
	err := (&Driver{Exec: f}).Validate(context.Background(), "cp1", []string{"cp1", "w1"})
	if err == nil || !strings.Contains(err.Error(), "w1 clock is not synchronised") || strings.Contains(err.Error(), "cp1 clock") {
		t.Fatalf("err = %v", err)
	}
}

func TestValidateRefusesANodeItCannotAskForItsClock(t *testing.T) {
	f := &fakeExec{out: map[string]string{
		"ssh -o BatchMode=yes cp1 kubectl get nodes -o json":               readyCP1W1,
		"ssh -o BatchMode=yes -o ConnectTimeout=5 cp1 chronyc -c tracking": "C0A88D01,mn,4,1.0,0.0002,0,0,0,0,0,0,0,64,Normal\n",
	}, fail: map[string]error{
		"ssh -o BatchMode=yes -o ConnectTimeout=5 w1 chronyc -c tracking": errors.New("exit status 255"),
	}}
	err := (&Driver{Exec: f}).Validate(context.Background(), "cp1", []string{"cp1", "w1"})
	if err == nil || !strings.Contains(err.Error(), "chronyc on w1") {
		t.Fatalf("err = %v", err)
	}
}

func TestValidatePassesWithReadyNodesAndSynchronisedClocks(t *testing.T) {
	f := &fakeExec{out: map[string]string{
		"ssh -o BatchMode=yes cp1 kubectl get nodes -o json":               readyCP1W1,
		"ssh -o BatchMode=yes -o ConnectTimeout=5 cp1 chronyc -c tracking": "C0A88D01,mn,4,1.0,0.0002,0,0,0,0,0,0,0,64,Normal\n",
		"ssh -o BatchMode=yes -o ConnectTimeout=5 w1 chronyc -c tracking":  "C0A88D01,mn,4,1.0,-0.0300,0,0,0,0,0,0,0,64,Normal\n",
	}}
	if err := (&Driver{Exec: f}).Validate(context.Background(), "cp1", []string{"cp1", "w1"}); err != nil {
		t.Fatalf("err = %v", err)
	}
}

// LocalExec names the failed command once, with its exit status and standard error.
func TestLocalExecNamesTheFailedCommand(t *testing.T) {
	_, err := LocalExec{}.Run(context.Background(), "", "sh", "-c", "echo no such image >&2; exit 3")
	if err == nil || err.Error() != "sh: exit status 3: no such image" {
		t.Fatalf("err = %v", err)
	}
}

// An xCAT command failure keeps the LocalExec form: the command name appears once.
func TestProvisionNamesTheFailedXcatCommandOnce(t *testing.T) {
	for _, c := range []struct{ argv, name string }{
		{"nodeset cp1,w1 osimage=imgA", "nodeset"},
		{"rpower cp1,w1,w2 boot", "rpower"},
	} {
		f := &fakeExec{fail: map[string]error{c.argv: errors.New(c.name + ": exit status 1: Error: refused")}}
		err := (&Driver{Exec: f}).Provision(context.Background(), nodes())
		if err == nil || strings.Count(err.Error(), c.name) != 1 || !strings.Contains(err.Error(), "Error: refused") {
			t.Fatalf("%s: err = %v", c.name, err)
		}
	}
}
