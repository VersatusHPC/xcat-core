package guard

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

type fakeExec struct {
	table string
	calls []string
}

func (f *fakeExec) Run(_ context.Context, _ string, name string, args ...string) ([]byte, error) {
	argv := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, argv)
	if argv == "tabdump policy" {
		return []byte(f.table), nil
	}
	return nil, nil
}

func (f *fakeExec) writes() []string {
	var w []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "chtab") {
			w = append(w, c)
		}
	}
	return w
}

const header = "#priority,name,host,commands,noderange,parameters,time,rule,comments,disable\n"
const stock = header + `"1","root",,,,,,"allow",,
"1.2","mn",,,,,,"trusted",,
"4.4",,,"getpostscript",,,,"allow",,
`

func csvRow(r Rule) string {
	q := func(s string) string {
		if s == "" {
			return ""
		}
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return strings.Join([]string{q(r.Priority), q(r.Name), "", q(r.Commands), q(r.Noderange), q(r.Parameters), "", q(r.Rule), q(r.Comments), ""}, ",") + "\n"
}

func withGuard(rules []Rule) string {
	s := stock
	for _, r := range rules {
		s += csvRow(r)
	}
	return s
}

func prio(t *testing.T, r Rule) float64 {
	t.Helper()
	p, err := strconv.ParseFloat(r.Priority, 64)
	if err != nil {
		t.Fatalf("priority %q: %v", r.Priority, err)
	}
	return p
}

func TestRulesAllowTheToolThenDenyEveryoneBeforeRoot(t *testing.T) {
	rs := Rules("xcat-k8s", "k8s-cp,k8s-worker")
	if len(rs) == 0 {
		t.Fatal("no rules")
	}
	var deny *Rule
	for i := range rs {
		r := rs[i]
		if r.Comments != Marker {
			t.Errorf("row %s has comments %q", r.Priority, r.Comments)
		}
		if p := prio(t, r); p >= 1 {
			t.Errorf("row %s is not before root's allow at priority 1", r.Priority)
		}
		if i > 0 && prio(t, rs[i-1]) >= prio(t, r) {
			t.Errorf("rows not in priority order: %s then %s", rs[i-1].Priority, r.Priority)
		}
		if r.Rule == "deny" {
			deny = &rs[i]
		}
	}
	if rs[0].Name != "xcat-k8s" || rs[0].Rule != "allow" || rs[0].Commands != "" {
		t.Errorf("first row = %+v, want an allow of every command for xcat-k8s", rs[0])
	}
	if deny == nil {
		t.Fatal("no deny row")
	}
	if deny.Name != "" || deny.Noderange != "k8s-cp,k8s-worker" {
		t.Errorf("deny row = %+v, want every principal on the Kubernetes noderange", *deny)
	}
	for _, c := range []string{"rpower", "nodeset", "rinstall", "rnetboot", "rmvm"} {
		if !strings.Contains(","+deny.Commands+",", ","+c+",") {
			t.Errorf("deny row does not cover %s: %q", c, deny.Commands)
		}
	}
	// An allow row for a read-only verb must not open the command to unauthenticated peers.
	for _, r := range rs[1:] {
		if r.Rule == "allow" && r.Name != "*" {
			t.Errorf("row %s allows name %q; want * (any authenticated principal)", r.Priority, r.Name)
		}
	}
}

// xcatd matches policy.parameters with a Perl regex against the joined arguments. The
// patterns use only syntax that Go's regexp reads the same way.
func TestReadOnlyVerbsStayAllowedAndStateChangesDoNot(t *testing.T) {
	allowed := map[string]*regexp.Regexp{}
	for _, r := range Rules("xcat-k8s", "k8s-worker") {
		if r.Rule == "allow" && r.Parameters != "" {
			allowed[r.Commands] = regexp.MustCompile(r.Parameters)
		}
	}
	cases := []struct {
		cmd, args string
		ok        bool
	}{
		{"rpower", "stat", true}, {"rpower", "state", true}, {"rpower", "-V stat", true},
		{"rpower", "off", false}, {"rpower", "reset", false}, {"rpower", "boot", false},
		{"rpower", "on", false}, {"rpower", "softoff", false}, {"rpower", "statx", false},
		{"nodeset", "stat", true}, {"nodeset", "osimage=rocky9", false}, {"nodeset", "boot", false},
		{"nodeset", "shell", false},
	}
	for _, c := range cases {
		re := allowed[c.cmd]
		got := re != nil && re.MatchString(c.args)
		if got != c.ok {
			t.Errorf("%s %s: allowed=%v, want %v", c.cmd, c.args, got, c.ok)
		}
	}
}

func TestParsePolicyReadsTabdump(t *testing.T) {
	rs, err := ParsePolicy([]byte(stock + `"0.5",,,"rpower,nodeset","k8s-worker","^(stat)$",,"deny","a ""quoted"" note",` + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 4 {
		t.Fatalf("got %d rows", len(rs))
	}
	r := rs[3]
	if r.Priority != "0.5" || r.Commands != "rpower,nodeset" || r.Noderange != "k8s-worker" ||
		r.Parameters != "^(stat)$" || r.Rule != "deny" || r.Comments != `a "quoted" note` {
		t.Fatalf("row = %+v", r)
	}
}

func TestInstallWritesEveryRowOnAStockTable(t *testing.T) {
	f := &fakeExec{table: stock}
	g := Guard{Exec: f, User: "xcat-k8s", Noderange: "k8s-cp,k8s-worker"}
	n, err := g.Install(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := Rules("xcat-k8s", "k8s-cp,k8s-worker")
	if n != len(want) || len(f.writes()) != len(want) {
		t.Fatalf("wrote %d (calls %v), want %d", n, f.writes(), len(want))
	}
	for i, r := range want {
		w := f.writes()[i]
		for _, frag := range []string{"priority=" + r.Priority, "policy.rule=" + r.Rule, "policy.comments=" + Marker} {
			if !strings.Contains(w, frag) {
				t.Errorf("write %q lacks %q", w, frag)
			}
		}
	}
}

func TestInstallIsIdempotent(t *testing.T) {
	rs := Rules("xcat-k8s", "k8s-worker")
	f := &fakeExec{table: withGuard(rs)}
	g := Guard{Exec: f, User: "xcat-k8s", Noderange: "k8s-worker"}
	rep, err := g.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Installed() {
		t.Fatalf("status = %+v, want installed", rep)
	}
	n, err := g.Install(context.Background())
	if err != nil || n != 0 || len(f.writes()) != 0 {
		t.Fatalf("n=%d err=%v writes=%v", n, err, f.writes())
	}
}

func TestInstallReplacesAStaleGuardRow(t *testing.T) {
	old := Rules("xcat-k8s", "k8s-worker")
	f := &fakeExec{table: withGuard(old)}
	g := Guard{Exec: f, User: "xcat-k8s", Noderange: "k8s-cp,k8s-worker"}
	if _, err := g.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(f.writes(), "\n")
	if !strings.Contains(joined, "policy.noderange=k8s-cp,k8s-worker") {
		t.Fatalf("stale noderange not rewritten:\n%s", joined)
	}
	if !strings.Contains(joined, "chtab -d") {
		t.Fatalf("stale row not deleted before the rewrite (an empty column would survive):\n%s", joined)
	}
}

func TestInstallRefusesAForeignRowAtAGuardPriority(t *testing.T) {
	rs := Rules("xcat-k8s", "k8s-worker")
	foreign := Rule{Priority: rs[len(rs)-1].Priority, Name: "admin", Rule: "allow"}
	f := &fakeExec{table: withGuard([]Rule{foreign})}
	g := Guard{Exec: f, User: "xcat-k8s", Noderange: "k8s-worker"}
	_, err := g.Install(context.Background())
	if err == nil || !strings.Contains(err.Error(), "admin") {
		t.Fatalf("err = %v, want a refusal naming the foreign row", err)
	}
	if len(f.writes()) != 0 {
		t.Fatalf("wrote %v", f.writes())
	}
}

func TestUninstallRemovesOnlyGuardRows(t *testing.T) {
	rs := Rules("xcat-k8s", "k8s-worker")
	f := &fakeExec{table: withGuard(rs)}
	g := Guard{Exec: f, User: "xcat-k8s", Noderange: "k8s-worker"}
	n, err := g.Uninstall(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != len(rs) {
		t.Fatalf("removed %d, want %d", n, len(rs))
	}
	for _, w := range f.writes() {
		if !strings.HasPrefix(w, "chtab -d priority=0.") || !strings.HasSuffix(w, " policy") {
			t.Errorf("unexpected write %q", w)
		}
	}
	for _, stockPrio := range []string{"priority=1 ", "priority=1.2 ", "priority=4.4 "} {
		if strings.Contains(strings.Join(f.writes(), " ")+" ", stockPrio) {
			t.Fatalf("deleted a stock row (%s): %v", stockPrio, f.writes())
		}
	}
}
