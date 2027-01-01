package infra

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/VersatusHPC/xcat-k8s/lifecycle"
	"github.com/VersatusHPC/xcat-k8s/reserve"
	"github.com/VersatusHPC/xcat-k8s/workflow"
	"github.com/VersatusHPC/xcat-k8s/xcat"
)

// Local implements Provider on the management node. It reads the inventory from xCAT on
// every call and keeps only what xCAT has no place for: reservations and operations.
type Local struct {
	Nodes        xcat.Client
	XcatExec     workflow.Exec // nodeset and rpower, as the xcat-k8s identity
	Exec         workflow.Exec // ssh
	Reservations *reserve.Store
	StateDir     string        // operations are kept in StateDir/ops
	DefaultTTL   time.Duration // reservation time limit when the caller gives 0; 0 = none
	CPGroup      string
	WorkerGroup  string
	// NewManager returns a lifecycle manager for one operation; log receives its output.
	NewManager func(log io.Writer) *lifecycle.Manager
	Interval   time.Duration // between status polls
	Tries      int           // status polls before a provision fails
	// ShutdownTries is the number of power polls after an OS shutdown of a pool node,
	// before the power is cut.
	ShutdownTries int
	Sleep         func(time.Duration)
	Now           func() time.Time

	mu     sync.Mutex
	ops    map[string]*Operation
	active map[string]string // node -> running operation
	keys   map[string]string // principal + key -> operation
	ctx    context.Context
	wg     sync.WaitGroup
}

var _ Provider = (*Local)(nil)

var nodeID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func (l *Local) now() time.Time {
	if l.Now != nil {
		return l.Now().UTC()
	}
	return time.Now().UTC()
}

func (l *Local) opsDir() string { return filepath.Join(l.StateDir, "ops") }

// Start loads the recorded operations. One that was pending or running when the service
// stopped is marked Interrupted: its goroutine is gone, so it no longer holds the node.
// ctx bounds every operation started later.
func (l *Local) Start(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ctx = ctx
	l.ops, l.active, l.keys = map[string]*Operation{}, map[string]string{}, map[string]string{}
	if err := os.MkdirAll(l.opsDir(), 0o700); err != nil {
		return err
	}
	files, err := filepath.Glob(filepath.Join(l.opsDir(), "*.json"))
	if err != nil {
		return err
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		var op Operation
		if err := json.Unmarshal(b, &op); err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		if !op.Done() {
			op.State = Interrupted
			op.Error = stopped(&op)
			op.Updated = l.now()
			if err := l.saveLocked(&op); err != nil {
				return err
			}
		}
		l.ops[op.ID] = &op
		if op.IdempotencyKey != "" {
			l.keys[op.Principal+"\x00"+op.IdempotencyKey] = op.ID
		}
	}
	return nil
}

// stopped is the error of an operation that the service stopped. Only a step inside
// the lifecycle has a journal that resume continues; Resume refuses every other one.
func stopped(op *Operation) *Error {
	if strings.HasPrefix(op.Step, "lifecycle ") {
		return Errorf(ReasonInternal, op.Node, "the service stopped during step %q; check the node, and resume it (POST /v1/nodes/%s/resume)", op.Step, op.Node)
	}
	path, _, _ := strings.Cut(op.Kind, "-") // power-on, power-off, power-cut -> power
	return Errorf(ReasonInternal, op.Node, "the service stopped during step %q; check the node, and start the operation again (POST /v1/nodes/%s/%s)", op.Step, op.Node, path)
}

// Wait blocks until every started operation has ended.
func (l *Local) Wait() { l.wg.Wait() }

func (l *Local) role(n xcat.Node) string {
	switch {
	case n.InGroup(l.CPGroup):
		return RoleControlPlane
	case n.InGroup(l.WorkerGroup):
		return RoleWorker
	}
	return ""
}

