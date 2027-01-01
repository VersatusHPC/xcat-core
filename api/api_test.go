package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VersatusHPC/xcat-k8s/infra"
	"github.com/VersatusHPC/xcat-k8s/reserve"
)

// fakeProvider records each call with the principal and idempotency key it saw.
type fakeProvider struct {
	mu    sync.Mutex
	calls []string
	err   error
}

func (f *fakeProvider) rec(ctx context.Context, s string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s+" principal="+infra.Principal(ctx)+" key="+infra.IdempotencyKey(ctx))
	return f.err
}

func (f *fakeProvider) ListNodes(ctx context.Context, fl infra.Filter) ([]infra.Node, error) {
	err := f.rec(ctx, "list groups="+strings.Join(fl.Groups, ",")+" available="+map[bool]string{true: "y", false: "n"}[fl.Available])
	return []infra.Node{{ID: "n1", Groups: []string{"compute"}, Arch: "x86_64"}}, err
}
func (f *fakeProvider) GetNode(ctx context.Context, id string) (infra.Node, error) {
	return infra.Node{ID: id}, f.rec(ctx, "get "+id)
}
func (f *fakeProvider) Reserve(ctx context.Context, id, owner string, ttl time.Duration) (reserve.Reservation, error) {
	return reserve.Reservation{Node: id, Owner: owner, Principal: infra.Principal(ctx)}, f.rec(ctx, "reserve "+id+" "+owner+" ttl="+ttl.String())
}
func (f *fakeProvider) Remove(ctx context.Context, id, owner string) (infra.Operation, error) {
	return infra.Operation{ID: "op-3", Node: id, Kind: "remove", Owner: owner, State: infra.Pending}, f.rec(ctx, "remove "+id+" "+owner)
}
func (f *fakeProvider) Add(ctx context.Context, id, image, owner string) (infra.Operation, error) {
	return infra.Operation{ID: "op-4", Node: id, Kind: "add", Image: image, Owner: owner, State: infra.Pending},
		f.rec(ctx, "add "+id+" "+image+" "+owner)
}
func (f *fakeProvider) Resume(ctx context.Context, id, owner string) (infra.Operation, error) {
	return infra.Operation{ID: "op-5", Node: id, Kind: "resume", Owner: owner, State: infra.Pending}, f.rec(ctx, "resume "+id+" "+owner)
}
func (f *fakeProvider) Release(ctx context.Context, id, owner string) error {
	return f.rec(ctx, "release "+id+" "+owner)
}
func (f *fakeProvider) Provision(ctx context.Context, id, image, owner string) (infra.Operation, error) {
	return infra.Operation{ID: "op-1", Node: id, Kind: "provision", Image: image, Owner: owner, State: infra.Pending},
		f.rec(ctx, "provision "+id+" "+image+" "+owner)
}
func (f *fakeProvider) ProvisionWithBootstrap(ctx context.Context, id, image, owner string, b []byte) (infra.Operation, error) {
	return infra.Operation{ID: "op-6", Node: id, Kind: "provision", Image: image, Owner: owner, State: infra.Pending},
		f.rec(ctx, "provision "+id+" "+image+" "+owner+" bootstrap="+string(b))
}
func (f *fakeProvider) GetStatus(ctx context.Context, id string) (infra.NodeStatus, error) {
	return infra.NodeStatus{ID: id, Power: "on"}, f.rec(ctx, "status "+id)
}
func (f *fakeProvider) SetPower(ctx context.Context, id string, s infra.PowerState, owner string) (infra.Operation, error) {
	return infra.Operation{ID: "op-2", Node: id, Kind: "power-" + string(s), Owner: owner, State: infra.Pending},
		f.rec(ctx, "power "+id+" "+string(s)+" "+owner)
}
func (f *fakeProvider) GetOperation(ctx context.Context, id string) (infra.Operation, error) {
	return infra.Operation{ID: id, State: infra.Succeeded}, f.rec(ctx, "op "+id)
}
func (f *fakeProvider) BootstrapState(ctx context.Context, id string) (infra.BootstrapStatus, error) {
	return infra.BootstrapStatus{Node: id, State: infra.BootstrapRunning}, f.rec(ctx, "bootstrap "+id)
}
func (f *fakeProvider) ListOperations(ctx context.Context, node string) ([]infra.Operation, error) {
	return []infra.Operation{{ID: "op-1", Node: node}}, f.rec(ctx, "ops "+node)
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) lines() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(s.b.String()), "\n") {
		if l == "" {
			continue
		}
		m := map[string]any{}
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			panic(err)
		}
		out = append(out, m)
	}
	return out
}

