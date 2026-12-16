// Package lifecycle wraps destructive xCAT node operations in Kubernetes maintenance:
// it cordons and drains a node before nodeset or rpower, and rejoins and uncordons it after.
// A journal per node records each finished step, so an interrupted operation resumes, and
// it is also the lock that keeps two operations off one node.
package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/VersatusHPC/xcat-k8s/health"
	"github.com/VersatusHPC/xcat-k8s/workflow"
	"github.com/VersatusHPC/xcat-k8s/xcat"
)

// Kind is one xCAT operation that changes a node's state.
type Kind string

// The operations from the Phase 2 table in xcat-internal #462.
const (
	Reboot      Kind = "reboot"
	Reprovision Kind = "reprovision"
	PowerOff    Kind = "poweroff"
	PowerOn     Kind = "poweron"
	Add         Kind = "add"
	Remove      Kind = "remove"
	Fence       Kind = "fence"
)

// Errors that the caller can test with errors.Is.
var (
	ErrUnsafe      = errors.New("the node is not ready for maintenance")
	ErrBusy        = errors.New("another operation is running on this node")
	ErrInterrupted = errors.New("an earlier operation on this node was interrupted")
	ErrConflict    = errors.New("another node is in maintenance")
	ErrReserved    = errors.New("the node is reserved by another owner")
)

// The step names of each operation. "park" ends an operation that leaves the node out of
// service; poweron or reprovision continues it.
var plans = map[Kind][]string{
	Reboot:      {"check", "cordon", "drain", "reset", "wait-ready", "uncordon"},
	Reprovision: {"check", "cordon", "drain", "delete", "nodeset", "boot", "wait-ssh", "join", "wait-ready", "uncordon"},
	PowerOff:    {"check", "cordon", "drain", "off", "park"},
	PowerOn:     {"on", "wait-ready", "untaint", "uncordon"},
	Add:         {"check-new", "nodeset", "boot", "wait-ssh", "join", "wait-ready", "uncordon"},
	Remove:      {"check", "cordon", "drain", "delete", "kubeadm-reset", "off"},
	Fence:       {"record", "cordon", "off", "taint", "park"},
}

// A control plane runs an etcd member, so its reboot first checks that the other members
// keep a quorum, and ends only when its own member is healthy again. etcd-leader moves the
// leadership away first, so no election waits for the timeout. os-reboot shuts the OS
// down: after a reset the peers hold dead connections to the member, and the other
// apiservers answer slowly for seconds. Other operations on a control plane need an etcd
// member change and stay out of scope.
var controlPlaneReboot = []string{"check", "etcd-quorum", "cordon", "drain", "etcd-leader", "os-reboot", "wait-ready", "wait-etcd", "uncordon"}

// osReboot schedules the reboot. systemd-run returns before the shutdown starts, so a
// failed ssh means no reboot is coming and a reset is safe.
var osReboot = []string{"systemd-run", "--on-active=2", "systemctl", "reboot"}

// etcdctl.sh is the Kubespray wrapper of etcdctl with the admin certificate of the host.
const etcdctl = "/usr/local/bin/etcdctl.sh"

var (
	etcdHealthCmd = []string{etcdctl, "endpoint", "health", "--cluster", "-w", "json"}
	etcdStatusCmd = []string{etcdctl, "endpoint", "status", "--cluster", "-w", "json"}
)

// A parked node is already drained or fenced. Its pods may be stuck on a dead kubelet,
// so a drain would only time out.
var parkedReprovision = []string{"delete", "nodeset", "boot", "wait-ssh", "join", "wait-ready", "uncordon"}

// After one of these steps the node no longer runs its workload, so a failure cannot roll back.
var destructive = map[string]bool{"delete": true, "nodeset": true, "boot": true, "reset": true, "os-reboot": true, "off": true, "on": true}

const (
	outOfService = "node.kubernetes.io/out-of-service"
	maintenance  = "xcat-k8s/maintenance"
)

// registerTainted makes the kubelet create the node object with the maintenance taint.
// A rejoined node object is new and carries no cordon, so without the taint the scheduler
// uses the node before wait-ready has run. The flag replaces any kubelet_custom_flags of the
// inventory for this one host.
var registerTainted = `{"kubelet_custom_flags":["--register-with-taints=` + maintenance + `=true:NoSchedule"]}`

// Journal is the state of one operation on one node, kept in <StateDir>/ops/<node>.json.
type Journal struct {
	Kind    Kind      `json:"kind"`
	Node    string    `json:"node"`
	Steps   []string  `json:"steps"`
	Next    int       `json:"next"`
	PID     int       `json:"pid"`
	Force   bool      `json:"force"`
	BootID  string    `json:"boot_id,omitempty"`
	Image   string    `json:"image,omitempty"`
	Parked  bool      `json:"parked"`
	Started time.Time `json:"started"`
}

// Record says that a node is in maintenance, where every management node can read it.
type Record struct {
	Node   string
	Kind   Kind
	Host   string // the management node that runs the operation
	Parked bool
}