func (l *Local) toNode(n xcat.Node) (Node, error) {
	out := Node{ID: n.Name, Groups: n.Groups, IP: n.IP, MAC: n.Attrs["mac"], Arch: n.Attrs["arch"],
		OSImage: n.OSImage, Mgt: n.Attrs["mgt"], Status: n.Attrs["status"], Role: l.role(n)}
	r, err := l.Reservations.Get(n.Name)
	if err != nil {
		return out, err
	}
	out.Reservation = r
	l.mu.Lock()
	out.Operation = l.active[n.Name]
	l.mu.Unlock()
	return out, nil
}

// ListNodes returns the xCAT nodes that match f.
func (l *Local) ListNodes(ctx context.Context, f Filter) ([]Node, error) {
	ns, err := l.Nodes.ListNodes(ctx, "")
	if err != nil {
		return nil, Errorf(ReasonInternal, "", "%v", err)
	}
	var out []Node
	for _, n := range ns {
		match := true
		for _, g := range f.Groups {
			match = match && n.InGroup(g)
		}
		if !match {
			continue
		}
		node, err := l.toNode(n)
		if err != nil {
			return nil, err
		}
		held := node.Reservation != nil && !node.Reservation.Expired(l.now())
		if f.Available && (held || node.Operation != "") {
			continue
		}
		out = append(out, node)
	}
	return out, nil
}

func (l *Local) xnode(ctx context.Context, id string) (xcat.Node, error) {
	if !nodeID.MatchString(id) {
		return xcat.Node{}, Errorf(ReasonInvalid, id, "not a node name")
	}
	ns, err := l.Nodes.ListNodes(ctx, id)
	if err != nil {
		if strings.Contains(err.Error(), "Could not find") {
			return xcat.Node{}, Errorf(ReasonNotFound, id, "no such xCAT node")
		}
		return xcat.Node{}, Errorf(ReasonInternal, id, "%v", err)
	}
	// A group name is a valid noderange too; only an exact node name counts.
	for _, n := range ns {
		if n.Name == id {
			return n, nil
		}
	}
	return xcat.Node{}, Errorf(ReasonNotFound, id, "no such xCAT node")
}

// GetNode returns one node.
func (l *Local) GetNode(ctx context.Context, id string) (Node, error) {
	n, err := l.xnode(ctx, id)
	if err != nil {
		return Node{}, err
	}
	return l.toNode(n)
}

// Reserve gives the node to owner for ttl (0 = DefaultTTL). The owner renews by calling
// it again. While an operation runs, the node keeps its owner even after the limit.
func (l *Local) Reserve(ctx context.Context, id, owner string, ttl time.Duration) (reserve.Reservation, error) {
	if strings.TrimSpace(owner) == "" {
		return reserve.Reservation{}, Errorf(ReasonInvalid, id, "owner is empty")
	}
	if ttl < 0 {
		return reserve.Reservation{}, Errorf(ReasonInvalid, id, "negative time limit %s", ttl)
	}
	if ttl == 0 {
		ttl = l.DefaultTTL
	}
	if _, err := l.xnode(ctx, id); err != nil {
		return reserve.Reservation{}, err
	}
	// Hold l.mu so that no operation starts between the check and the write.
	l.mu.Lock()
	defer l.mu.Unlock()
	if busy := l.active[id]; busy != "" {
		cur, err := l.Reservations.Get(id)
		if err != nil {
			return reserve.Reservation{}, Errorf(ReasonInternal, id, "%v", err)
		}
		if cur == nil || cur.Owner != owner {
			return reserve.Reservation{}, Errorf(ReasonBusy, id, "operation %s is running", busy)
		}
	}
	r, _, err := l.Reservations.Reserve(id, owner, Principal(ctx), ttl)
	if errors.Is(err, reserve.ErrReservedByOther) {
		return r, Errorf(ReasonReservedByOther, id, "%v", err)
	}
	if err != nil {
		return r, Errorf(ReasonInternal, id, "%v", err)
	}
	return r, nil
}

