// Package guard keeps plain xCAT commands from changing the power or boot state of a node
// that Kubernetes runs workloads on. It adds rows to the xCAT policy table, which xcatd
// reads for every request: the xcat-k8s identity is allowed, and every other principal,
// root included, is denied the destructive commands on the guarded noderange.
//
// The guard stops a mistake, not an attacker: root can still edit the policy table, run
// a command as the xcat-k8s user, or set XCATBYPASS, which skips xcatd.
package guard

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"strings"

	"github.com/VersatusHPC/xcat-k8s/workflow"
)

// Marker is the policy.comments value of every row the guard owns.
const Marker = "xcat-k8s-guard"

// DeniedCommands change the power or boot state of a node. rinstall runs nodeset and
// rpower inside xcatd, where the policy table is not read again, so it is denied by name.
const DeniedCommands = "rpower,nodeset,rinstall,winstall,rnetboot,rmvm"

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

func (r Rule) same(o Rule) bool {
	return r.Name == o.Name && r.Commands == o.Commands && r.Noderange == o.Noderange &&
		r.Parameters == o.Parameters && r.Rule == o.Rule && r.Comments == o.Comments
}

// Report compares the policy table with the rows the guard wants.
type Report struct {
	Missing []Rule // wanted, not in the table
	Stale   []Rule // guard rows that differ from what is wanted, or are no longer wanted
	Foreign []Rule // rows of somebody else at a priority the guard needs
}

// Installed reports whether every guard row is in place.
func (r Report) Installed() bool {
	return len(r.Missing) == 0 && len(r.Stale) == 0 && len(r.Foreign) == 0
}

// Guard installs and removes the policy rows.
type Guard struct {
	Exec      workflow.Exec
	User      string // the xCAT identity of xcat-k8s
	Noderange string // the nodes under Kubernetes
}

// Rules returns the policy rows for user and noderange, in priority order. xcatd takes the
// first row that matches, lowest priority first; root's stock allow is at priority 1.
//
// An allow row with a noderange removes the nodes it covers from the request and goes on
// to the next row, so a request that mixes guarded and other nodes is still checked.
// Name "*" matches any authenticated principal and never an anonymous peer.
func Rules(user, noderange string) []Rule {
	return []Rule{
		{Priority: "0.101", Name: user, Rule: "allow", Comments: Marker},
		{Priority: "0.102", Name: "*", Commands: "rpower", Noderange: noderange,
			Parameters: `^(-\S+\s+)*(stat|state)$`, Rule: "allow", Comments: Marker},
		{Priority: "0.103", Name: "*", Commands: "nodeset", Noderange: noderange,
			Parameters: `^(-\S+\s+)*stat$`, Rule: "allow", Comments: Marker},
		{Priority: "0.104", Commands: DeniedCommands, Noderange: noderange, Rule: "deny", Comments: Marker},
	}
}

// ParsePolicy parses `tabdump policy`.
func ParsePolicy(data []byte) ([]Rule, error) {
	r := csv.NewReader(bytes.NewReader(data))
	r.Comment = '#'
	r.FieldsPerRecord = -1
	recs, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("parse tabdump policy: %w", err)
	}
	var rs []Rule
	for _, f := range recs {
		for len(f) < 10 {
			f = append(f, "")
		}
		rs = append(rs, Rule{Priority: f[0], Name: f[1], Commands: f[3], Noderange: f[4],
			Parameters: f[5], Rule: f[7], Comments: f[8]})
	}
	return rs, nil
}

func (g Guard) table(ctx context.Context) ([]Rule, error) {
	out, err := g.Exec.Run(ctx, "", "tabdump", "policy")
	if err != nil {
		return nil, fmt.Errorf("tabdump policy: %w", err)
	}
	return ParsePolicy(out)
}

// Status compares the policy table with Rules.
func (g Guard) Status(ctx context.Context) (Report, error) {
	rows, err := g.table(ctx)
	if err != nil {
		return Report{}, err
	}
	return compare(rows, Rules(g.User, g.Noderange)), nil
}

