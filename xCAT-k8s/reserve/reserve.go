// Package reserve records which owner holds each xCAT node. xCAT has no reservation of
// its own. One file per node under Dir; a flock on Dir/.lock serialises every change, so
// two callers in one process or in two processes cannot both win a node.
package reserve

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Errors that callers test with errors.Is.
var (
	ErrReservedByOther = errors.New("node is reserved by another owner")
	ErrNotOwner        = errors.New("the caller does not hold the reservation")
)

// Reservation is one held node.
type Reservation struct {
	Node      string    `json:"node"`
	Owner     string    `json:"owner"`
	Principal string    `json:"principal"`
	Since     time.Time `json:"since"`
	// Expires is nil for a reservation without a time limit. An expired reservation
	// still names its owner, but another owner can take the node.
	Expires *time.Time `json:"expires,omitempty"`
}

// Expired reports whether r has a time limit that has passed at now.
func (r Reservation) Expired(now time.Time) bool {
	return r.Expires != nil && !now.Before(*r.Expires)
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Store keeps reservations under Dir. Dir must be on a local filesystem: the shared
// /opt/xcat-ci-shared NFS re-export refuses flock.
type Store struct {
	Dir string
	Now func() time.Time
}

var nodeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func (s *Store) path(node string) (string, error) {
	if !nodeName.MatchString(node) {
		return "", fmt.Errorf("invalid node name %q", node)
	}
	return filepath.Join(s.Dir, node+".json"), nil
}

// locked runs fn under an exclusive flock. Each call opens its own descriptor, so the
// lock also excludes other goroutines of this process.
func (s *Store) locked(fn func() error) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(s.Dir, ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock %s: %w", s.Dir, err)
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return fn()
}

func read(p string) (*Reservation, error) {
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Reservation
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	return &r, nil
}

// Reserve gives node to owner for ttl, or without a time limit when ttl is 0. A second
// call by the same owner renews the time limit and returns created=false.
func (s *Store) Reserve(node, owner, principal string, ttl time.Duration) (Reservation, bool, error) {
	p, err := s.path(node)
	if err != nil {
		return Reservation{}, false, err
	}
	if strings.TrimSpace(owner) == "" {
		return Reservation{}, false, errors.New("empty owner")
	}
	var res Reservation
	created := false
	err = s.locked(func() error {
		cur, err := read(p)
		if err != nil {
			return err
		}
		now := s.now()
		switch {
		case cur == nil, cur.Owner != owner && cur.Expired(now):
			res = Reservation{Node: node, Owner: owner, Principal: principal, Since: now}
			created = true
		case cur.Owner != owner:
			res = *cur
			return fmt.Errorf("%w: %s holds %s since %s", ErrReservedByOther, cur.Owner, node, cur.Since.Format(time.RFC3339))
		default:
			res = *cur // renewal: keep Since and Principal
		}
		res.Expires = nil
		if ttl > 0 {
			e := now.Add(ttl)
			res.Expires = &e
		}
		b, _ := json.Marshal(res)
		tmp := p + ".tmp"
		if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
			return err
		}
		return os.Rename(tmp, p)
	})
	if err != nil && !errors.Is(err, ErrReservedByOther) {
		created = false
	}
	return res, created, err
}

// Release frees node. Releasing a free node succeeds with released=false.
func (s *Store) Release(node, owner string) (bool, error) {
	p, err := s.path(node)
	if err != nil {
		return false, err
	}
	released := false
	err = s.locked(func() error {
		cur, err := read(p)
		if err != nil || cur == nil {
			return err
		}
		if cur.Owner != owner {
			return fmt.Errorf("%w: %s holds %s", ErrNotOwner, cur.Owner, node)
		}
		if err := os.Remove(p); err != nil {
			return err
		}
		released = true
		return nil
	})
	return released, err
}

// Get returns the reservation of node, or nil.
func (s *Store) Get(node string) (*Reservation, error) {
	p, err := s.path(node)
	if err != nil {
		return nil, err
	}
	return read(p)
}

// List returns every reservation, sorted by node.
func (s *Store) List() ([]Reservation, error) {
	files, err := filepath.Glob(filepath.Join(s.Dir, "*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var rs []Reservation
	for _, f := range files {
		r, err := read(f)
		if err != nil {
			return nil, err
		}
		if r != nil {
			rs = append(rs, *r)
		}
	}
	return rs, nil
}

// Holder returns the owner of an unexpired reservation of node, or "".
func (s *Store) Holder(node string) (string, error) {
	r, err := s.Get(node)
	if r == nil || err != nil || r.Expired(s.now()) {
		return "", err
	}
	return r.Owner, nil
}