// Release frees the node. It refuses while an operation runs on the node.
func (l *Local) Release(ctx context.Context, id, owner string) error {
	if _, err := l.xnode(ctx, id); err != nil {
		return err
	}
	l.mu.Lock()
	busy := l.active[id]
	l.mu.Unlock()
	if busy != "" {
		return Errorf(ReasonBusy, id, "operation %s is running", busy)
	}
	_, err := l.Reservations.Release(id, owner)
	if errors.Is(err, reserve.ErrNotOwner) {
		return Errorf(ReasonReservedByOther, id, "%v", err)
	}
	if err != nil {
		return Errorf(ReasonInternal, id, "%v", err)
	}
	return nil
}

// holds checks that owner holds an unexpired reservation of the node.
func (l *Local) holds(id, owner string) error {
	r, err := l.Reservations.Get(id)
	switch {
	case err != nil:
		return Errorf(ReasonInternal, id, "%v", err)
	case r == nil:
		return Errorf(ReasonNotReserved, id, "reserve the node before changing it")
	case r.Owner != owner && !r.Expired(l.now()):
		return Errorf(ReasonReservedByOther, id, "%s holds the node", r.Owner)
	case r.Expired(l.now()):
		return Errorf(ReasonNotReserved, id, "the reservation of %s expired at %s; reserve the node again", r.Owner, r.Expires.Format(time.RFC3339))
	}
	return nil
}

// owned checks that owner holds the node and that the node is in scope.
func (l *Local) owned(ctx context.Context, id, owner string) (xcat.Node, error) {
	n, err := l.xnode(ctx, id)
	if err != nil {
		return n, err
	}
	if err := l.holds(id, owner); err != nil {
		return n, err
	}
	if l.role(n) == RoleControlPlane {
		return n, Errorf(ReasonUnsafe, id, "control-plane maintenance needs an etcd quorum check; out of scope")
	}
	return n, nil
}

// Provision installs image on the node. A Kubernetes worker is drained, reinstalled and
// rejoined by lifecycle reprovision; any other node is installed with nodeset and rpower
// and followed until xCAT reports it booted.
func (l *Local) Provision(ctx context.Context, id, image, owner string) (Operation, error) {
	if image == "" {
		return Operation{}, Errorf(ReasonInvalid, id, "image is empty")
	}
	n, err := l.owned(ctx, id, owner)
	if err != nil {
		return Operation{}, err
	}
	if l.role(n) == RoleWorker {
		if err := l.interrupted(id); err != nil {
			return Operation{}, err
		}
		return l.submit(ctx, id, "provision", image, owner, l.lifecycleRun(lifecycle.Reprovision, image, owner))
	}
	return l.submit(ctx, id, "provision", image, owner, func(ctx context.Context, op *Operation, log io.Writer) error {
		return l.install(ctx, op, image, log)
	})
}

var powerKinds = map[PowerState]lifecycle.Kind{PowerOn: lifecycle.PowerOn, PowerOff: lifecycle.PowerOff, PowerReboot: lifecycle.Reboot}
var rpowerVerb = map[PowerState]string{PowerOn: "on", PowerOff: "off", PowerReboot: "reset", PowerCut: "off"}

// SetPower changes the power state. A Kubernetes worker goes through lifecycle, so it is
// drained before off or reboot.
func (l *Local) SetPower(ctx context.Context, id string, s PowerState, owner string) (Operation, error) {
	if _, ok := rpowerVerb[s]; !ok {
		return Operation{}, Errorf(ReasonInvalid, id, "power state %q: want on, off, reboot or cut", s)
	}
	n, err := l.owned(ctx, id, owner)
	if err != nil {
		return Operation{}, err
	}
	kind := "power-" + string(s)
	if s == PowerCut && l.role(n) == RoleWorker {
		return Operation{}, Errorf(ReasonUnsafe, id, "a worker is drained before it stops; use off")
	}
	if l.role(n) == RoleWorker {
		if err := l.interrupted(id); err != nil {
			return Operation{}, err
		}
		return l.submit(ctx, id, kind, "", owner, l.lifecycleRun(powerKinds[s], "", owner))
	}
	return l.submit(ctx, id, kind, "", owner, func(ctx context.Context, op *Operation, log io.Writer) error {
		if s == PowerOff && l.shutdown(ctx, op, log) {
			return nil
		}
		l.step(op, "rpower "+rpowerVerb[s])
		_, err := l.XcatExec.Run(ctx, "", "rpower", id, rpowerVerb[s])
		return err
	})
}

