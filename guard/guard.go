// Package guard keeps plain xCAT commands from changing the power or boot state of a node
// that Kubernetes runs workloads on. It adds rows to the xCAT policy table, which xcatd
// reads for every request: the xcat-k8s identity is allowed, and every other principal,
// root included, is denied the destructive commands on the guarded noderange.
package guard

import (
	"context"
	"errors"

	"github.com/VersatusHPC/xcat-k8s/workflow"
)

// Marker is the policy.comments value of every row the guard owns.
const Marker = "xcat-k8s-guard"

// Rule is one row of the xCAT policy table.
type Rule struct {
	Priority   string
	Name       string
	Commands   string
	Noderange  string
	Parameters string
	Rule       string
	Comments   string
}

// Report compares the policy table with the rows the guard wants.
type Report struct {
	Missing []Rule // wanted, not in the table
	Stale   []Rule // guard rows that differ from what is wanted
	Foreign []Rule // rows of somebody else at a priority the guard needs
}

// Installed reports whether every guard row is in place.
func (r Report) Installed() bool { return false }

// Guard installs and removes the policy rows.
type Guard struct {
	Exec      workflow.Exec
	User      string // the xCAT identity of xcat-k8s
	Noderange string // the nodes under Kubernetes
}

// Rules returns the policy rows for user and noderange, in priority order.
func Rules(user, noderange string) []Rule { return nil }

// ParsePolicy parses `tabdump policy`.
func ParsePolicy(data []byte) ([]Rule, error) { return nil, errors.New("not implemented") }

// Status compares the policy table with Rules.
func (g Guard) Status(ctx context.Context) (Report, error) {
	return Report{}, errors.New("not implemented")
}

// Install writes the missing and stale rows. It refuses when another row holds a needed priority.
func (g Guard) Install(ctx context.Context) (int, error) { return 0, errors.New("not implemented") }

// Uninstall deletes every row that carries Marker.
func (g Guard) Uninstall(ctx context.Context) (int, error) { return 0, errors.New("not implemented") }