func compare(rows, want []Rule) Report {
	var rep Report
	byPrio := map[string]Rule{}
	for _, r := range rows {
		byPrio[r.Priority] = r
	}
	wanted := map[string]bool{}
	for _, w := range want {
		wanted[w.Priority] = true
		r, ok := byPrio[w.Priority]
		switch {
		case !ok:
			rep.Missing = append(rep.Missing, w)
		case r.Comments != Marker:
			rep.Foreign = append(rep.Foreign, r)
		case !r.same(w):
			rep.Stale = append(rep.Stale, r)
			rep.Missing = append(rep.Missing, w)
		}
	}
	for _, r := range rows {
		if r.Comments == Marker && !wanted[r.Priority] {
			rep.Stale = append(rep.Stale, r)
		}
	}
	return rep
}

// Install writes the missing and stale rows. It refuses when another row holds a needed priority.
func (g Guard) Install(ctx context.Context) (int, error) {
	rep, err := g.Status(ctx)
	if err != nil {
		return 0, err
	}
	if len(rep.Foreign) > 0 {
		var s []string
		for _, r := range rep.Foreign {
			s = append(s, fmt.Sprintf("priority %s (name=%q rule=%q)", r.Priority, r.Name, r.Rule))
		}
		return 0, fmt.Errorf("policy rows that are not the guard's hold its priorities: %s", strings.Join(s, ", "))
	}
	// chtab leaves a column alone when the argument is absent, so a stale row is deleted
	// first; otherwise a column the new row leaves empty keeps its old value.
	for _, r := range rep.Stale {
		if err := g.delete(ctx, r); err != nil {
			return 0, err
		}
	}
	for _, r := range rep.Missing {
		args := []string{"priority=" + r.Priority}
		for _, kv := range [][2]string{{"name", r.Name}, {"commands", r.Commands}, {"noderange", r.Noderange},
			{"parameters", r.Parameters}, {"rule", r.Rule}, {"comments", r.Comments}} {
			if kv[1] != "" {
				args = append(args, "policy."+kv[0]+"="+kv[1])
			}
		}
		if _, err := g.Exec.Run(ctx, "", "chtab", args...); err != nil {
			return 0, fmt.Errorf("chtab policy %s: %w", r.Priority, err)
		}
	}
	return len(rep.Missing), nil
}

func (g Guard) delete(ctx context.Context, r Rule) error {
	if _, err := g.Exec.Run(ctx, "", "chtab", "-d", "priority="+r.Priority, "policy"); err != nil {
		return fmt.Errorf("chtab -d policy %s: %w", r.Priority, err)
	}
	return nil
}

// Uninstall deletes every row that carries Marker.
func (g Guard) Uninstall(ctx context.Context) (int, error) {
	rows, err := g.table(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range rows {
		if r.Comments == Marker {
			if err := g.delete(ctx, r); err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}

// SetupClientScript creates an xCAT client certificate for a user.
const SetupClientScript = "/opt/xcat/share/xcat/scripts/setup-local-client.sh"

// EnsureIdentity creates the local user and its xCAT client certificate when they are
// missing. xcatclient reads the certificate from the home directory of the calling uid,
// so the identity needs a user of its own; the CN of the certificate is the policy name.
func EnsureIdentity(ctx context.Context, ex workflow.Exec, user, home string, exists func(string) bool) error {
	if _, err := ex.Run(ctx, "", "id", "-u", user); err != nil {
		if _, err := ex.Run(ctx, "", "useradd", "-r", "-M", "-d", home, "-s", "/sbin/nologin", user); err != nil {
			return fmt.Errorf("useradd %s: %w", user, err)
		}
	}
	if exists(home + "/.xcat/client-cred.pem") {
		return nil
	}
	if _, err := ex.Run(ctx, "", "mkdir", "-p", home); err != nil {
		return err
	}
	if _, err := ex.Run(ctx, "", SetupClientScript, "-f", user, home); err != nil {
		return fmt.Errorf("%s %s: %w", SetupClientScript, user, err)
	}
	return nil
}