// Coordinator holds the admission lock and the maintenance records outside this host, so
// that two management nodes cannot admit conflicting operations.
type Coordinator interface {
	Lock(ctx context.Context) (unlock func(), err error)
	List(ctx context.Context) ([]Record, error)
	Put(ctx context.Context, r Record) error
	Drop(ctx context.Context, node string) error
}

// Options change how one operation runs.
type Options struct {
	Force bool   // continue past a Kubernetes check that fails (emergency override)
	Image string // reprovision and add: install this osimage instead of the node's provmethod
	Owner string // the owner of the node's reservation, if it has one
}

// Manager runs lifecycle operations from the management node.
type Manager struct {
	Exec           workflow.Exec
	XcatExec       workflow.Exec // runs nodeset and rpower as the xcat-k8s identity; nil uses Exec
	AnsibleExec    workflow.Exec // runs ansible-playbook; nil uses Exec
	Nodes          xcat.Client
	CPGroup        string
	WorkerGroup    string
	HybridGroup    string // xCAT group of the nodes that also run slurmd; "" = none
	StateDir       string
	KubesprayDir   string
	Ansible        string
	Inventory      string
	WriteInventory func(ctx context.Context) error
	DrainTimeout   time.Duration
	Tries          int
	Interval       time.Duration
	Sleep          func(time.Duration)
	MaxActive      int
	PID            int
	Alive          func(pid int) bool
	Log            io.Writer
	Coord          Coordinator                       // nil keeps the lock and the records on this host only
	Host           string                            // name of this management node in Coord records
	ReservedBy     func(node string) (string, error) // owner of the node's reservation; nil or "" is free
	OnStep         func(node, step string)           // called before each step

	cps    []string
	target xcat.Node
}

// Run starts operation kind on node.
func (m *Manager) Run(ctx context.Context, kind Kind, node string, o Options) error {
	if _, ok := plans[kind]; !ok {
		return fmt.Errorf("unknown operation %q", kind)
	}
	if err := m.load(ctx, kind, node); err != nil {
		return err
	}
	if m.ReservedBy != nil {
		owner, err := m.ReservedBy(node)
		if err != nil {
			return err
		}
		if owner != "" && owner != o.Owner {
			return fmt.Errorf("%w: %s holds %s; give -owner %s", ErrReserved, owner, node, owner)
		}
	}
	j, err := m.admit(kind, node, o.Force)
	if err != nil {
		return err
	}
	if o.Image != "" {
		j.Image = o.Image
		if err := m.save(j); err != nil {
			return err
		}
	}
	return m.execute(ctx, j)
}

// Resume continues an interrupted operation on node from its first unfinished step.
func (m *Manager) Resume(ctx context.Context, node string) error {
	// The journal holds the kind; Run admits only a reboot on a control plane.
	if err := m.load(ctx, Reboot, node); err != nil {
		return err
	}
	unlock, err := m.lock()
	if err != nil {
		return err
	}
	j, err := m.readJournal(node)
	if err == nil {
		switch {
		case j.Parked:
			err = fmt.Errorf("%s is parked by %s; run poweron or reprovision", node, j.Kind)
		case m.alive(j.PID):
			err = fmt.Errorf("%w: %s by pid %d", ErrBusy, j.Kind, j.PID)
		default:
			j.PID = m.PID
			err = m.save(j)
		}
	}
	unlock()
	if err != nil {
		return err
	}
	m.logf("%s: resume %s at step %s", node, j.Kind, j.Steps[j.Next])
	return m.execute(ctx, j)
}

// Abort drops an interrupted operation that has not reached a destructive step, and uncordons the node.
func (m *Manager) Abort(ctx context.Context, node string) error {
	// The journal holds the kind; Run admits only a reboot on a control plane.
	if err := m.load(ctx, Reboot, node); err != nil {
		return err
	}
	j, err := m.readJournal(node)
	if err != nil {
		return err
	}
	if m.alive(j.PID) && !j.Parked {
		return fmt.Errorf("%w: %s by pid %d", ErrBusy, j.Kind, j.PID)
	}
	if s := passedDestructive(j); s != "" {
		return fmt.Errorf("%s %s already ran step %s; run xcat-k8s resume %s (or poweron for a parked node)", j.Kind, node, s, node)
	}
	if i := index(j.Steps, "cordon"); i >= 0 && i < j.Next {
		if _, err := m.kubectl(ctx, "uncordon", node); err != nil {
			return fmt.Errorf("uncordon %s: %w", node, err)
		}
	}
	m.logf("%s: aborted %s before step %s", node, j.Kind, j.Steps[j.Next])
	return m.remove(node)
}