// shutdown asks the OS of the node to stop (rpower softoff) and polls rpower stat. It
// reports whether the node is off. A control plane gives up its virtual IP only on a
// clean stop; a power cut leaves the VIP to a lease timeout.
func (l *Local) shutdown(ctx context.Context, op *Operation, log io.Writer) bool {
	id := op.Node
	l.step(op, "rpower softoff")
	if _, err := l.XcatExec.Run(ctx, "", "rpower", id, "softoff"); err != nil {
		fmt.Fprintf(log, "%s: rpower softoff: %v\n", id, err)
		return false
	}
	tries := l.ShutdownTries
	if tries < 1 {
		tries = 12
	}
	l.step(op, "wait off")
	for i := 0; i < tries; i++ {
		out, err := l.XcatExec.Run(ctx, "", "rpower", id, "stat")
		if err == nil && strings.TrimSpace(string(out)) == id+": off" {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		l.sleep(ctx)
	}
	fmt.Fprintf(log, "%s: not off after %d polls\n", id, tries)
	return false
}

func (l *Local) lifecycleRun(kind lifecycle.Kind, image, owner string) func(context.Context, *Operation, io.Writer) error {
	return func(ctx context.Context, op *Operation, log io.Writer) error {
		l.step(op, "lifecycle "+string(kind))
		m := l.NewManager(log)
		m.OnStep = func(_, step string) { l.step(op, "lifecycle "+string(kind)+": "+step) }
		m.ReservedBy = l.Reservations.Holder
		return m.Run(ctx, kind, op.Node, lifecycle.Options{Image: image, Owner: owner})
	}
}

// install runs nodeset and rpower boot, then waits until xCAT reports the node booted
// and ssh answers. A node may report "booted" from its previous boot, so a booted status
// counts only after a different status was seen, or after statustime changed.
func (l *Local) install(ctx context.Context, op *Operation, image string, log io.Writer) error {
	id := op.Node
	before, err := l.xnode(ctx, id)
	if err != nil {
		return err
	}
	l.step(op, "nodeset")
	if _, err := l.XcatExec.Run(ctx, "", "nodeset", id, "osimage="+image); err != nil {
		return err
	}
	l.step(op, "rpower boot")
	if _, err := l.XcatExec.Run(ctx, "", "rpower", id, "boot"); err != nil {
		return err
	}
	l.step(op, "wait booted")
	tries := l.Tries
	if tries < 1 {
		tries = 1
	}
	seenOther, last := false, ""
	for i := 1; ; i++ {
		n, err := l.xnode(ctx, id)
		if err == nil {
			last = n.Attrs["status"]
			fmt.Fprintf(log, "%s %s: status %s\n", l.now().Format(time.RFC3339), id, last)
			if last != "booted" {
				seenOther = true
			} else if seenOther || n.Attrs["statustime"] != before.Attrs["statustime"] {
				break
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if i >= tries {
			return fmt.Errorf("%s not booted after %d polls (last status %s)", id, tries, last)
		}
		l.sleep(ctx)
	}
	l.step(op, "wait ssh")
	d := &workflow.Driver{Exec: l.Exec, Interval: l.Interval, Sleep: func(time.Duration) { l.sleep(ctx) }}
	return d.WaitReachable(ctx, []string{id}, tries)
}

func (l *Local) sleep(ctx context.Context) {
	if l.Sleep != nil {
		l.Sleep(l.Interval)
		return
	}
	t := time.NewTimer(l.Interval)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

func newID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return "op-" + time.Now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b)
}

// submit records a new operation and starts it, or returns the operation that an earlier
// call with the same principal and idempotency key started.
func (l *Local) submit(ctx context.Context, node, kind, image, owner string,
	run func(context.Context, *Operation, io.Writer) error) (Operation, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	principal, key := Principal(ctx), IdempotencyKey(ctx)
	if key != "" {
		if id, ok := l.keys[principal+"\x00"+key]; ok {
			op := l.ops[id]
			if op.Node != node || op.Kind != kind || op.Image != image {
				return Operation{}, Errorf(ReasonIdempotency, node, "key %q was used for %s %s", key, op.Kind, op.Node)
			}
			return *op, nil
		}
	}
	if id := l.active[node]; id != "" {
		return Operation{}, Errorf(ReasonBusy, node, "operation %s (%s) is running", id, l.ops[id].Kind)
	}
	// The reservation can have expired or changed owner since the caller checked it.
	if err := l.holds(node, owner); err != nil {
		return Operation{}, err
	}
	now := l.now()
	op := &Operation{ID: newID(), Node: node, Kind: kind, Image: image, Owner: owner, Principal: principal,
		IdempotencyKey: key, State: Pending, Created: now, Updated: now}
	if err := l.saveLocked(op); err != nil {
		return Operation{}, Errorf(ReasonInternal, node, "%v", err)
	}
	l.ops[op.ID] = op
	l.active[node] = op.ID
	if key != "" {
		l.keys[principal+"\x00"+key] = op.ID
	}
	l.wg.Add(1)
	go l.runOp(op, run)
	return *op, nil
}

func (l *Local) runOp(op *Operation, run func(context.Context, *Operation, io.Writer) error) {
	defer l.wg.Done()
	logf, err := os.OpenFile(filepath.Join(l.opsDir(), op.ID+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	var log io.Writer = io.Discard
	if err == nil {
		defer logf.Close()
		log = logf
	}
	l.update(op, func(o *Operation) { o.State = Running })
	err = run(l.ctx, op, log)
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case err == nil:
		op.State = Succeeded
	case l.ctx.Err() != nil:
		op.State = Interrupted
		op.Error = stopped(op)
	default:
		op.State = Failed
		op.Error = toError(op.Node, err)
	}
	op.Updated = l.now()
	delete(l.active, op.Node)
	l.saveLocked(op)
}

func (l *Local) step(op *Operation, s string) {
	l.update(op, func(o *Operation) { o.Step = s })
}

func (l *Local) update(op *Operation, fn func(*Operation)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fn(op)
	op.Updated = l.now()
	l.saveLocked(op)
}

// toError maps lifecycle errors to reasons.
func toError(node string, err error) *Error {
	var e *Error
	switch {
	case errors.As(err, &e):
		return e
	case errors.Is(err, lifecycle.ErrUnsafe):
		return Errorf(ReasonUnsafe, node, "%v", err)
	case errors.Is(err, lifecycle.ErrBusy), errors.Is(err, lifecycle.ErrConflict), errors.Is(err, lifecycle.ErrInterrupted):
		return Errorf(ReasonBusy, node, "%v", err)
	case errors.Is(err, lifecycle.ErrReserved):
		return Errorf(ReasonReservedByOther, node, "%v", err)
	}
	return Errorf(ReasonInternal, node, "%v", err)
}

func (l *Local) saveLocked(op *Operation) error {
	b, err := json.MarshalIndent(op, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(l.opsDir(), op.ID+".*.tmp")
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		os.Remove(f.Name())
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(l.opsDir(), op.ID+".json"))
}

// GetStatus reads the power state with rpower stat, and the xCAT status.
func (l *Local) GetStatus(ctx context.Context, id string) (NodeStatus, error) {
	node, err := l.GetNode(ctx, id)
	if err != nil {
		return NodeStatus{}, err
	}
	st := NodeStatus{ID: id, Status: node.Status, Reservation: node.Reservation, Power: "unknown"}
	if out, err := l.XcatExec.Run(ctx, "", "rpower", id, "stat"); err == nil {
		if _, v, ok := strings.Cut(strings.TrimSpace(string(out)), ": "); ok {
			st.Power = v
		}
	}
	ops, _ := l.ListOperations(ctx, id)
	if len(ops) > 0 {
		st.Operation = &ops[len(ops)-1]
	}
	return st, nil
}

// GetOperation returns one operation.
func (l *Local) GetOperation(ctx context.Context, id string) (Operation, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	op, ok := l.ops[id]
	if !ok {
		return Operation{}, Errorf(ReasonNotFound, "", "no operation %s", id)
	}
	return *op, nil
}

// ListOperations returns the operations of node, or all of them, oldest first.
func (l *Local) ListOperations(ctx context.Context, node string) ([]Operation, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Operation
	for _, op := range l.ops {
		if node == "" || op.Node == node {
			out = append(out, *op)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Created.Equal(out[j].Created) {
			return out[i].ID < out[j].ID
		}
		return out[i].Created.Before(out[j].Created)
	})
	return out, nil
}

// Remove takes a worker out of Kubernetes (lifecycle remove: drain, delete, kubeadm
// reset, power off), then out of the worker group, so the node is a pool node again.
func (l *Local) Remove(ctx context.Context, id, owner string) (Operation, error) {
	n, err := l.owned(ctx, id, owner)
	if err != nil {
		return Operation{}, err
	}
	if l.role(n) != RoleWorker {
		return Operation{}, Errorf(ReasonInvalid, id, "not in group %s; only a worker can be removed", l.WorkerGroup)
	}
	if err := l.interrupted(id); err != nil {
		return Operation{}, err
	}
	run := l.lifecycleRun(lifecycle.Remove, "", owner)
	return l.submit(ctx, id, "remove", "", owner, func(ctx context.Context, op *Operation, log io.Writer) error {
		if err := run(ctx, op, log); err != nil {
			return err
		}
		return l.setGroup(ctx, op, "-m")
	})
}

// Add puts a pool node in the worker group, then installs it with image (empty = its
// current osimage) and joins it (lifecycle add).
func (l *Local) Add(ctx context.Context, id, image, owner string) (Operation, error) {
	n, err := l.owned(ctx, id, owner)
	if err != nil {
		return Operation{}, err
	}
	if l.role(n) != "" {
		return Operation{}, Errorf(ReasonInvalid, id, "already in group %s; use provision", l.WorkerGroup)
	}
	run := l.lifecycleRun(lifecycle.Add, image, owner)
	return l.submit(ctx, id, "add", image, owner, func(ctx context.Context, op *Operation, log io.Writer) error {
		if err := l.setGroup(ctx, op, "-p"); err != nil {
			return err
		}
		return run(ctx, op, log)
	})
}

// setGroup adds (-p) or removes (-m) the node from the worker group.
func (l *Local) setGroup(ctx context.Context, op *Operation, flag string) error {
	l.step(op, "chdef "+flag+" groups="+l.WorkerGroup)
	if _, err := l.XcatExec.Run(ctx, "", "chdef", op.Node, flag, "groups="+l.WorkerGroup); err != nil {
		return fmt.Errorf("chdef %s %s groups=%s: %w", op.Node, flag, l.WorkerGroup, err)
	}
	return nil
}

// journal returns the lifecycle journal of node on this management node, or nil.
func (l *Local) journal(id string) (*lifecycle.Journal, error) {
	js, err := l.NewManager(io.Discard).List()
	if err != nil {
		return nil, Errorf(ReasonInternal, id, "%v", err)
	}
	for i := range js {
		if js[i].Node == id {
			return &js[i], nil
		}
	}
	return nil, nil
}

// interrupted refuses a new lifecycle operation on a worker whose earlier one stopped.
// lifecycle refuses it too, but only after the API answered 202.
func (l *Local) interrupted(id string) error {
	l.mu.Lock()
	running := l.active[id] != ""
	l.mu.Unlock()
	if running {
		return nil // submit answers Busy with the running operation
	}
	j, err := l.journal(id)
	if err != nil || j == nil || j.Parked {
		return err
	}
	step := "?"
	if j.Next < len(j.Steps) {
		step = j.Steps[j.Next]
	}
	return Errorf(ReasonBusy, id, "%s stopped at step %s; resume the node (POST /v1/nodes/%s/resume)", j.Kind, step, id)
}

// Resume continues an interrupted lifecycle operation on a worker from its first
// unfinished step. The lifecycle journal on this management node must exist.
func (l *Local) Resume(ctx context.Context, id, owner string) (Operation, error) {
	n, err := l.owned(ctx, id, owner)
	if err != nil {
		return Operation{}, err
	}
	if l.role(n) != RoleWorker {
		return Operation{}, Errorf(ReasonInvalid, id, "not a worker; nothing to resume")
	}
	j, err := l.journal(id)
	if err != nil {
		return Operation{}, err
	}
	switch {
	case j == nil:
		return Operation{}, Errorf(ReasonInvalid, id, "no interrupted operation on this management node")
	case j.Parked:
		return Operation{}, Errorf(ReasonInvalid, id, "parked by %s; use power on or provision", j.Kind)
	}
	return l.submit(ctx, id, "resume", "", owner, func(ctx context.Context, op *Operation, log io.Writer) error {
		l.step(op, "lifecycle resume "+string(j.Kind))
		m := l.NewManager(log)
		m.OnStep = func(_, step string) { l.step(op, "lifecycle resume "+string(j.Kind)+": "+step) }
		m.ReservedBy = l.Reservations.Holder
		return m.Resume(ctx, id)
	})
}

// ProvisionWithBootstrap installs a pool node, then gives bootstrap to cloud-init on the
// node as a NoCloud seed and runs cloud-init. The data stays in memory: the operation
// record does not keep it, so an interrupted operation cannot be resumed.
func (l *Local) ProvisionWithBootstrap(ctx context.Context, id, image, owner string, bootstrap []byte) (Operation, error) {
	if image == "" {
		return Operation{}, Errorf(ReasonInvalid, id, "image is empty")
	}
	n, err := l.owned(ctx, id, owner)
	if err != nil {
		return Operation{}, err
	}
	if l.role(n) != "" {
		return Operation{}, Errorf(ReasonInvalid, id, "bootstrap data is for pool nodes; %s is a Kubernetes node", id)
	}
	return l.submit(ctx, id, "provision", image, owner, func(ctx context.Context, op *Operation, log io.Writer) error {
		if err := l.install(ctx, op, image, log); err != nil {
			return err
		}
		return l.bootstrap(ctx, op, bootstrap)
	})
}

const nocloudSeed = "/var/lib/cloud/seed/nocloud"

// bootstrap copies data to the node with scp, from a 0600 file, so that it never
// appears in a command line on the management node.
func (l *Local) bootstrap(ctx context.Context, op *Operation, data []byte) error {
	id := op.Node
	l.step(op, "bootstrap")
	f, err := os.CreateTemp(l.StateDir, "bootstrap-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	opts := []string{"-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=no"}
	ssh := func(cmd string) error {
		_, err := l.Exec.Run(ctx, "", "ssh", append(opts, id, cmd)...)
		return err
	}
	if err := ssh("mkdir -m 700 -p " + nocloudSeed); err != nil {
		return fmt.Errorf("bootstrap %s: %w", id, err)
	}
	if _, err := l.Exec.Run(ctx, "", "scp", append(opts, f.Name(), id+":"+nocloudSeed+"/user-data")...); err != nil {
		return fmt.Errorf("bootstrap %s: copy: %w", id, err)
	}
	// A new instance-id makes cloud-init treat the seed as a new instance. The kubelet
	// gets its provider ID from ds.meta_data.provider_id in the bootstrap data.
	// cloud-init runs in a transient unit: a stop of this service ends the ssh session,
	// and kubeadm must not stop with it. BootstrapState reads the unit afterwards.
	run := fmt.Sprintf("printf '%%s\\n' 'instance-id: %s-%s' 'local-hostname: %s' 'provider-id: %s' > %s/meta-data"+
		" && systemd-run --unit=%s --collect --wait --quiet /bin/sh -c"+
		" 'cloud-init clean --logs && cloud-init init --local && cloud-init init"+
		" && cloud-init modules --mode=config && cloud-init modules --mode=final'",
		id, op.ID, id, ProviderID(id), nocloudSeed, bootstrapUnit)
	if err := ssh(run); err != nil {
		return l.bootstrapFailed(ctx, id, opts, fmt.Sprintf("cloud-init: %v", err))
	}
	// Cluster API bootstrap data writes the sentinel only when it succeeds.
	if err := ssh("test -f " + BootstrapSentinel); err != nil {
		return l.bootstrapFailed(ctx, id, opts, "no "+BootstrapSentinel)
	}
	return nil
}

// A kubeadm bootstrap token, as kubeadm writes it.
var bootstrapToken = regexp.MustCompile(`\b[a-z0-9]{6}\.[a-z0-9]{16}\b`)

// bootstrapFailed adds the error lines of the node's cloud-init log to what. The
// operation record is a file on the management node, so the tokens are removed.
func (l *Local) bootstrapFailed(ctx context.Context, id string, opts []string, what string) error {
	out, _ := l.Exec.Run(ctx, "", "ssh", append(opts, id, "tail -n 20 /var/log/cloud-init-output.log")...)
	var lines []string
	for _, ln := range strings.Split(string(out), "\n") {
		if strings.Contains(strings.ToLower(ln), "error") {
			lines = append(lines, bootstrapToken.ReplaceAllString(strings.TrimSpace(ln), "<redacted>"))
		}
	}
	if len(lines) > 3 {
		lines = lines[len(lines)-3:]
	}
	msg := fmt.Sprintf("bootstrap %s: %s; /var/log/cloud-init-output.log on the node", id, what)
	if len(lines) > 0 {
		msg += ": " + strings.Join(lines, " | ")
	}
	return Errorf(ReasonBootstrapFailed, id, "%s", msg)
}

// bootstrapUnit is the transient systemd unit on the node that runs cloud-init.
const bootstrapUnit = "capx-bootstrap"

// BootstrapState reads the bootstrap state of node id on the node: the sentinel, then the
// bootstrap unit. An ssh failure is an error, not BootstrapFailed.
func (l *Local) BootstrapState(ctx context.Context, id string) (BootstrapStatus, error) {
	if _, err := l.xnode(ctx, id); err != nil {
		return BootstrapStatus{}, err
	}
	q := fmt.Sprintf("if test -f %s; then echo %s; elif systemctl -q is-active %s; then echo %s; else echo %s; fi",
		BootstrapSentinel, BootstrapSucceeded, bootstrapUnit, BootstrapRunning, BootstrapFailed)
	out, err := l.Exec.Run(ctx, "", "ssh", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=no", id, q)
	if err != nil {
		return BootstrapStatus{}, Errorf(ReasonInternal, id, "bootstrap state: %v", err)
	}
	switch st := strings.TrimSpace(string(out)); st {
	case BootstrapSucceeded, BootstrapRunning, BootstrapFailed:
		return BootstrapStatus{Node: id, State: st}, nil
	default:
		return BootstrapStatus{}, Errorf(ReasonInternal, id, "bootstrap state: unexpected answer %q", st)
	}
}

// BootstrapSentinel is the file that Cluster API bootstrap data writes when it succeeds.
const BootstrapSentinel = "/run/cluster-api/bootstrap-success.complete"

// ProviderID is the Cluster API provider ID of an xCAT node.
func ProviderID(node string) string { return "xcat:///" + node }
