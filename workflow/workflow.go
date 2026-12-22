// Package workflow drives the Phase 1 steps: provision, wait, deploy, validate.
// Every step uses an existing command: nodeset and rpower, ssh, ansible-playbook, kubectl.
package workflow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/VersatusHPC/xcat-k8s/health"
	"github.com/VersatusHPC/xcat-k8s/xcat"
)

// Exec runs a command in dir and returns its standard output.
type Exec interface {
	Run(ctx context.Context, dir, name string, args ...string) ([]byte, error)
}

// LocalExec runs commands on the local host. Stream sends standard output to Out
// instead of returning it, for long commands such as ansible-playbook.
type LocalExec struct {
	Stream bool
	Out    io.Writer
	User   string // run as this local user; xcatclient takes its certificate from that user's home
}

// Run runs name with args in dir. A failure reads "<name>: <status>: <stderr>"; callers do
// not add the name again.
func (l LocalExec) Run(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if l.User != "" {
		cred, err := credential(l.User)
		if err != nil {
			return nil, err
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
	}
	var stderr bytes.Buffer
	if l.Stream {
		out := l.Out
		if out == nil {
			out = os.Stdout
		}
		cmd.Stdout, cmd.Stderr = out, out
		return nil, cmd.Run()
	}
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		err = fmt.Errorf("%s: %v: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return b, err
}

func credential(name string) (*syscall.Credential, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return nil, err
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return nil, err
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return nil, err
	}
	return &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}, nil
}

// Driver runs the workflow steps through Exec.
type Driver struct {
	Exec         Exec
	XcatExec     Exec // runs nodeset and rpower as the xcat-k8s identity; nil uses Exec
	Sleep        func(time.Duration)
	Interval     time.Duration
	KubesprayDir string
	Ansible      string
	Tags         string // limits a Kubespray run to these tags; empty runs every task
	Limit        string // limits a Kubespray run to these hosts (ansible --limit); empty runs all
	AnsibleExec  Exec   // runs ansible-playbook, e.g. with its output on the terminal; nil uses Exec
	// MaxClockOffset is the largest clock error, as chronyd estimates it, that Validate
	// accepts on a node; 0 means 1 s.
	MaxClockOffset time.Duration
}

// Provision installs each node with its own osimage (the provmethod attribute), then
// boots them (on when off, reset when on) so they network-boot into the installer.
func (d *Driver) Provision(ctx context.Context, nodes []xcat.Node) error {
	byImage := map[string][]string{}
	var all []string
	for _, n := range nodes {
		if n.OSImage == "" {
			return fmt.Errorf("%s has no provmethod (osimage); cannot provision it", n.Name)
		}
		byImage[n.OSImage] = append(byImage[n.OSImage], n.Name)
		all = append(all, n.Name)
	}
	images := make([]string, 0, len(byImage))
	for img := range byImage {
		images = append(images, img)
	}
	sort.Strings(images)
	for _, img := range images {
		names := byImage[img]
		sort.Strings(names)
		if _, err := d.xcatExec().Run(ctx, "", "nodeset", strings.Join(names, ","), "osimage="+img); err != nil {
			return err
		}
	}
	sort.Strings(all)
	if _, err := d.xcatExec().Run(ctx, "", "rpower", strings.Join(all, ","), "boot"); err != nil {
		return err
	}
	return nil
}

func (d *Driver) xcatExec() Exec {
	if d.XcatExec != nil {
		return d.XcatExec
	}
	return d.Exec
}