// List returns every journal in the state directory.
func (m *Manager) List() ([]Journal, error) {
	files, err := filepath.Glob(filepath.Join(m.opsDir(), "*.json"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var js []Journal
	for _, f := range files {
		j, err := m.readJournal(strings.TrimSuffix(filepath.Base(f), ".json"))
		if err != nil {
			return nil, err
		}
		js = append(js, *j)
	}
	return js, nil
}

// load reads the control planes and the target node from xCAT. The target must be a worker,
// or a control plane for a reboot. A target control plane is left out of m.cps: kubectl and
// etcdctl run on the others while it reboots.
func (m *Manager) load(ctx context.Context, kind Kind, node string) error {
	ns, err := m.Nodes.ListNodes(ctx, m.CPGroup+","+m.WorkerGroup+","+node)
	if err != nil {
		return err
	}
	m.cps, m.target = nil, xcat.Node{}
	found := false
	for _, n := range ns {
		if n.Name == node {
			m.target, found = n, true
		}
		if n.Name != node && n.InGroup(m.CPGroup) {
			m.cps = append(m.cps, n.Name)
		}
	}
	switch {
	case !found:
		return fmt.Errorf("%s is not an xCAT node", node)
	case m.target.InGroup(m.CPGroup) && kind != Reboot:
		return fmt.Errorf("%s is a control-plane node (group %s); only reboot is in scope for it", node, m.CPGroup)
	case m.target.InGroup(m.CPGroup) && m.target.IP == "":
		return fmt.Errorf("%s has no ip in xCAT; its etcd member cannot be found", node)
	case !m.target.InGroup(m.CPGroup) && !m.target.InGroup(m.WorkerGroup):
		return fmt.Errorf("%s is not in xCAT group %s; add it with: chdef %s -p groups=%s", node, m.WorkerGroup, node, m.WorkerGroup)
	case len(m.cps) == 0:
		return fmt.Errorf("no control-plane node in xCAT group %s", m.CPGroup)
	}
	return nil
}

// admit creates the journal for a new operation, or takes over a parked one, under the
// admission lock. It refuses a node with a live or interrupted operation, and any node
// while MaxActive other nodes are in maintenance.
func (m *Manager) admit(kind Kind, node string, force bool) (*Journal, error) {
	unlock, err := m.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	all, err := m.List()
	if err != nil {
		return nil, err
	}
	var busy []string
	var records []Record
	if m.Coord != nil {
		if records, err = m.Coord.List(context.Background()); err != nil {
			return nil, fmt.Errorf("read maintenance records: %w", err)
		}
	}
	for _, r := range records {
		if r.Host == m.Host {
			continue // this host's journals below are the authority for its own records
		}
		if r.Node == node {
			state := "running"
			if r.Parked {
				state = "parked"
			}
			return nil, fmt.Errorf("%w: %s is in maintenance (%s, %s) by management node %s; run xcat-k8s there",
				ErrBusy, node, r.Kind, state, r.Host)
		}
		if !r.Parked {
			busy = append(busy, r.Node+" ("+string(r.Kind)+" on "+r.Host+")")
		}
	}
	for _, o := range all {
		if o.Node == node {
			if o.Parked && (kind == PowerOn || kind == Reprovision) {
				steps := plans[kind]
				if kind == Reprovision {
					steps = parkedReprovision
				}
				steps = m.withSlurm(kind, steps)
				j := &Journal{Kind: kind, Node: node, Steps: steps, PID: m.PID, Force: force,
					BootID: o.BootID, Started: time.Now().UTC()}
				m.logf("%s: %s takes over from the parked %s", node, kind, o.Kind)
				return j, m.record(j)
			}
			switch {
			case o.Parked:
				return nil, fmt.Errorf("%w: %s is parked by %s; run poweron or reprovision", ErrBusy, node, o.Kind)
			case m.alive(o.PID):
				return nil, fmt.Errorf("%w: %s by pid %d at step %s", ErrBusy, o.Kind, o.PID, o.Steps[o.Next])
			default:
				return nil, fmt.Errorf("%w: %s stopped at step %s; run xcat-k8s resume %s, or abort %s before a destructive step",
					ErrInterrupted, o.Kind, o.Steps[o.Next], node, node)
			}
		}
		if !o.Parked {
			busy = append(busy, o.Node+" ("+string(o.Kind)+")")
		}
	}
	max := m.MaxActive
	if max < 1 {
		max = 1
	}
	if len(busy) >= max {
		return nil, fmt.Errorf("%w: %s; at most %d at a time", ErrConflict, strings.Join(busy, ", "), max)
	}
	steps := plans[kind]
	if m.target.InGroup(m.CPGroup) {
		steps = controlPlaneReboot
	}
	j := &Journal{Kind: kind, Node: node, Steps: m.withSlurm(kind, steps), PID: m.PID, Force: force, Started: time.Now().UTC()}
	return j, m.record(j)
}

// withSlurm adds the Slurm steps for a hybrid node: slurm-drain before the cordon, and
// slurm-resume after the uncordon. A fence does not wait for Slurm: the node is dead.
func (m *Manager) withSlurm(kind Kind, steps []string) []string {
	if m.HybridGroup == "" || !m.target.InGroup(m.HybridGroup) {
		return steps
	}
	var out []string
	for _, s := range steps {
		if s == "cordon" && kind != Fence {
			out = append(out, "slurm-drain")
		}
		out = append(out, s)
		if s == "uncordon" {
			out = append(out, "slurm-resume")
		}
	}
	return out
}

// record saves a new journal and publishes it to the coordinator. A journal that cannot
// be published is removed, so that no operation runs unseen by other management nodes.
func (m *Manager) record(j *Journal) error {
	if err := m.save(j); err != nil {
		return err
	}
	if m.Coord == nil {
		return nil
	}
	if err := m.Coord.Put(context.Background(), Record{Node: j.Node, Kind: j.Kind, Host: m.Host, Parked: j.Parked}); err != nil {
		os.Remove(m.path(j.Node))
		return fmt.Errorf("publish maintenance record: %w", err)
	}
	return nil
}

// execute runs the remaining steps of j. A failure before any destructive step rolls back:
// the node is uncordoned and the journal removed. A later failure, or a cancel, keeps the
// journal so that resume continues from the failed step.
func (m *Manager) execute(ctx context.Context, j *Journal) error {
	m.logf("%s: %s %s", j.Node, j.Kind, strings.Join(j.Steps[j.Next:], ","))
	for j.Next < len(j.Steps) {
		step := j.Steps[j.Next]
		if step == "park" {
			j.Parked = true
			j.Next++
			m.logf("%s: parked (cordoned, out of service); continue with poweron or reprovision", j.Node)
			return m.record(j)
		}
		m.logf("%s: step %s", j.Node, step)
		if m.OnStep != nil {
			m.OnStep(j.Node, step)
		}
		err := m.step(ctx, j, step)
		if err != nil {
			if ctx.Err() == nil && passedDestructive(j) == "" && !destructive[step] {
				m.rollback(j)
				return fmt.Errorf("%s %s refused at step %s: %w", j.Kind, j.Node, step, err)
			}
			if serr := m.save(j); serr != nil {
				err = errors.Join(err, serr)
			}
			return fmt.Errorf("%s %s stopped at step %s: %w; the node stays cordoned; run xcat-k8s resume %s",
				j.Kind, j.Node, step, err, j.Node)
		}
		j.Next++
		if err := m.save(j); err != nil {
			return err
		}
	}
	m.logf("%s: %s done", j.Node, j.Kind)
	return m.remove(j.Node)
}

func (m *Manager) rollback(j *Journal) {
	if i := index(j.Steps, "slurm-drain"); i >= 0 && i <= j.Next {
		if err := m.slurmUpdate(context.Background(), j.Node, "resume", ""); err != nil {
			m.logf("%s: rollback: Slurm resume failed: %v", j.Node, err)
		}
	}
	if i := index(j.Steps, "cordon"); i >= 0 && i < j.Next {
		if _, err := m.kubectl(context.Background(), "uncordon", j.Node); err != nil {
			m.logf("%s: rollback: uncordon failed: %v", j.Node, err)
		}
	}
	if err := m.remove(j.Node); err != nil {
		m.logf("%s: rollback: %v", j.Node, err)
	}
	m.logf("%s: rolled back; nothing destructive ran", j.Node)
}

func (m *Manager) step(ctx context.Context, j *Journal, step string) error {
	n := j.Node
	switch step {
	case "check":
		st, err := m.getNode(ctx, n)
		if err == nil && !st.Ready {
			err = fmt.Errorf("%s is not Ready, so a drain cannot finish; use fence for a failed node", n)
		}
		if err != nil {
			if j.Force {
				m.logf("%s: override: %v", n, err)
				return nil
			}
			return fmt.Errorf("%w: Kubernetes cannot confirm it: %v", ErrUnsafe, err)
		}
		j.BootID = st.BootID
	case "check-new":
		st, err := m.getNode(ctx, n)
		switch {
		case err == nil:
			return fmt.Errorf("%s is already a Kubernetes node (Ready=%v); use reprovision", n, st.Ready)
		case strings.Contains(err.Error(), "NotFound"):
		case j.Force:
			m.logf("%s: override: %v", n, err)
		default:
			return fmt.Errorf("%w: Kubernetes cannot confirm it: %v", ErrUnsafe, err)
		}
	case "record":
		if st, err := m.getNode(ctx, n); err == nil {
			j.BootID = st.BootID
		}
	case "cordon":
		_, err := m.kubectl(ctx, step, n)
		return err
	case "uncordon":
		if _, err := m.kubectl(ctx, "uncordon", n); err != nil {
			return err
		}
		_, err := m.kubectl(ctx, "taint", "nodes", n, maintenance+":NoSchedule-")
		if err != nil && !strings.Contains(err.Error(), "not found") {
			return err
		}
	case "drain":
		_, err := m.kubectl(ctx, "drain", n, "--ignore-daemonsets", "--delete-emptydir-data",
			fmt.Sprintf("--timeout=%ds", int(m.DrainTimeout.Seconds())))
		if err != nil {
			if j.Force {
				m.logf("%s: override: drain failed: %v", n, err)
				return nil
			}
			return fmt.Errorf("%w: Kubernetes cannot confirm it: drain: %v", ErrUnsafe, err)
		}
	case "delete":
		_, err := m.kubectl(ctx, "delete", "node", n, "--ignore-not-found")
		return err
	case "taint":
		_, err := m.kubectl(ctx, "taint", "nodes", n, outOfService+"=nodeshutdown:NoExecute", "--overwrite")
		return err
	case "untaint":
		_, err := m.kubectl(ctx, "taint", "nodes", n, outOfService+":NoExecute-")
		if err != nil && !strings.Contains(err.Error(), "not found") {
			return err
		}
	case "nodeset":
		img := m.target.OSImage
		if j.Image != "" {
			img = j.Image
		}
		if img == "" {
			return fmt.Errorf("%s has no provmethod (osimage)", n)
		}
		_, err := m.xcatExec().Run(ctx, "", "nodeset", n, "osimage="+img)
		return err
	case "boot", "reset", "off", "on":
		_, err := m.xcatExec().Run(ctx, "", "rpower", n, step)
		return err
	case "os-reboot":
		argv := append([]string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=10", n}, osReboot...)
		if _, err := m.Exec.Run(ctx, "", "ssh", argv...); err != nil {
			m.logf("%s: OS reboot not scheduled (%v); rpower reset", n, err)
			_, err = m.xcatExec().Run(ctx, "", "rpower", n, "reset")
			return err
		}
	case "kubeadm-reset":
		// The node may already be broken; this step only cleans up what it can.
		if _, err := m.Exec.Run(ctx, "", "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", n, "kubeadm", "reset", "-f"); err != nil {
			m.logf("%s: kubeadm reset failed, continuing: %v", n, err)
		}
	case "wait-ssh":
		d := &workflow.Driver{Exec: m.Exec, Interval: m.Interval, Sleep: func(time.Duration) { m.sleep(ctx) }}
		return d.WaitReachable(ctx, []string{n}, m.Tries)
	case "join":
		return m.join(ctx, n)
	case "wait-ready":
		return m.waitReady(ctx, j)
	case "etcd-quorum":
		// Not overridden by Force: a reboot without a quorum stops the API of every node.
		out, err := m.etcdHealth(ctx)
		if err == nil {
			err = etcdQuorum(out, m.target.IP)
		}
		if err != nil {
			return fmt.Errorf("%w: etcd: %v", ErrUnsafe, err)
		}
	case "etcd-leader":
		if err := m.moveEtcdLeader(ctx); err != nil {
			return fmt.Errorf("%w: etcd: %v", ErrUnsafe, err)
		}
	case "wait-etcd":
		return m.waitEtcd(ctx, n)
	case "slurm-drain":
		return m.slurmDrain(ctx, j)
	case "slurm-resume":
		return m.slurmResume(ctx, n)
	default:
		return fmt.Errorf("unknown step %q", step)
	}
	return nil
}

// join adds the node to the cluster with Kubespray. scale.yml with --limit needs the facts
// of every host, so facts.yml runs first without a limit.
func (m *Manager) join(ctx context.Context, n string) error {
	if m.WriteInventory != nil {
		if err := m.WriteInventory(ctx); err != nil {
			return err
		}
	}
	ex := m.AnsibleExec
	if ex == nil {
		ex = m.Exec
	}
	if _, err := ex.Run(ctx, m.KubesprayDir, m.Ansible, "-i", m.Inventory, "-b", "playbooks/facts.yml"); err != nil {
		return fmt.Errorf("kubespray facts: %w", err)
	}
	if _, err := ex.Run(ctx, m.KubesprayDir, m.Ansible, "-i", m.Inventory, "-b", "scale.yml", "--limit", n, "-e", registerTainted); err != nil {
		return fmt.Errorf("kubespray scale: %w", err)
	}
	return nil
}

// waitReady polls until the node is Ready on a boot other than the one recorded before the
// operation. Right after a reset the node still reports Ready on the old boot.
func (m *Manager) waitReady(ctx context.Context, j *Journal) error {
	tries := m.Tries
	if tries < 1 {
		tries = 1
	}
	var last string
	for i := 1; ; i++ {
		st, err := m.getNode(ctx, j.Node)
		switch {
		case err != nil:
			last = err.Error()
		case st.Ready && (j.BootID == "" || st.BootID != j.BootID):
			m.logf("%s: Ready on boot %s", j.Node, st.BootID)
			return nil
		default:
			last = fmt.Sprintf("Ready=%v boot=%s", st.Ready, st.BootID)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if i >= tries {
			return fmt.Errorf("%s not Ready on a new boot after %d polls (last: %s)", j.Node, tries, last)
		}
		m.sleep(ctx)
	}
}

// etcdHealth reads the health of every etcd member.
func (m *Manager) etcdHealth(ctx context.Context) ([]byte, error) {
	return m.etcdJSON(ctx, etcdHealthCmd)
}

// etcdJSON runs etcdctl on the first control plane that gives a JSON answer. etcdctl exits
// 1 when a member is down and still prints the list.
func (m *Manager) etcdJSON(ctx context.Context, cmd []string) ([]byte, error) {
	var lastErr error
	for _, cp := range m.cps {
		argv := append([]string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=10", cp}, cmd...)
		out, err := m.Exec.Run(ctx, "", "ssh", argv...)
		var list []json.RawMessage
		if json.Unmarshal(out, &list) == nil {
			return out, nil
		}
		if err == nil {
			err = fmt.Errorf("no JSON from %s: %q", cp, out)
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("no other control plane to ask")
	}
	return nil, lastErr
}

// etcdQuorum returns nil when the etcd members other than the one at targetIP are
// healthy enough to keep a quorum without it. data is the output of
// etcdctl endpoint health --cluster -w json.
func etcdQuorum(data []byte, targetIP string) error {
	ms, err := parseEtcdHealth(data)
	if err != nil {
		return err
	}
	if _, ok := ms[targetIP]; !ok {
		return fmt.Errorf("no etcd member at %s", targetIP)
	}
	healthy := 0
	var down []string
	for ip, h := range ms {
		switch {
		case ip == targetIP:
		case h:
			healthy++
		default:
			down = append(down, ip)
		}
	}
	need := len(ms)/2 + 1
	if healthy < need {
		sort.Strings(down)
		return fmt.Errorf("%d of %d members would stay healthy, a quorum needs %d (down: %s)",
			healthy, len(ms), need, strings.Join(down, ", "))
	}
	return nil
}

// parseEtcdHealth maps the IP of each member endpoint to its health.
func parseEtcdHealth(data []byte) (map[string]bool, error) {
	var list []struct {
		Endpoint string `json:"endpoint"`
		Health   bool   `json:"health"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("etcd health: %v", err)
	}
	if len(list) == 0 {
		return nil, errors.New("etcd health lists no member")
	}
	ms := map[string]bool{}
	for _, e := range list {
		ms[endpointHost(e.Endpoint)] = e.Health
	}
	return ms, nil
}

// moveEtcdLeader hands etcd leadership from the target to another member, when the target
// leads. move-leader must go to the leader's own endpoint.
func (m *Manager) moveEtcdLeader(ctx context.Context) error {
	out, err := m.etcdJSON(ctx, etcdStatusCmd)
	if err != nil {
		return err
	}
	lead, members, err := etcdLeader(out)
	if err != nil || lead != m.target.IP {
		return err
	}
	var others []string
	for ip := range members {
		if ip != lead {
			others = append(others, ip)
		}
	}
	if len(others) == 0 {
		return errors.New("no other member to take the leadership")
	}
	sort.Strings(others)
	to := others[0]
	ep := "https://" + net.JoinHostPort(lead, "2379")
	m.logf("%s: etcd leader; moving leadership to %s (%s)", m.target.Name, to, members[to])
	if _, err := m.etcdJSON(ctx, []string{etcdctl, "--endpoints", ep, "move-leader", members[to]}); err != nil {
		m.logf("%s: move-leader: %v", m.target.Name, err)
	}
	if out, err = m.etcdJSON(ctx, etcdStatusCmd); err != nil {
		return err
	}
	if lead, _, err = etcdLeader(out); err != nil {
		return err
	}
	if lead == m.target.IP {
		return fmt.Errorf("the leader is still %s after move-leader", lead)
	}
	m.logf("%s: etcd leader is %s", m.target.Name, lead)
	return nil
}

// etcdLeader returns the IP of the leader and the hex member ID of each member IP. data is
// the output of etcdctl endpoint status --cluster -w json.
func etcdLeader(data []byte) (string, map[string]string, error) {
	var list []struct {
		Endpoint string
		Status   struct {
			Header struct {
				MemberID uint64 `json:"member_id"`
			} `json:"header"`
			Leader uint64 `json:"leader"`
		}
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return "", nil, fmt.Errorf("etcd status: %v", err)
	}
	members := map[string]string{}
	lead := ""
	for _, e := range list {
		ip := endpointHost(e.Endpoint)
		members[ip] = strconv.FormatUint(e.Status.Header.MemberID, 16)
		if e.Status.Header.MemberID == e.Status.Leader {
			lead = ip
		}
	}
	if len(list) == 0 || lead == "" {
		return "", nil, fmt.Errorf("etcd status names no leader among %d members", len(list))
	}
	return lead, members, nil
}

func endpointHost(ep string) string {
	host := strings.TrimPrefix(strings.TrimPrefix(ep, "https://"), "http://")
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return host
}

// waitEtcd polls until the etcd member of node is healthy again.
func (m *Manager) waitEtcd(ctx context.Context, n string) error {
	tries := m.tries()
	var last string
	for i := 1; ; i++ {
		out, err := m.etcdHealth(ctx)
		var ms map[string]bool
		if err == nil {
			ms, err = parseEtcdHealth(out)
		}
		switch {
		case err != nil:
			last = err.Error()
		case ms[m.target.IP]:
			m.logf("%s: etcd member %s healthy", n, m.target.IP)
			return nil
		default:
			last = "member " + m.target.IP + " not healthy"
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if i >= tries {
			return fmt.Errorf("etcd member of %s not healthy after %d polls (last: %s)", n, tries, last)
		}
		m.sleep(ctx)
	}
}

func (m *Manager) getNode(ctx context.Context, n string) (health.NodeState, error) {
	out, err := m.kubectl(ctx, "get", "node", n, "-o", "json")
	if err != nil {
		return health.NodeState{}, err
	}
	return health.Node(out)
}

// kubectl runs kubectl on a control-plane node. It tries the next control plane only when
// the API cannot be reached, never after kubectl itself has answered.
func (m *Manager) kubectl(ctx context.Context, args ...string) ([]byte, error) {
	return m.kubectlArgv(ctx, append([]string{"kubectl"}, quoteAll(args)...))
}

// kubectlArgv runs the already quoted remote command on the first reachable control plane.
func (m *Manager) kubectlArgv(ctx context.Context, remote []string) ([]byte, error) {
	var lastErr error
	for i, cp := range m.cps {
		argv := append([]string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=10", cp}, remote...)
		out, err := m.Exec.Run(ctx, "", "ssh", argv...)
		if err == nil || !unreachable(err) || ctx.Err() != nil {
			if i > 0 {
				// Keep the control plane that answered first for the next calls.
				m.cps[0], m.cps[i] = m.cps[i], m.cps[0]
			}
			return out, err
		}
		lastErr = err
	}
	return nil, lastErr
}

// KubectlStdin runs kubectl on a control plane like kubectl, with stdin as its standard
// input. ssh runs the remote command through a shell, so the data goes in a quoted printf.
func (m *Manager) KubectlStdin(ctx context.Context, stdin string, args ...string) ([]byte, error) {
	if len(m.cps) == 0 {
		if err := m.loadControlPlanes(ctx); err != nil {
			return nil, err
		}
	}
	if stdin == "" {
		return m.kubectl(ctx, args...)
	}
	pipe := []string{"printf", "%s", shellQuote(stdin), "|", "kubectl"}
	return m.kubectlArgv(ctx, append(pipe, quoteAll(args)...))
}

func quoteAll(args []string) []string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = shellQuote(a)
	}
	return q
}

// loadControlPlanes reads the control-plane nodes when no target node was loaded.
func (m *Manager) loadControlPlanes(ctx context.Context) error {
	ns, err := m.Nodes.ListNodes(ctx, m.CPGroup)
	if err != nil {
		return err
	}
	for _, n := range ns {
		if n.InGroup(m.CPGroup) {
			m.cps = append(m.cps, n.Name)
		}
	}
	if len(m.cps) == 0 {
		return fmt.Errorf("no control-plane node in xCAT group %s", m.CPGroup)
	}
	return nil
}

// unreachable reports whether kubectl did not reach the API. LocalExec prefixes every
// failure with "ssh: ", so that prefix says nothing; ssh itself exits 255.
func unreachable(err error) bool {
	s := err.Error()
	for _, p := range []string{"ssh: connect to host", "exit status 255", "connection to the server", "connection refused", "Unable to connect", "No route to host"} {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

var safeArg = regexp.MustCompile(`^[A-Za-z0-9_./:=,@%+-]+$`)

func shellQuote(s string) string {
	if safeArg.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func passedDestructive(j *Journal) string {
	for _, s := range j.Steps[:j.Next] {
		if destructive[s] {
			return s
		}
	}
	return ""
}

func index(l []string, s string) int {
	for i, x := range l {
		if x == s {
			return i
		}
	}
	return -1
}

// sleep waits one poll interval, or less when ctx ends.
func (m *Manager) sleep(ctx context.Context) {
	if m.Sleep != nil {
		m.Sleep(m.Interval)
		return
	}
	t := time.NewTimer(m.Interval)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

func (m *Manager) xcatExec() workflow.Exec {
	if m.XcatExec != nil {
		return m.XcatExec
	}
	return m.Exec
}

func (m *Manager) alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if m.Alive != nil {
		return m.Alive(pid)
	}
	return ProcessAlive(pid)
}

// ProcessAlive reports whether pid is a running xcat-k8s process. A recycled pid that runs
// another program does not count.
func ProcessAlive(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	return err == nil && strings.Contains(string(b), "xcat-k8s")
}

func (m *Manager) logf(format string, a ...any) {
	if m.Log != nil {
		fmt.Fprintf(m.Log, time.Now().UTC().Format("15:04:05Z ")+format+"\n", a...)
	}
}

func (m *Manager) opsDir() string { return filepath.Join(m.StateDir, "ops") }

func (m *Manager) path(node string) string { return filepath.Join(m.opsDir(), node+".json") }

func (m *Manager) readJournal(node string) (*Journal, error) {
	b, err := os.ReadFile(m.path(node))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no operation recorded for %s", node)
	}
	if err != nil {
		return nil, err
	}
	var j Journal
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, fmt.Errorf("%s: %w", m.path(node), err)
	}
	if j.Next > len(j.Steps) {
		return nil, fmt.Errorf("%s: step %d of %d", m.path(node), j.Next, len(j.Steps))
	}
	return &j, nil
}

// save replaces the journal with rename, so a crash leaves the old or the new copy.
func (m *Manager) save(j *Journal) error {
	if err := os.MkdirAll(m.opsDir(), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.path(j.Node) + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, m.path(j.Node))
}

func (m *Manager) remove(node string) error {
	err := os.Remove(m.path(node))
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if err == nil && m.Coord != nil {
		if derr := m.Coord.Drop(context.Background(), node); derr != nil {
			return fmt.Errorf("drop maintenance record of %s: %w", node, derr)
		}
	}
	return err
}

// lock takes the admission lock with mkdir, which is atomic on every filesystem. A lock
// whose owner is gone is removed.
func (m *Manager) lock() (func(), error) {
	if m.Coord != nil {
		return m.Coord.Lock(context.Background())
	}
	if err := os.MkdirAll(m.StateDir, 0o755); err != nil {
		return nil, err
	}
	dir := filepath.Join(m.StateDir, "admit.lock.d")
	owner := filepath.Join(dir, "pid")
	for i := 0; ; i++ {
		err := os.Mkdir(dir, 0o755)
		if err == nil {
			os.WriteFile(owner, []byte(strconv.Itoa(m.PID)), 0o644)
			return func() { os.RemoveAll(dir) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if b, rerr := os.ReadFile(owner); rerr == nil {
			if pid, _ := strconv.Atoi(strings.TrimSpace(string(b))); !m.alive(pid) {
				os.RemoveAll(dir)
				continue
			}
		}
		if i >= 100 {
			return nil, fmt.Errorf("admission lock %s is held", dir)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// slurmUpdate runs scontrol update on the node, on this host (the Slurm controller).
func (m *Manager) slurmUpdate(ctx context.Context, n, state, reason string) error {
	args := []string{"update", "nodename=" + n, "state=" + state}
	if reason != "" {
		args = append(args, "reason="+reason)
	}
	_, err := m.Exec.Run(ctx, "", "scontrol", args...)
	return err
}

// slurmState returns the State= value of the node, and whether Slurm knows the node.
func (m *Manager) slurmState(ctx context.Context, n string) (string, bool, error) {
	out, err := m.Exec.Run(ctx, "", "scontrol", "show", "node", n, "--oneliner")
	if err != nil {
		if strings.Contains(err.Error(), "not found") || strings.Contains(string(out), "not found") {
			return "", false, nil
		}
		return "", false, err
	}
	for _, f := range strings.Fields(string(out)) {
		if v, ok := strings.CutPrefix(f, "State="); ok {
			return v, true, nil
		}
	}
	return "", false, fmt.Errorf("scontrol show node %s: no State in %q", n, out)
}

// slurmDrained reports whether a Slurm node state is drained with no job left. A node
// that still runs a job shows ALLOCATED, MIXED or COMPLETING beside DRAIN.
func slurmDrained(state string) bool {
	drain := false
	for _, f := range strings.Split(state, "+") {
		switch f {
		case "DRAIN":
			drain = true
		case "ALLOCATED", "MIXED", "COMPLETING":
			return false
		}
	}
	return drain
}

// slurmDrain drains the node in Slurm and waits until no Slurm job is left on it. Jobs
// of slurm-bridge pods are Slurm jobs too, so this wait covers both schedulers.
func (m *Manager) slurmDrain(ctx context.Context, j *Journal) error {
	n := j.Node
	if err := m.slurmUpdate(ctx, n, "drain", "xcat-k8s "+string(j.Kind)); err != nil {
		if strings.Contains(err.Error(), "not found") {
			m.logf("%s: not a Slurm node, nothing to drain", n)
			return nil
		}
		return err
	}
	state := ""
	for i := 0; i < m.tries(); i++ {
		st, known, err := m.slurmState(ctx, n)
		if err != nil {
			return err
		}
		if !known {
			m.logf("%s: not a Slurm node, nothing to drain", n)
			return nil
		}
		if state = st; slurmDrained(st) {
			return nil
		}
		m.sleep(ctx)
	}
	err := fmt.Errorf("%w: Slurm still runs a job on %s (State=%s)", ErrUnsafe, n, state)
	if j.Force {
		m.logf("%s: override: %v", n, err)
		return nil
	}
	return err
}

// slurmResume resumes the node in Slurm. A reinstalled node is a new dynamic node: it is
// unknown until its slurmd registers, so the step waits for it.
func (m *Manager) slurmResume(ctx context.Context, n string) error {
	for i := 0; i < m.tries(); i++ {
		_, known, err := m.slurmState(ctx, n)
		if err != nil {
			return err
		}
		if known {
			err := m.slurmUpdate(ctx, n, "resume", "")
			if err != nil && strings.Contains(err.Error(), "Invalid node state") {
				return nil // registered undrained
			}
			return err
		}
		m.sleep(ctx)
	}
	return fmt.Errorf("slurmd on %s did not register with Slurm", n)
}

func (m *Manager) tries() int {
	if m.Tries < 1 {
		return 1
	}
	return m.Tries
}