func setup(t *testing.T) (*fakeProvider, *Client, *syncBuf, *httptest.Server) {
	t.Helper()
	p := &fakeProvider{}
	audit := &syncBuf{}
	s := &Server{Provider: p, Tokens: map[string]string{"s3cret": "capx-a"}, Audit: audit,
		Now: func() time.Time { return time.Unix(1700000000, 0) }}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return p, &Client{BaseURL: ts.URL, Token: "s3cret", HTTP: ts.Client()}, audit, ts
}

func TestRequestsWithoutAValidTokenAreRefused(t *testing.T) {
	p, _, audit, ts := setup(t)
	for _, tok := range []string{"", "wrong", "s3cretx"} {
		req, _ := http.NewRequest("GET", ts.URL+"/v1/nodes", nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var body struct{ Error infra.Error }
		json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if resp.StatusCode != 401 || body.Error.Reason != infra.ReasonUnauthorized {
			t.Errorf("token %q: %d %+v", tok, resp.StatusCode, body)
		}
	}
	if len(p.calls) != 0 {
		t.Fatalf("provider called: %v", p.calls)
	}
	if n := len(audit.lines()); n != 3 {
		t.Fatalf("%d audit lines for 3 refused requests", n)
	}
}

func TestClientRoundTripsThroughTheServer(t *testing.T) {
	p, c, _, _ := setup(t)
	ctx := context.Background()
	ns, err := c.ListNodes(ctx, infra.Filter{Groups: []string{"compute", "gpu"}, Available: true})
	if err != nil || len(ns) != 1 || ns[0].ID != "n1" || ns[0].Arch != "x86_64" {
		t.Fatalf("list: %+v %v", ns, err)
	}
	r, err := c.Reserve(ctx, "n1", "clusterA", 0)
	if err != nil || r.Owner != "clusterA" || r.Principal != "capx-a" {
		t.Fatalf("reserve: %+v %v", r, err)
	}
	op, err := c.Provision(ctx, "n1", "rocky9-k8s", "clusterA")
	if err != nil || op.ID != "op-1" || op.Image != "rocky9-k8s" {
		t.Fatalf("provision: %+v %v", op, err)
	}
	op, err = c.SetPower(ctx, "n1", infra.PowerReboot, "clusterA")
	if err != nil || op.Kind != "power-reboot" {
		t.Fatalf("power: %+v %v", op, err)
	}
	if _, err := c.SetPower(ctx, "n1", infra.PowerCut, "clusterA"); err != nil {
		t.Fatalf("power cut: %v", err)
	}
	if op, err = c.GetOperation(ctx, "op-1"); err != nil || op.State != infra.Succeeded {
		t.Fatalf("operation: %+v %v", op, err)
	}
	if st, err := c.GetStatus(ctx, "n1"); err != nil || st.Power != "on" {
		t.Fatalf("status: %+v %v", st, err)
	}
	if err := c.Release(ctx, "n1", "clusterA"); err != nil {
		t.Fatal(err)
	}
	if ops, err := c.ListOperations(ctx, "n1"); err != nil || len(ops) != 1 {
		t.Fatalf("operations: %+v %v", ops, err)
	}
	want := []string{
		"list groups=compute,gpu available=y principal=capx-a",
		"reserve n1 clusterA ttl=0s principal=capx-a",
		"provision n1 rocky9-k8s clusterA principal=capx-a",
		"power n1 reboot clusterA principal=capx-a",
		"power n1 cut clusterA principal=capx-a",
		"op op-1 principal=capx-a",
		"status n1 principal=capx-a",
		"release n1 clusterA principal=capx-a",
		"ops n1 principal=capx-a",
	}
	for i, w := range want {
		if i >= len(p.calls) || !strings.HasPrefix(p.calls[i], w) {
			t.Fatalf("calls = %q\nwant prefixes %q", p.calls, want)
		}
	}
}

func TestErrorsKeepTheirReasonAcrossTheWire(t *testing.T) {
	cases := []struct {
		err    error
		status int
		reason string
	}{
		{infra.Errorf(infra.ReasonNotFound, "n9", "no such node"), 404, infra.ReasonNotFound},
		{infra.Errorf(infra.ReasonReservedByOther, "n1", "held by clusterB"), 409, infra.ReasonReservedByOther},
		{infra.Errorf(infra.ReasonBusy, "n1", "operation op-3 is running"), 409, infra.ReasonBusy},
		{infra.Errorf(infra.ReasonNotReserved, "n1", "reserve it first"), 403, infra.ReasonNotReserved},
		{infra.Errorf(infra.ReasonInvalid, "n1", "bad state"), 400, infra.ReasonInvalid},
		{infra.Errorf(infra.ReasonUnsafe, "cp1", "control plane"), 409, infra.ReasonUnsafe},
		{errors.New("lsdef: exit status 1"), 500, infra.ReasonInternal},
	}
	for _, c := range cases {
		p, cl, _, ts := setup(t)
		p.err = c.err
		_, err := cl.Reserve(context.Background(), "n1", "A", 0)
		var e *infra.Error
		if !errors.As(err, &e) || e.Reason != c.reason {
			t.Errorf("%v: client err = %v, want reason %s", c.err, err, c.reason)
		}
		req, _ := http.NewRequest("PUT", ts.URL+"/v1/nodes/n1/reservation", strings.NewReader(`{"owner":"A"}`))
		req.Header.Set("Authorization", "Bearer s3cret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.status {
			t.Errorf("%v: status %d, want %d", c.err, resp.StatusCode, c.status)
		}
	}
}

func TestOperationRequestsAnswer202AndPassTheIdempotencyKey(t *testing.T) {
	p, _, _, ts := setup(t)
	req, _ := http.NewRequest("POST", ts.URL+"/v1/nodes/n1/power", strings.NewReader(`{"owner":"A","state":"off"}`))
	req.Header.Set("Authorization", "Bearer s3cret")
	req.Header.Set("Idempotency-Key", "k-77")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var op infra.Operation
	json.NewDecoder(resp.Body).Decode(&op)
	resp.Body.Close()
	if resp.StatusCode != 202 || op.ID != "op-2" || resp.Header.Get("Location") != "/v1/operations/op-2" {
		t.Fatalf("status %d op %+v location %q", resp.StatusCode, op, resp.Header.Get("Location"))
	}
	if !strings.Contains(p.calls[0], "key=k-77") {
		t.Fatalf("calls = %v", p.calls)
	}
}

func TestBadRequestsAreRefusedBeforeTheProvider(t *testing.T) {
	p, _, _, ts := setup(t)
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/v1/nodes/n1/power", `{"owner":"A","state":"explode"}`},
		{"POST", "/v1/nodes/n1/power", `{"owner":"A"`},
		{"POST", "/v1/nodes/n1/provision", `{"owner":"A"}`},
		{"PUT", "/v1/nodes/n1/reservation", `{}`},
		{"PUT", "/v1/nodes/n1/reservation", `{"owner":"A","ttlSeconds":-5}`},
		{"POST", "/v1/nodes/n1/remove", `{}`},
		{"POST", "/v1/nodes/n1/add", `{}`},
		{"POST", "/v1/nodes/n1/resume", `{}`},
	} {
		req, _ := http.NewRequest(c.method, ts.URL+c.path, strings.NewReader(c.body))
		req.Header.Set("Authorization", "Bearer s3cret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var body struct{ Error infra.Error }
		json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if resp.StatusCode != 400 || body.Error.Reason != infra.ReasonInvalid {
			t.Errorf("%s %s %s: %d %+v", c.method, c.path, c.body, resp.StatusCode, body)
		}
	}
	if len(p.calls) != 0 {
		t.Fatalf("provider called: %v", p.calls)
	}
}

func TestMutatingRequestsAreAudited(t *testing.T) {
	p, c, audit, _ := setup(t)
	ctx := context.Background()
	c.ListNodes(ctx, infra.Filter{})
	c.Reserve(ctx, "n1", "clusterA", 0)
	c.Provision(ctx, "n1", "img", "clusterA")
	p.err = infra.Errorf(infra.ReasonReservedByOther, "n2", "held")
	c.Reserve(ctx, "n2", "clusterA", 0)
	ls := audit.lines()
	if len(ls) != 3 {
		t.Fatalf("audit = %v (reads are not audited)", ls)
	}
	want := []map[string]any{
		{"principal": "capx-a", "method": "PUT", "node": "n1", "owner": "clusterA", "status": float64(200)},
		{"principal": "capx-a", "method": "POST", "node": "n1", "owner": "clusterA", "status": float64(202), "operation": "op-1"},
		{"principal": "capx-a", "method": "PUT", "node": "n2", "status": float64(409), "reason": infra.ReasonReservedByOther},
	}
	for i, w := range want {
		for k, v := range w {
			if ls[i][k] != v {
				t.Errorf("audit[%d][%s] = %v, want %v (line %v)", i, k, ls[i][k], v, ls[i])
			}
		}
		if ls[i]["time"] == nil {
			t.Errorf("audit[%d] has no time", i)
		}
	}
}

func TestLoadTokensSkipsCommentsAndRefusesAWorldReadableFile(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "tokens")
	os.WriteFile(f, []byte("# token principal\nabc capx-a\n\ndef  capx-b\n"), 0o600)
	m, err := LoadTokens(f)
	if err != nil || len(m) != 2 || m["abc"] != "capx-a" || m["def"] != "capx-b" {
		t.Fatalf("tokens = %v, %v", m, err)
	}
	os.Chmod(f, 0o644)
	if _, err := LoadTokens(f); err == nil {
		t.Fatal("a world-readable token file was accepted")
	}
}

