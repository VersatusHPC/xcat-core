package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// unitFile maps section -> key -> values, in file order.
type unitFile map[string]map[string][]string

func parseUnit(t *testing.T, text string) unitFile {
	t.Helper()
	u := unitFile{}
	sec := ""
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]"):
			sec = line[1 : len(line)-1]
			u[sec] = map[string][]string{}
		default:
			k, v, ok := strings.Cut(line, "=")
			if !ok || sec == "" {
				t.Fatalf("unit line %q is not key=value in a section", line)
			}
			u[sec][k] = append(u[sec][k], v)
		}
	}
	return u
}

// execWords splits an ExecStart value as systemd does for double-quoted words.
func execWords(t *testing.T, v string) []string {
	t.Helper()
	var words []string
	for v = strings.TrimSpace(v); v != ""; v = strings.TrimSpace(v) {
		if v[0] != '"' {
			w, rest, _ := strings.Cut(v, " ")
			words, v = append(words, w), rest
			continue
		}
		var b strings.Builder
		i := 1
		for ; i < len(v) && v[i] != '"'; i++ {
			switch {
			case v[i] == '\\' && i+1 < len(v):
				i++
				b.WriteByte(v[i])
			case (v[i] == '%' || v[i] == '$') && i+1 < len(v) && v[i+1] == v[i]:
				i++
				b.WriteByte(v[i])
			case v[i] == '%' || v[i] == '$':
				t.Fatalf("ExecStart %q: unescaped %c is expanded by systemd", v, v[i])
			default:
				b.WriteByte(v[i])
			}
		}
		if i == len(v) {
			t.Fatalf("ExecStart %q: unterminated quote", v)
		}
		words, v = append(words, b.String()), v[i+1:]
	}
	return words
}

func TestServeUnitStartsAtBootAndAfterAFailure(t *testing.T) {
	u := parseUnit(t, serveUnit("/usr/local/bin/xcat-k8s", []string{"-interval=10s"}))
	if !slices.Contains(u["Install"]["WantedBy"], "multi-user.target") {
		t.Errorf("[Install] WantedBy = %q, want multi-user.target: the API must start at boot", u["Install"]["WantedBy"])
	}
	if r := u["Service"]["Restart"]; len(r) != 1 || (r[0] != "on-failure" && r[0] != "always") {
		t.Errorf("[Service] Restart = %q, want on-failure or always", r)
	}
	after := strings.Fields(strings.Join(u["Unit"]["After"], " "))
	wants := strings.Fields(strings.Join(u["Unit"]["Wants"], " "))
	for _, dep := range []string{"network-online.target", "xcatd.service"} {
		if !slices.Contains(after, dep) || !slices.Contains(wants, dep) {
			t.Errorf("[Unit] After %q, Wants %q: want both to name %s (serve reads xCAT through xcatd)", after, wants, dep)
		}
	}
}

func TestServeUnitExecStartKeepsEveryArgument(t *testing.T) {
	args := []string{"-o=/root/my inv/inventory.ini", "-tokens=/etc/100%/t", "-kubespray-dir=/srv/$HOME\\ks\"x"}
	u := parseUnit(t, serveUnit("/usr/local/bin/xcat-k8s", args))
	es := u["Service"]["ExecStart"]
	if len(es) != 1 {
		t.Fatalf("[Service] ExecStart = %q, want one line", es)
	}
	got := execWords(t, es[0])
	want := append([]string{"/usr/local/bin/xcat-k8s", "serve"}, args...)
	if !slices.Equal(got, want) {
		t.Errorf("ExecStart words = %q, want %q", got, want)
	}
}

func TestServeFlagsAreAbsoluteAndOnlyTheGivenOnes(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	var o opts
	fs := newFlags("serve-unit", &o)
	if err := fs.Parse([]string{"-o", "inv.ini", "-kubespray-dir", "ks", "-interval", "10s", "-ansible-playbook", "ansible-playbook"}); err != nil {
		t.Fatal(err)
	}
	got := serveFlags(fs)
	for _, w := range []string{
		"-o=" + filepath.Join(dir, "inv.ini"),
		"-kubespray-dir=" + filepath.Join(dir, "ks"),
		"-interval=10s",
		"-ansible-playbook=ansible-playbook",
	} {
		if !slices.Contains(got, w) {
			t.Errorf("serveFlags = %q, want %q (systemd starts serve in /)", got, w)
		}
	}
	for _, a := range got {
		if strings.HasPrefix(a, "-tries=") || strings.HasPrefix(a, "-listen=") {
			t.Errorf("serveFlags = %q: %q was not given, serve keeps its default", got, a)
		}
	}
}

func TestServeFlagsMakeTheRelativeDefaultsAbsolute(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	var o opts
	fs := newFlags("serve-unit", &o)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	got := serveFlags(fs)
	for _, w := range []string{
		"-o=" + filepath.Join(dir, "inventory/xcat/inventory.ini"),
		"-kubespray-dir=" + filepath.Join(dir, "kubespray"),
	} {
		if !slices.Contains(got, w) {
			t.Errorf("serveFlags = %q, want %q: a relative default resolves in / under systemd", got, w)
		}
	}
}
