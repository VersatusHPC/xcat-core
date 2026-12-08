package lease

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VersatusHPC/xcat-k8s/lifecycle"
)

// memStore is a Store with the API server's semantics: create fails on an existing name,
// update fails when the resourceVersion is not the current one.
type memStore struct {
	mu        sync.Mutex
	objs      map[string]Lease
	rv        int
	conflicts int // the next n updates fail with ErrConflict, as if another writer won
}

func newMem() *memStore { return &memStore{objs: map[string]Lease{}} }

func (m *memStore) Get(_ context.Context, name string) (*Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.objs[name]
	if !ok {
		return nil, ErrNotFound
	}
	return &l, nil
}

func (m *memStore) Create(_ context.Context, l *Lease) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.objs[l.Name]; ok {
		return ErrExists
	}
	m.rv++
	c := *l
	c.RV = strconv.Itoa(m.rv)
	m.objs[l.Name] = c
	return nil
}

func (m *memStore) Update(_ context.Context, l *Lease) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.objs[l.Name]
	if !ok {
		return ErrNotFound
	}
	if m.conflicts > 0 {
		m.conflicts--
		return ErrConflict
	}
	if cur.RV != l.RV {
		return ErrConflict
	}
	m.rv++
	c := *l
	c.RV = strconv.Itoa(m.rv)
	m.objs[l.Name] = c
	return nil
}

func (m *memStore) Delete(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objs, name)
	return nil
}

func (m *memStore) List(_ context.Context, sel string) ([]Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, v, _ := strings.Cut(sel, "=")
	var out []Lease
	for _, l := range m.objs {
		if l.Labels[k] == v {
			out = append(out, l)
		}
	}
	return out, nil
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func coord(s Store, ck *clock, host, id string) *Coordinator {
	return &Coordinator{Store: s, Host: host, ID: id, TTL: 30 * time.Second, Wait: 2 * time.Second,
		Now: ck.now, Sleep: func(d time.Duration) { ck.t = ck.t.Add(d) }}
}

func TestLockIsExclusiveAcrossManagementNodes(t *testing.T) {
	s, ck := newMem(), &clock{time.Unix(1000, 0)}
	a, b := coord(s, ck, "mn1", "mn1/10"), coord(s, ck, "mn2", "mn2/20")
	unlock, err := a.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Lock(context.Background()); err == nil || !strings.Contains(err.Error(), "mn1/10") {
		t.Fatalf("second lock: err = %v, want held by mn1/10", err)
	}
	unlock()
	unlock2, err := b.Lock(context.Background())
	if err != nil {
		t.Fatalf("lock after unlock: %v", err)
	}
	unlock2()
}

func TestExpiredLockIsTakenOver(t *testing.T) {
	s, ck := newMem(), &clock{time.Unix(1000, 0)}
	a, b := coord(s, ck, "mn1", "mn1/10"), coord(s, ck, "mn2", "mn2/20")
	unlockA, err := a.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ck.t = ck.t.Add(31 * time.Second) // mn1 died holding the lock
	unlockB, err := b.Lock(context.Background())
	if err != nil {
		t.Fatalf("expired lock not taken over: %v", err)
	}
	unlockA() // the old holder comes back; it must not free mn2's lock
	l, _ := s.Get(context.Background(), AdmissionLease)
	if l.Holder != "mn2/20" {
		t.Fatalf("holder = %q after the stale unlock, want mn2/20", l.Holder)
	}
	unlockB()
}

func TestLockRetriesAfterALostRace(t *testing.T) {
	s, ck := newMem(), &clock{time.Unix(1000, 0)}
	a := coord(s, ck, "mn1", "mn1/10")
	u, err := a.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	u() // the lease exists with no holder
	s.conflicts = 1
	b := coord(s, ck, "mn2", "mn2/20")
	u2, err := b.Lock(context.Background())
	if err != nil {
		t.Fatalf("lock after one conflict: %v", err)
	}
	u2()
}

func TestConcurrentLocksAdmitOneHolder(t *testing.T) {
	s := newMem()
	var mu sync.Mutex
	held, max := 0, 0
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := &Coordinator{Store: s, Host: "mn", ID: "mn/" + strconv.Itoa(i), TTL: time.Minute, Wait: 10 * time.Second,
				Now: time.Now, Sleep: func(time.Duration) { time.Sleep(time.Millisecond) }}
			u, err := c.Lock(context.Background())
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			held++
			if held > max {
				max = held
			}
			mu.Unlock()
			time.Sleep(2 * time.Millisecond)
			mu.Lock()
			held--
			mu.Unlock()
			u()
		}(i)
	}
	wg.Wait()
	if max != 1 {
		t.Fatalf("%d holders at once", max)
	}
}