// A controller renews its reservation with a time limit, and drives the worker
// lifecycle (remove, add, resume) as asynchronous operations.
func TestReservationLimitAndLifecycleOperationsRoundTrip(t *testing.T) {
	p, c, _, ts := setup(t)
	ctx := context.Background()
	if _, err := c.Reserve(ctx, "n1", "A", 90*time.Second); err != nil {
		t.Fatal(err)
	}
	if op, err := c.Remove(ctx, "n1", "A"); err != nil || op.ID != "op-3" || op.Kind != "remove" {
		t.Fatalf("remove: %+v %v", op, err)
	}
	if op, err := c.Add(ctx, "n1", "rocky9-k8s", "A"); err != nil || op.ID != "op-4" || op.Image != "rocky9-k8s" {
		t.Fatalf("add: %+v %v", op, err)
	}
	if op, err := c.Resume(ctx, "n1", "A"); err != nil || op.ID != "op-5" {
		t.Fatalf("resume: %+v %v", op, err)
	}
	want := []string{"reserve n1 A ttl=1m30s ", "remove n1 A ", "add n1 rocky9-k8s A ", "resume n1 A "}
	for i, w := range want {
		if i >= len(p.calls) || !strings.HasPrefix(p.calls[i], w) {
			t.Fatalf("calls = %q\nwant prefixes %q", p.calls, want)
		}
	}
	for _, path := range []string{"remove", "add", "resume"} {
		req, _ := http.NewRequest("POST", ts.URL+"/v1/nodes/n1/"+path, strings.NewReader(`{"owner":"A"}`))
		req.Header.Set("Authorization", "Bearer s3cret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 202 || !strings.HasPrefix(resp.Header.Get("Location"), "/v1/operations/op-") {
			t.Errorf("%s: status %d location %q", path, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
}

// Bootstrap data travels in the provision request; a request without it stays a plain
// provision.
func TestProvisionCarriesBootstrapData(t *testing.T) {
	p, c, audit, _ := setup(t)
	ctx := context.Background()
	if op, err := c.ProvisionWithBootstrap(ctx, "n1", "img", "A", []byte("#cloud-config\nruncmd: [k]\n")); err != nil || op.ID != "op-6" {
		t.Fatalf("provision: %+v %v", op, err)
	}
	if _, err := c.Provision(ctx, "n1", "img", "A"); err != nil {
		t.Fatal(err)
	}
	if len(p.calls) != 2 || !strings.HasPrefix(p.calls[0], "provision n1 img A bootstrap=#cloud-config\nruncmd: [k]\n principal=") ||
		strings.Contains(p.calls[1], "bootstrap=") {
		t.Fatalf("calls = %q", p.calls)
	}
	for _, l := range audit.lines() {
		if strings.Contains(fmt.Sprint(l), "cloud-config") {
			t.Fatalf("bootstrap data in the audit log: %v", l)
		}
	}
}

// capx reads the bootstrap state of its node after a restart of the service.
func TestBootstrapStateRoundTrips(t *testing.T) {
	p, c, audit, _ := setup(t)
	st, err := c.BootstrapState(context.Background(), "n1")
	if err != nil || st != (infra.BootstrapStatus{Node: "n1", State: infra.BootstrapRunning}) {
		t.Fatalf("state %+v err %v", st, err)
	}
	if len(p.calls) != 1 || p.calls[0] != "bootstrap n1 principal=capx-a key=" {
		t.Fatalf("calls %v", p.calls)
	}
	if l := audit.lines(); len(l) != 0 {
		t.Fatalf("a read was audited: %v", l)
	}
}
