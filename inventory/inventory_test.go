package inventory

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VersatusHPC/xcat-k8s/xcat"
)

// mockClient stands in for xCAT.
type mockClient struct {
	nodes []xcat.Node
	nets  []xcat.Network
	asked string
}

func (m *mockClient) ListNodes(_ context.Context, nr string) ([]xcat.Node, error) {
	m.asked = nr
	return m.nodes, nil
}
func (m *mockClient) ListNetworks(context.Context) ([]xcat.Network, error) { return m.nets, nil }

func node(name, ip, groups, img string) xcat.Node {
	return xcat.NodeFromObject(xcat.Object{Name: name, Attrs: map[string]string{
		"ip": ip, "groups": groups, "provmethod": img, "os": "alma9.8"}})
}

var provNet = xcat.Network{Name: "192_168_141_0-255_255_255_0", Net: "192.168.141.0",
	Mask: "255.255.255.0", Gateway: "192.168.141.1", Interface: "ens4"}

func cfg() Config { return Config{ControlPlaneGroup: "k8s-cp", WorkerGroup: "k8s-worker"} }

func TestBuildGolden(t *testing.T) {
	// Out of order on purpose: the output must be sorted.
	m := &mockClient{
		nodes: []xcat.Node{
			node("w2", "192.168.141.22", "k8s-worker,all", "alma9.8-x86_64-install-compute"),
			node("cp1", "192.168.141.11", "k8s-cp,all", "alma9.8-x86_64-install-compute"),
			node("w1", "192.168.141.21", "all,k8s-worker", "alma9.8-x86_64-install-compute"),
		},
		nets: []xcat.Network{provNet},
	}
	got, err := Build(context.Background(), m, cfg())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if m.asked != "k8s-cp,k8s-worker" {
		t.Errorf("noderange asked = %q", m.asked)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "1cp2w.ini"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("inventory differs from golden\n--- got\n%s\n--- want\n%s", got, want)
	}
}

func TestBuildIsDeterministic(t *testing.T) {
	m := &mockClient{nets: []xcat.Network{provNet}, nodes: []xcat.Node{
		node("cp1", "192.168.141.11", "k8s-cp", "i"), node("w1", "192.168.141.21", "k8s-worker", "i")}}
	a, _ := Build(context.Background(), m, cfg())
	m.nodes[0], m.nodes[1] = m.nodes[1], m.nodes[0]
	b, _ := Build(context.Background(), m, cfg())
	if len(a) == 0 || !bytes.Equal(a, b) {
		t.Fatalf("output depends on input order or is empty:\n%s\n---\n%s", a, b)
	}
}

func TestHAControlPlaneGoesToEtcd(t *testing.T) {
	m := &mockClient{nets: []xcat.Network{provNet}, nodes: []xcat.Node{
		node("cp1", "192.168.141.11", "k8s-cp", "i"), node("cp2", "192.168.141.12", "k8s-cp", "i"),
		node("cp3", "192.168.141.13", "k8s-cp", "i"), node("w1", "192.168.141.21", "k8s-worker", "i")}}
	got, err := Build(context.Background(), m, cfg())
	if err != nil {
		t.Fatal(err)
	}
	s := string(got)
	for _, sec := range []string{"[kube_control_plane]\ncp1\ncp2\ncp3\n", "[etcd]\ncp1\ncp2\ncp3\n", "[kube_node]\nw1\n"} {
		if !strings.Contains(s, sec) {
			t.Errorf("missing section %q in\n%s", sec, s)
		}
	}
}

func TestNodeInBothGroups(t *testing.T) {
	m := &mockClient{nets: []xcat.Network{provNet}, nodes: []xcat.Node{
		node("aio", "192.168.141.11", "k8s-cp,k8s-worker", "i")}}
	got, err := Build(context.Background(), m, cfg())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "[kube_control_plane]\naio\n") || !strings.Contains(string(got), "[kube_node]\naio\n") {
		t.Fatalf("all-in-one node not in both roles:\n%s", got)
	}
}

func TestBuildErrors(t *testing.T) {
	cases := []struct {
		name  string
		nodes []xcat.Node
		want  string
	}{
		{"no control plane", []xcat.Node{node("w1", "192.168.141.21", "k8s-worker", "i")}, "no node in control-plane group k8s-cp"},
		{"even etcd", []xcat.Node{node("cp1", "192.168.141.11", "k8s-cp", "i"), node("cp2", "192.168.141.12", "k8s-cp", "i")}, "odd number"},
		{"no ip", []xcat.Node{node("cp1", "", "k8s-cp", "i")}, "cp1 has no ip attribute"},
		{"ip off every network", []xcat.Node{node("cp1", "10.9.9.9", "k8s-cp", "i")}, "cp1: 10.9.9.9 is on no xCAT network"},
		{"bad name", []xcat.Node{node("CP_1", "192.168.141.11", "k8s-cp", "i")}, "not a valid Kubernetes node name"},
		{"pod overlap", []xcat.Node{node("cp1", "10.233.64.5", "k8s-cp", "i")}, "overlaps kube_pods_subnet"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			nets := []xcat.Network{provNet, {Net: "10.233.64.0", Mask: "255.255.255.0"}}
			if c.name != "pod overlap" {
				nets = []xcat.Network{provNet}
			}
			_, err := Build(context.Background(), &mockClient{nodes: c.nodes, nets: nets}, cfg())
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want it to contain %q", err, c.want)
			}
		})
	}
}

func TestWriteIfChanged(t *testing.T) {
	p := filepath.Join(t.TempDir(), "inv", "hosts.ini")
	changed, err := WriteIfChanged(p, []byte("a\n"))
	if err != nil || !changed {
		t.Fatalf("first write: changed=%v err=%v", changed, err)
	}
	st1, _ := os.Stat(p)
	changed, err = WriteIfChanged(p, []byte("a\n"))
	if err != nil || changed {
		t.Fatalf("same content: changed=%v err=%v", changed, err)
	}
	st2, _ := os.Stat(p)
	if !st1.ModTime().Equal(st2.ModTime()) {
		t.Fatal("same content rewrote the file")
	}
	if changed, _ = WriteIfChanged(p, []byte("b\n")); !changed {
		t.Fatal("new content not written")
	}
	if b, _ := os.ReadFile(p); string(b) != "b\n" {
		t.Fatalf("content = %q", b)
	}
}

func TestBuildSearchDomains(t *testing.T) {
	m := &mockClient{nodes: []xcat.Node{node("cp1", "192.168.141.11", "k8s-cp", "i")}, nets: []xcat.Network{provNet}}
	c := cfg()
	c.SearchDomains = []string{"xcat141.lab", "example.org"}
	got, err := Build(context.Background(), m, c)
	if err != nil {
		t.Fatal(err)
	}
	if want := "\nsearchdomains=[\"xcat141.lab\",\"example.org\"]\n"; !strings.Contains(string(got), want) {
		t.Fatalf("no %q in\n%s", want, got)
	}
	got, _ = Build(context.Background(), m, cfg())
	if strings.Contains(string(got), "searchdomains") {
		t.Fatalf("searchdomains written with no domain:\n%s", got)
	}
}