func TestRecordsRoundTrip(t *testing.T) {
	s, ck := newMem(), &clock{time.Unix(1000, 0)}
	c := coord(s, ck, "mn1", "mn1/10")
	ctx := context.Background()
	if err := c.Put(ctx, lifecycle.Record{Node: "w1", Kind: lifecycle.Reboot, Host: "mn1"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Put(ctx, lifecycle.Record{Node: "w1", Kind: lifecycle.PowerOff, Host: "mn1", Parked: true}); err != nil {
		t.Fatalf("put over an existing record: %v", err)
	}
	if err := c.Put(ctx, lifecycle.Record{Node: "w2", Kind: lifecycle.Add, Host: "mn2"}); err != nil {
		t.Fatal(err)
	}
	rs, err := c.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]lifecycle.Record{}
	for _, r := range rs {
		got[r.Node] = r
	}
	if w := got["w1"]; w.Kind != lifecycle.PowerOff || !w.Parked || w.Host != "mn1" || len(rs) != 2 {
		t.Fatalf("records = %+v", rs)
	}
	if err := c.Drop(ctx, "w1"); err != nil {
		t.Fatal(err)
	}
	rs, _ = c.List(ctx)
	if len(rs) != 1 || rs[0].Node != "w2" || rs[0].Host != "mn2" {
		t.Fatalf("after drop: %+v", rs)
	}
}

// fakeKubectl records each call and answers by the first matching rule.
type fakeKubectl struct {
	calls  []string
	stdins []string
	answer func(argv string, n int) ([]byte, error)
}

func (f *fakeKubectl) run(_ context.Context, stdin string, args ...string) ([]byte, error) {
	argv := strings.Join(args, " ")
	f.calls = append(f.calls, argv)
	f.stdins = append(f.stdins, stdin)
	return f.answer(argv, len(f.calls))
}

const leaseJSON = `{"apiVersion":"coordination.k8s.io/v1","kind":"Lease","metadata":{"name":"xcat-k8s-admission","namespace":"xcat-k8s-system","resourceVersion":"77","labels":{"a":"b"}},"spec":{"holderIdentity":"mn1/10","leaseDurationSeconds":30,"renewTime":"2026-12-07T23:00:00.000000Z"}}`

func TestKubectlStoreGetParsesTheLease(t *testing.T) {
	f := &fakeKubectl{answer: func(string, int) ([]byte, error) { return []byte(leaseJSON), nil }}
	l, err := KubectlStore{Run: f.run, Namespace: Namespace}.Get(context.Background(), AdmissionLease)
	if err != nil {
		t.Fatal(err)
	}
	if l.Holder != "mn1/10" || l.RV != "77" || l.Duration != 30 || l.Renew.Unix() != time.Date(2026, 12, 7, 23, 0, 0, 0, time.UTC).Unix() {
		t.Fatalf("lease = %+v", l)
	}
	if f.calls[0] != "-n xcat-k8s-system get lease xcat-k8s-admission -o json" {
		t.Fatalf("call = %q", f.calls[0])
	}
}

func TestKubectlStoreMapsServerErrors(t *testing.T) {
	ctx := context.Background()
	errOf := func(msg string) Kubectl {
		return func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New(msg) }
	}
	if _, err := (KubectlStore{Run: errOf(`ssh: exit status 1: Error from server (NotFound): leases.coordination.k8s.io "x" not found`), Namespace: Namespace}).Get(ctx, "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("get: %v", err)
	}
	if err := (KubectlStore{Run: errOf(`ssh: exit status 1: Error from server (AlreadyExists): error when creating "STDIN": leases.coordination.k8s.io "x" already exists`), Namespace: Namespace}).Create(ctx, &Lease{Name: "x"}); !errors.Is(err, ErrExists) {
		t.Errorf("create: %v", err)
	}
	if err := (KubectlStore{Run: errOf(`ssh: exit status 1: Error from server (Conflict): error when replacing "STDIN": Operation cannot be fulfilled on leases.coordination.k8s.io "x": the object has been modified; please apply your changes to the latest version and try again`), Namespace: Namespace}).Update(ctx, &Lease{Name: "x", RV: "1"}); !errors.Is(err, ErrConflict) {
		t.Errorf("update: %v", err)
	}
}

func TestKubectlStoreUpdateIsACompareAndSwap(t *testing.T) {
	f := &fakeKubectl{answer: func(string, int) ([]byte, error) { return nil, nil }}
	l := &Lease{Name: AdmissionLease, Holder: "mn2/20", RV: "77", Duration: 30, Renew: time.Unix(0, 0)}
	if err := (KubectlStore{Run: f.run, Namespace: Namespace}).Update(context.Background(), l); err != nil {
		t.Fatal(err)
	}
	if f.calls[0] != "-n xcat-k8s-system replace -f -" {
		t.Fatalf("call = %q", f.calls[0])
	}
	var obj struct {
		Metadata struct {
			Name            string `json:"name"`
			ResourceVersion string `json:"resourceVersion"`
		} `json:"metadata"`
		Spec struct {
			Holder string `json:"holderIdentity"`
		} `json:"spec"`
	}
	if err := json.Unmarshal([]byte(f.stdins[0]), &obj); err != nil {
		t.Fatalf("stdin is not JSON: %v\n%s", err, f.stdins[0])
	}
	if obj.Metadata.ResourceVersion != "77" || obj.Spec.Holder != "mn2/20" || obj.Metadata.Name != AdmissionLease {
		t.Fatalf("object = %+v", obj)
	}
}

func TestKubectlStoreCreatesTheNamespaceOnce(t *testing.T) {
	f := &fakeKubectl{answer: func(argv string, n int) ([]byte, error) {
		if n == 1 {
			return nil, errors.New(`ssh: exit status 1: Error from server (NotFound): error when creating "STDIN": namespaces "xcat-k8s-system" not found`)
		}
		return nil, nil
	}}
	if err := (KubectlStore{Run: f.run, Namespace: Namespace}).Create(context.Background(), &Lease{Name: "x"}); err != nil {
		t.Fatal(err)
	}
	want := []string{"-n xcat-k8s-system create -f -", "create namespace xcat-k8s-system", "-n xcat-k8s-system create -f -"}
	if strings.Join(f.calls, "|") != strings.Join(want, "|") {
		t.Fatalf("calls = %q", f.calls)
	}
}
