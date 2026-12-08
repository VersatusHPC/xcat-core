// Package reserve records which owner holds each xCAT node. xCAT has no reservation of
// its own. One file per node under Dir; a flock on Dir/.lock serialises every change, so
// two callers in one process or in two processes cannot both win a node.
package reserve

import (
	"errors"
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
}

// Store keeps reservations under Dir. Dir must be on a local filesystem.
type Store struct {
	Dir string
	Now func() time.Time
}

// Reserve gives node to owner. A second call by the same owner succeeds and returns the
// existing reservation with created=false.
func (s *Store) Reserve(node, owner, principal string) (Reservation, bool, error) {
	return Reservation{}, false, errors.New("not implemented")
}

// Release frees node. Releasing a free node succeeds with released=false.
func (s *Store) Release(node, owner string) (bool, error) {
	return false, errors.New("not implemented")
}

// Get returns the reservation of node, or nil.
func (s *Store) Get(node string) (*Reservation, error) { return nil, errors.New("not implemented") }

// List returns every reservation.
func (s *Store) List() ([]Reservation, error) { return nil, errors.New("not implemented") }
