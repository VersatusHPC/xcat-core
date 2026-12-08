package reserve

import (
	"errors"
	"strconv"
	"sync"
	"testing"
)

func TestReserveIsIdempotentForTheSameOwner(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	r, created, err := s.Reserve("n1", "clusterA", "capx")
	if err != nil || !created || r.Owner != "clusterA" || r.Principal != "capx" || r.Since.IsZero() {
		t.Fatalf("first: %+v created=%v err=%v", r, created, err)
	}
	r2, created, err := s.Reserve("n1", "clusterA", "capx")
	if err != nil || created || !r2.Since.Equal(r.Since) {
		t.Fatalf("second: %+v created=%v err=%v", r2, created, err)
	}
}

func TestReserveRefusesAnotherOwner(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	if _, _, err := s.Reserve("n1", "clusterA", "p"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Reserve("n1", "clusterB", "p"); !errors.Is(err, ErrReservedByOther) {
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
	s.Reserve("n1", "a", "p")
	if ok, err := s.Release("n1", "a"); err != nil || !ok {
		t.Fatalf("release: %v %v", ok, err)
	}
	if ok, err := s.Release("n1", "a"); err != nil || ok {
		t.Fatalf("second release: %v %v", ok, err)
	}
	if r, err := s.Get("n1"); err != nil || r != nil {
		t.Fatalf("get after release: %+v %v", r, err)
	}
	if _, _, err := s.Reserve("n1", "b", "p"); err != nil {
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
			_, _, err := s.Reserve("n1", "owner"+strconv.Itoa(i), "p")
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
	s.Reserve("n2", "b", "p")
	s.Reserve("n1", "a", "p")
	rs, err := s.List()
	if err != nil || len(rs) != 2 || rs[0].Node != "n1" || rs[1].Node != "n2" {
		t.Fatalf("list = %+v, %v", rs, err)
	}
}

func TestNodeNameCannotEscapeTheDirectory(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	for _, n := range []string{"../x", "a/b", "", "."} {
		if _, _, err := s.Reserve(n, "a", "p"); err == nil {
			t.Errorf("reserve %q succeeded", n)
		}
	}
}
