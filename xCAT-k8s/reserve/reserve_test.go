package reserve

import (
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestReserveIsIdempotentForTheSameOwner(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	r, created, err := s.Reserve("n1", "clusterA", "capx", 0)
	if err != nil || !created || r.Owner != "clusterA" || r.Principal != "capx" || r.Since.IsZero() {
		t.Fatalf("first: %+v created=%v err=%v", r, created, err)
	}
	r2, created, err := s.Reserve("n1", "clusterA", "capx", 0)
	if err != nil || created || !r2.Since.Equal(r.Since) {
		t.Fatalf("second: %+v created=%v err=%v", r2, created, err)
	}
}

func TestReserveRefusesAnotherOwner(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	if _, _, err := s.Reserve("n1", "clusterA", "p", 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Reserve("n1", "clusterB", "p", 0); !errors.Is(err, ErrReservedByOther) {
		t.Fatalf("err = %v", err)
	}
	if _, err := s.Release("n1", "clusterB"); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("release by another owner: err = %v", err)
	}
	r, _ := s.Get("n1")
	if r == nil || r.Owner != "clusterA" {
		t.Fatalf("reservation after a refused release: %+v", r)
	}
}

func TestReleaseIsIdempotent(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	s.Reserve("n1", "a", "p", 0)
	if ok, err := s.Release("n1", "a"); err != nil || !ok {
		t.Fatalf("release: %v %v", ok, err)
	}
	if ok, err := s.Release("n1", "a"); err != nil || ok {
		t.Fatalf("second release: %v %v", ok, err)
	}
	if r, err := s.Get("n1"); err != nil || r != nil {
		t.Fatalf("get after release: %+v %v", r, err)
	}
	if _, _, err := s.Reserve("n1", "b", "p", 0); err != nil {
		t.Fatalf("reserve after release: %v", err)
	}
}

// Two Stores on one directory stand for two processes.
func TestConcurrentReservationsHaveOneWinner(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := &Store{Dir: dir}
			_, _, err := s.Reserve("n1", "owner"+strconv.Itoa(i), "p", 0)
			switch {
			case err == nil:
				mu.Lock()
				wins++
				mu.Unlock()
			case !errors.Is(err, ErrReservedByOther):
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("%d owners won n1", wins)
	}
}

func TestListReturnsEveryReservation(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	s.Reserve("n2", "b", "p", 0)
	s.Reserve("n1", "a", "p", 0)
	rs, err := s.List()
	if err != nil || len(rs) != 2 || rs[0].Node != "n1" || rs[1].Node != "n2" {
		t.Fatalf("list = %+v, %v", rs, err)
	}
}

func TestNodeNameCannotEscapeTheDirectory(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	for _, n := range []string{"../x", "a/b", "", "."} {
		if _, _, err := s.Reserve(n, "a", "p", 0); err == nil {
			t.Errorf("reserve %q succeeded", n)
		}
	}
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time              { return c.t }
func (c *clock) add(d time.Duration)         { c.t = c.t.Add(d) }
func newClock() *clock                       { return &clock{t: time.Date(2026, 12, 8, 6, 0, 0, 0, time.UTC)} }
func newTimed(t *testing.T, c *clock) *Store { return &Store{Dir: t.TempDir(), Now: c.now} }

// A consumer that dies must not hold a node for ever.
func TestExpiredReservationCanBeTakenByAnotherOwner(t *testing.T) {
	c := newClock()
	s := newTimed(t, c)
	r, _, err := s.Reserve("n1", "A", "p", time.Minute)
	if err != nil || r.Expires == nil || !r.Expires.Equal(c.t.Add(time.Minute)) {
		t.Fatalf("reserve: %+v %v", r, err)
	}
	c.add(59 * time.Second)
	if _, _, err := s.Reserve("n1", "B", "p", time.Minute); !errors.Is(err, ErrReservedByOther) {
		t.Fatalf("before expiry: err = %v", err)
	}
	if h, _ := s.Holder("n1"); h != "A" {
		t.Fatalf("holder before expiry = %q", h)
	}
	c.add(2 * time.Second)
	if h, _ := s.Holder("n1"); h != "" {
		t.Fatalf("holder after expiry = %q", h)
	}
	r, created, err := s.Reserve("n1", "B", "p2", time.Minute)
	if err != nil || !created || r.Owner != "B" || r.Principal != "p2" || !r.Since.Equal(c.t) {
		t.Fatalf("after expiry: %+v created=%v err=%v", r, created, err)
	}
}

func TestRenewalExtendsTheLimitAndKeepsSince(t *testing.T) {
	c := newClock()
	s := newTimed(t, c)
	first, _, _ := s.Reserve("n1", "A", "p", time.Minute)
	c.add(50 * time.Second)
	r, created, err := s.Reserve("n1", "A", "p", time.Minute)
	if err != nil || created || !r.Since.Equal(first.Since) || r.Expires == nil || !r.Expires.Equal(c.t.Add(time.Minute)) {
		t.Fatalf("renew: %+v created=%v err=%v", r, created, err)
	}
	c.add(30 * time.Second) // past the first limit, inside the renewed one
	if _, _, err := s.Reserve("n1", "B", "p", 0); !errors.Is(err, ErrReservedByOther) {
		t.Fatalf("renewed reservation was taken: %v", err)
	}
	if got, _ := s.Get("n1"); got.Expires == nil || !got.Expires.Equal(*r.Expires) {
		t.Fatalf("stored: %+v", got)
	}
}

func TestReservationWithoutALimitNeverExpires(t *testing.T) {
	c := newClock()
	s := newTimed(t, c)
	r, _, _ := s.Reserve("n1", "A", "p", 0)
	c.add(1000 * time.Hour)
	if r.Expires != nil || r.Expired(c.t) {
		t.Fatalf("%+v", r)
	}
	if _, _, err := s.Reserve("n1", "B", "p", 0); !errors.Is(err, ErrReservedByOther) {
		t.Fatalf("err = %v", err)
	}
}