// WaitReachable probes each node with ssh until all answer, for at most tries rounds.
func (d *Driver) WaitReachable(ctx context.Context, names []string, tries int) error {
	sleep := d.Sleep
	if sleep == nil {
		sleep = time.Sleep
	}
	interval := d.Interval
	if interval == 0 {
		interval = 30 * time.Second
	}
	pending := append([]string(nil), names...)
	for round := 1; ; round++ {
		var still []string
		for _, n := range pending {
			if _, err := d.Exec.Run(ctx, "", "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5",
				"-o", "StrictHostKeyChecking=no", n, "true"); err != nil {
				still = append(still, n)
			}
		}
		if len(still) == 0 {
			return nil
		}
		if round >= tries {
			return fmt.Errorf("not reachable after %d rounds: %s", tries, strings.Join(still, ","))
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		pending = still
		sleep(interval)
	}
}

// Kubespray runs one Kubespray playbook from the Kubespray checkout, which holds ansible.cfg.
// A re-run after a failure resumes: the Kubespray roles converge on the declared state.
// One exception: when a run stops after the first control plane initialises and before the
// network plugin installs, cluster.yml waits for the other control planes to become Ready,
// which needs the network plugin. The client,network tags must run first; Deploy does that.
func (d *Driver) Kubespray(ctx context.Context, inv, playbook string) error {
	args := []string{"-i", inv, "-b", playbook}
	if d.Tags != "" {
		args = append(args, "--tags", d.Tags)
	}
	if d.Limit != "" {
		args = append(args, "--limit", d.Limit)
	}
	ex := d.AnsibleExec
	if ex == nil {
		ex = d.Exec
	}
	if _, err := ex.Run(ctx, d.KubesprayDir, d.Ansible, args...); err != nil {
		return fmt.Errorf("kubespray %s: %w", playbook, err)
	}
	return nil
}

// Deploy runs a Kubespray playbook on the cluster whose first control plane is cp.
// A full cluster.yml run first asks cp for its nodes. When a node waits for the network
// plugin, an earlier run stopped after kubeadm init: Deploy then runs the client,network
// tags on the registered nodes before the full playbook (see Kubespray). No answer means
// no cluster yet.
func (d *Driver) Deploy(ctx context.Context, inv, playbook, cp string) error {
	if d.Tags == "" && playbook == "cluster.yml" && cp != "" {
		// admin.conf exists from kubeadm init; root's kubeconfig comes later in the run.
		out, err := d.Exec.Run(ctx, "", "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", cp,
			"kubectl", "--kubeconfig", "/etc/kubernetes/admin.conf", "get", "nodes", "-o", "json")
		if waits, registered := health.WaitsForNetwork(out); err == nil && waits {
			// calico waits for its pod on each node; a node that never joined has none.
			net := *d
			net.Tags = "client,network"
			net.Limit = strings.Join(registered, ",")
			if err := net.Kubespray(ctx, inv, playbook); err != nil {
				return fmt.Errorf("network plugin first (tags client,network): %w", err)
			}
		}
	}
	return d.Kubespray(ctx, inv, playbook)
}

// Validate reads the node list on the control-plane node cp and fails unless every expected
// node is Ready and its chronyd is synchronised within MaxClockOffset.
func (d *Driver) Validate(ctx context.Context, cp string, expected []string) error {
	out, err := d.Exec.Run(ctx, "", "ssh", "-o", "BatchMode=yes", cp, "kubectl", "get", "nodes", "-o", "json")
	if err != nil {
		return fmt.Errorf("kubectl on %s: %w", cp, err)
	}
	if err := health.Check(expected, out); err != nil {
		return errors.Join(errors.New("cluster not healthy"), err)
	}
	// etcd and the kube-vip Lease compare times between nodes.
	max := d.MaxClockOffset
	if max == 0 {
		max = time.Second
	}
	var errs []error
	for _, n := range expected {
		out, err := d.Exec.Run(ctx, "", "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", n, "chronyc", "-c", "tracking")
		if err != nil {
			errs = append(errs, fmt.Errorf("chronyc on %s: %w", n, err))
			continue
		}
		if err := health.Clock(n, out, max); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return errors.Join(append([]error{errors.New("cluster clocks not synchronised")}, errs...)...)
	}
	return nil
}

// XcatPath returns path with root/bin and root/sbin appended when they are missing.
// root is $XCATROOT, or /opt/xcat when empty.
func XcatPath(path, root string) string {
	if root == "" {
		root = "/opt/xcat"
	}
	var parts []string
	if path != "" {
		parts = strings.Split(path, ":")
	}
	for _, d := range []string{root + "/bin", root + "/sbin"} {
		if !slices.Contains(parts, d) {
			parts = append(parts, d)
		}
	}
	return strings.Join(parts, ":")
}
