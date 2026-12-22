package xcat

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestParseStanzaNodes(t *testing.T) {
	f, err := os.Open("../testdata/lsdef-nodes.stanza")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	objs, err := ParseStanza(f)
	if err != nil {
		t.Fatalf("ParseStanza: %v", err)
	}
	if len(objs) != 3 {
		t.Fatalf("got %d objects, want 3", len(objs))
	}
	if objs[0].Name != "node-w1" || objs[0].Attrs["ip"] != "192.168.141.21" {
		t.Errorf("first object = %+v", objs[0])
	}
	if objs[1].Attrs["postscripts"] != "syslog,remoteshell,syncfiles" {
		t.Errorf("comma value lost: %q", objs[1].Attrs["postscripts"])
	}
}

func TestParseStanzaRejectsAttrBeforeObject(t *testing.T) {
	_, err := ParseStanza(strings.NewReader("    ip=1.2.3.4\n"))
	if err == nil || !strings.Contains(err.Error(), "attribute before any object") {
		t.Fatalf("err = %v, want 'attribute before any object'", err)
	}
}

func TestNodeFromObject(t *testing.T) {
	n := NodeFromObject(Object{Name: "a", Attrs: map[string]string{
		"groups": "k8s-cp, all", "ip": "10.0.0.1", "provmethod": "img", "os": "alma9.8"}})
	want := Node{Name: "a", IP: "10.0.0.1", Groups: []string{"k8s-cp", "all"}, OSImage: "img", OS: "alma9.8",
		Attrs: map[string]string{"groups": "k8s-cp, all", "ip": "10.0.0.1", "provmethod": "img", "os": "alma9.8"}}
	if !reflect.DeepEqual(n, want) {
		t.Fatalf("got %+v\nwant %+v", n, want)
	}
	if !n.InGroup("all") || n.InGroup("k8s") {
		t.Fatalf("InGroup wrong for %v", n.Groups)
	}
}

// fakeRunner records the argv it was asked to run and returns canned output.
type fakeRunner struct {
	calls [][]string
	out   map[string]string
	err   error
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	argv := append([]string{name}, args...)
	f.calls = append(f.calls, argv)
	return []byte(f.out[strings.Join(argv, " ")]), f.err
}

func TestLsdefClientListNodes(t *testing.T) {
	data, _ := os.ReadFile("../testdata/lsdef-nodes.stanza")
	r := &fakeRunner{out: map[string]string{"lsdef -t node -z k8s-cp,k8s-worker": string(data)}}
	c := &LsdefClient{Runner: r}
	nodes, err := c.ListNodes(context.Background(), "k8s-cp,k8s-worker")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(nodes); got != 3 {
		t.Fatalf("got %d nodes, want 3", got)
	}
	if nodes[1].Name != "node-cp1" || nodes[1].IP != "192.168.141.11" {
		t.Errorf("node 1 = %+v", nodes[1])
	}
	if want := []string{"lsdef", "-t", "node", "-z", "k8s-cp,k8s-worker"}; !reflect.DeepEqual(r.calls[0], want) {
		t.Errorf("argv = %v, want %v", r.calls[0], want)
	}
}

func TestLsdefClientListNetworks(t *testing.T) {
	data, _ := os.ReadFile("../testdata/lsdef-networks.stanza")
	r := &fakeRunner{out: map[string]string{"lsdef -t network -z": string(data)}}
	nets, err := (&LsdefClient{Runner: r}).ListNetworks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(nets) != 2 || nets[0].Net != "192.168.141.0" || nets[0].Mask != "255.255.255.0" ||
		nets[0].Gateway != "192.168.141.1" || nets[0].Interface != "ens4" {
		t.Fatalf("nets = %+v", nets)
	}
}

func TestLsdefClientPropagatesError(t *testing.T) {
	r := &fakeRunner{err: errors.New("exit status 1")}
	_, err := (&LsdefClient{Runner: r}).ListNodes(context.Background(), "nosuch")
	if err == nil || !strings.Contains(err.Error(), "lsdef") {
		t.Fatalf("err = %v, want an error naming lsdef", err)
	}
}

func TestNetworkContains(t *testing.T) {
	n := Network{Net: "192.168.141.0", Mask: "255.255.255.0"}
	if !n.Contains("192.168.141.21") || n.Contains("192.168.142.1") || n.Contains("bogus") {
		t.Fatal("Contains is wrong")
	}
	if got := n.PrefixLen(); got != 24 {
		t.Fatalf("PrefixLen = %d", got)
	}
}

type argvRunner struct{ argv []string }

func (r *argvRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.argv = append([]string{name}, args...)
	return nil, nil
}

// lsdef with an empty noderange argument fails; without one it lists every node.
func TestListNodesWithoutANoderangeListsEveryNode(t *testing.T) {
	r := &argvRunner{}
	if _, err := (&LsdefClient{Runner: r}).ListNodes(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.argv, " "); got != "lsdef -t node -z" {
		t.Fatalf("argv = %q", got)
	}
}

func TestLsdefClientSiteDomain(t *testing.T) {
	stanza := "# <xCAT data object stanza file>\n\nclustersite:\n    objtype=site\n    domain=xcat141.lab\n    master=192.168.141.1\n"
	r := &fakeRunner{out: map[string]string{"lsdef -t site -z clustersite": stanza}}
	d, err := (&LsdefClient{Runner: r}).SiteDomain(context.Background())
	if err != nil || d != "xcat141.lab" {
		t.Fatalf("SiteDomain = %q, %v; want xcat141.lab", d, err)
	}
	r = &fakeRunner{out: map[string]string{"lsdef -t site -z clustersite": "clustersite:\n    objtype=site\n"}}
	if d, err := (&LsdefClient{Runner: r}).SiteDomain(context.Background()); err != nil || d != "" {
		t.Fatalf("SiteDomain without domain = %q, %v; want empty", d, err)
	}
}
