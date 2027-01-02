// Command xcat-k8s deploys Kubernetes with Kubespray on nodes that xCAT manages.
//
//	xcat-k8s inventory [flags]   write the Kubespray inventory from xCAT
//	xcat-k8s provision [flags]   nodeset + rpower boot the nodes of both groups
//	xcat-k8s wait      [flags]   wait until every node answers ssh
//	xcat-k8s deploy    [flags]   run a Kubespray playbook (default cluster.yml)
//	xcat-k8s validate  [flags]   check that every node is Ready and its chronyd is synchronised
//	xcat-k8s run       [flags]   [provision,] wait, inventory, deploy, validate
//
// The setupntp postscript points chronyd on each node at the MN. The MN serves time only
// after makentp, so run makentp once on the MN before validate.
//
// Kubernetes-aware node lifecycle (one worker node per call):
//
//	xcat-k8s reprovision [flags] NODE   cordon, drain, delete, nodeset+rpower boot, rejoin, uncordon
//	xcat-k8s reboot      [flags] NODE   cordon, drain, rpower reset, wait Ready, uncordon
//	                                    (a control plane: etcd quorum first, its member healthy last)
//	xcat-k8s poweroff    [flags] NODE   cordon, drain, rpower off (node stays parked)
//	xcat-k8s poweron     [flags] NODE   rpower on, wait Ready, uncordon
//	xcat-k8s add         [flags] NODE   nodeset+rpower boot, join with Kubespray scale.yml, uncordon
//	xcat-k8s remove      [flags] NODE   cordon, drain, delete, kubeadm reset, rpower off
//	xcat-k8s fence       [flags] NODE   failed node: cordon, rpower off, out-of-service taint
//	xcat-k8s resume      [flags] NODE   continue an interrupted operation
//	xcat-k8s abort       [flags] NODE   drop an interrupted operation before its destructive step
//	xcat-k8s ops         [flags]        list recorded operations
//
// Infrastructure API:
//
//	xcat-k8s serve       [flags]        HTTPS API for capx on the MN
//	xcat-k8s serve-unit  [serve flags]  print a persistent systemd unit that runs serve
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/VersatusHPC/xcat-k8s/api"
	"github.com/VersatusHPC/xcat-k8s/guard"
	"github.com/VersatusHPC/xcat-k8s/infra"
	"github.com/VersatusHPC/xcat-k8s/inventory"
	"github.com/VersatusHPC/xcat-k8s/lease"
	"github.com/VersatusHPC/xcat-k8s/lifecycle"
	"github.com/VersatusHPC/xcat-k8s/reserve"
	"github.com/VersatusHPC/xcat-k8s/workflow"
	"github.com/VersatusHPC/xcat-k8s/xcat"
)

type opts struct {
	cfg         inventory.Config
	out         string
	kubespray   string
	ansible     string
	playbook    string
	tags        string
	tries       int
	interval    time.Duration
	doProvision bool
	skipDeploy  bool
	force       bool
	drain       time.Duration
	stateDir    string
	maxActive   int
	node        string
	xcatUser    string
	xcatHome    string
	localLock   bool
	owner       string
	listen      string
	tlsCert     string
	tlsKey      string
	tokens      string
	provTries   int
	shutTries   int
	hybrid      string
	serveArgs   []string
	resTTL      time.Duration
}

func main() {
	os.Setenv("PATH", workflow.XcatPath(os.Getenv("PATH"), os.Getenv("XCATROOT")))
	if len(os.Args) < 2 {
		usage()
	}
	cmd := os.Args[1]
	var o opts
	fs := newFlags(cmd, &o)
	// Accept flags before and after the node name.
	args := os.Args[2:]
	for {
		fs.Parse(args)
		if fs.NArg() == 0 {
			break
		}
		if o.node == "" {
			o.node = fs.Arg(0)
		} else {
			fmt.Fprintf(os.Stderr, "xcat-k8s %s: unexpected argument %q\n", cmd, fs.Arg(0))
			os.Exit(2)
		}
		args = fs.Args()[1:]
	}
	o.serveArgs = serveFlags(fs)
	if abs, err := filepath.Abs(o.out); err == nil {
		o.out = abs
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := dispatch(ctx, cmd, o); err != nil {
		fmt.Fprintf(os.Stderr, "xcat-k8s %s: %v\n", cmd, err)
		os.Exit(1)
	}
}

// newFlags returns the flag set of every subcommand, bound to o.
func newFlags(cmd string, o *opts) *flag.FlagSet {
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	fs.StringVar(&o.cfg.ControlPlaneGroup, "cp-group", "k8s-cp", "xCAT group of the control-plane nodes")
	fs.StringVar(&o.cfg.WorkerGroup, "worker-group", "k8s-worker", "xCAT group of the worker nodes")
	fs.StringVar(&o.hybrid, "hybrid-group", "slurm-hybrid", "xCAT group of the workers that also run slurmd; maintenance drains them in Slurm first (scontrol on this host)")
	fs.StringVar(&o.cfg.PodsSubnet, "pods-subnet", inventory.DefaultPodsSubnet, "kube_pods_subnet")
	fs.StringVar(&o.cfg.ServiceSubnet, "service-subnet", inventory.DefaultServiceSubnet, "kube_service_addresses")
	fs.StringVar(&o.out, "o", "inventory/xcat/inventory.ini", "inventory file to write")
	fs.StringVar(&o.kubespray, "kubespray-dir", "kubespray", "Kubespray checkout")
	fs.StringVar(&o.ansible, "ansible-playbook", "ansible-playbook", "ansible-playbook binary")
	fs.StringVar(&o.playbook, "playbook", "cluster.yml", "Kubespray playbook to run")
	fs.StringVar(&o.tags, "tags", "", "deploy: run only these Kubespray tags (deploy runs client,network first by itself when the network plugin is missing)")
	fs.IntVar(&o.tries, "tries", 60, "reachability rounds before giving up")
	fs.DurationVar(&o.interval, "interval", 30*time.Second, "time between reachability rounds")
	fs.BoolVar(&o.doProvision, "provision", false, "run: provision the nodes first")
	fs.BoolVar(&o.skipDeploy, "skip-deploy", false, "run: stop after writing the inventory")
	fs.BoolVar(&o.force, "force", false, "lifecycle: emergency override; continue when Kubernetes or Slurm cannot confirm the node is ready")
	fs.DurationVar(&o.drain, "drain-timeout", 5*time.Minute, "lifecycle: kubectl drain timeout")
	fs.StringVar(&o.stateDir, "state-dir", "/var/lib/xcat-k8s", "lifecycle: journal and lock directory")
	fs.IntVar(&o.maxActive, "max-active", 1, "lifecycle: nodes in maintenance at one time")
	fs.StringVar(&o.xcatUser, "xcat-user", "xcat-k8s", "local user and xCAT identity that runs nodeset and rpower; empty runs them as the caller")
	fs.BoolVar(&o.localLock, "local-lock", false, "lifecycle: keep the admission lock and records on this host instead of in Kubernetes Leases (emergency use when the API is down)")
	fs.StringVar(&o.owner, "owner", "", "lifecycle: owner of the node's reservation, when it has one")
	fs.StringVar(&o.listen, "listen", ":8843", "serve: address to listen on")
	fs.StringVar(&o.tlsCert, "tls-cert", "/etc/xcat/cert/server-cert.pem", "serve: TLS certificate (xcatd's, signed by the xCAT CA)")
	fs.StringVar(&o.tlsKey, "tls-key", "/etc/xcat/cert/server-key.pem", "serve: TLS key")
	fs.StringVar(&o.tokens, "tokens", "/etc/xcat-k8s/api-tokens", "serve: file of \"token principal\" lines, mode 0600")
	fs.IntVar(&o.provTries, "provision-tries", 120, "serve: status polls (-interval apart) before a provision fails")
	fs.IntVar(&o.shutTries, "shutdown-tries", 12, "serve: power polls (-interval apart) after an OS shutdown of a pool node, before rpower off")
	fs.DurationVar(&o.resTTL, "reservation-ttl", 15*time.Minute, "serve: reservation time limit when the client gives none; 0 = none")
	fs.StringVar(&o.xcatHome, "xcat-home", "/var/lib/xcat-k8s/client", "guard: home directory of -xcat-user")
	return fs
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: xcat-k8s {inventory|provision|wait|deploy|validate|run} [flags]")
	fmt.Fprintln(os.Stderr, "       xcat-k8s {reprovision|reboot|poweroff|poweron|add|remove|fence|resume|abort} [flags] NODE")
	fmt.Fprintln(os.Stderr, "       xcat-k8s ops [flags]")
	fmt.Fprintln(os.Stderr, "       xcat-k8s guard {install|status|uninstall} [flags]")
	fmt.Fprintln(os.Stderr, "       xcat-k8s serve [flags]")
	fmt.Fprintln(os.Stderr, "       xcat-k8s serve-unit [serve flags] > /etc/systemd/system/xcat-k8s-api.service")
	os.Exit(2)
}

func dispatch(ctx context.Context, cmd string, o opts) error {
	client := &xcat.LsdefClient{Runner: xcat.ExecRunner{}}
	var xex workflow.Exec = workflow.LocalExec{User: o.xcatUser}
	d := &workflow.Driver{Exec: workflow.LocalExec{}, XcatExec: xex, Interval: o.interval,
		KubesprayDir: o.kubespray, Ansible: o.ansible, Tags: o.tags, AnsibleExec: workflow.LocalExec{Stream: true}}
	nodes := func() ([]xcat.Node, []string, string, error) {
		ns, err := client.ListNodes(ctx, o.cfg.ControlPlaneGroup+","+o.cfg.WorkerGroup)
		if err != nil {
			return nil, nil, "", err
		}
		var names []string
		cp := ""
		for _, n := range ns {
			names = append(names, n.Name)
			if cp == "" && n.InGroup(o.cfg.ControlPlaneGroup) {
				cp = n.Name
			}
		}
		return ns, names, cp, nil
	}
	writeInv := func() error {
		if o.cfg.SearchDomains == nil {
			d, err := client.SiteDomain(ctx)
			if err != nil {
				return err
			}
			if d != "" {
				o.cfg.SearchDomains = []string{d}
			}
		}
		data, err := inventory.Build(ctx, client, o.cfg)
		if err != nil {
			return err
		}
		changed, err := inventory.WriteIfChanged(o.out, data)
		if err != nil {
			return err
		}
		state := "unchanged"
		if changed {
			state = "written"
		}
		fmt.Printf("inventory %s: %s\n", o.out, state)
		return nil
	}
	deploy := func() error {
		_, _, cp, err := nodes()
		if err != nil {
			return err
		}
		return d.Deploy(ctx, o.out, o.playbook, cp)
	}
	validate := func() error {
		_, names, cp, err := nodes()
		if err != nil {
			return err
		}
		if err := d.Validate(ctx, cp, names); err != nil {
			return err
		}
		fmt.Printf("cluster healthy: %d nodes Ready (asked %s)\n", len(names), cp)
		return nil
	}
	reservations := &reserve.Store{Dir: filepath.Join(o.stateDir, "reservations")}
	host, _ := os.Hostname()
	var seq atomic.Int64
	// newManager returns a lifecycle manager. Each one gets its own lease holder ID, so
	// two operations of one serve process also exclude each other at admission.
	newManager := func(log io.Writer) *lifecycle.Manager {
		m := &lifecycle.Manager{
			Exec: workflow.LocalExec{}, XcatExec: xex, AnsibleExec: workflow.LocalExec{Stream: true, Out: log}, Nodes: client,
			CPGroup: o.cfg.ControlPlaneGroup, WorkerGroup: o.cfg.WorkerGroup, HybridGroup: o.hybrid, StateDir: o.stateDir,
			KubesprayDir: o.kubespray, Ansible: o.ansible, Inventory: o.out,
			WriteInventory: func(context.Context) error { return writeInv() },
			DrainTimeout:   o.drain, Tries: o.tries, Interval: o.interval, MaxActive: o.maxActive,
			PID: os.Getpid(), Log: log,
			ReservedBy: reservations.Holder,
		}
		if !o.localLock {
			m.Host = host
			m.Coord = &lease.Coordinator{Store: lease.KubectlStore{Run: m.KubectlStdin, Namespace: lease.Namespace},
				Host: host, ID: fmt.Sprintf("%s/%d/%d", host, os.Getpid(), seq.Add(1)), TTL: 30 * time.Second, Wait: time.Minute}
		}
		return m
	}
	m := newManager(os.Stdout)
	needNode := func() error {
		if o.node == "" {
			return fmt.Errorf("give the node name")
		}
		return nil
	}
	switch cmd {
	case "guard":
		return runGuard(ctx, o)
	case "serve-unit":
		bin, err := os.Executable()
		if err != nil {
			return err
		}
		fmt.Print(serveUnit(bin, o.serveArgs))
		return nil
	case "serve":
		local := &infra.Local{Nodes: client, XcatExec: xex, Exec: workflow.LocalExec{}, Reservations: reservations,
			StateDir: filepath.Join(o.stateDir, "api"), CPGroup: o.cfg.ControlPlaneGroup, WorkerGroup: o.cfg.WorkerGroup,
			NewManager: newManager, Interval: o.interval, Tries: o.provTries, ShutdownTries: o.shutTries, DefaultTTL: o.resTTL}
		return serve(ctx, o, local)
	case "reprovision", "reboot", "poweroff", "poweron", "add", "remove", "fence":
		if err := needNode(); err != nil {
			return err
		}
		return m.Run(ctx, lifecycle.Kind(cmd), o.node, lifecycle.Options{Force: o.force, Owner: o.owner})
	case "resume":
		if err := needNode(); err != nil {
			return err
		}
		return m.Resume(ctx, o.node)
	case "abort":
		if err := needNode(); err != nil {
			return err
		}
		return m.Abort(ctx, o.node)
	case "ops":
		js, err := m.List()
		if err != nil {
			return err
		}
		for _, j := range js {
			state := "running"
			switch {
			case j.Parked:
				state = "parked"
			case !lifecycle.ProcessAlive(j.PID):
				state = "interrupted"
			}
			next := "done"
			if j.Next < len(j.Steps) {
				next = j.Steps[j.Next]
			}
			fmt.Printf("%s\t%s\t%s\tnext=%s\tpid=%d\tstarted=%s\n", j.Node, j.Kind, state, next, j.PID, j.Started.Format(time.RFC3339))
		}
		if m.Coord != nil {
			rs, err := m.Coord.List(ctx)
			if err != nil {
				return err
			}
			for _, r := range rs {
				if r.Host != m.Host {
					fmt.Printf("%s\t%s\tremote\thost=%s\tparked=%v\n", r.Node, r.Kind, r.Host, r.Parked)
				}
			}
		}
		return nil
	case "inventory":
		return writeInv()
	case "provision":
		ns, _, _, err := nodes()
		if err != nil {
			return err
		}
		return d.Provision(ctx, ns)
	case "wait":
		_, names, _, err := nodes()
		if err != nil {
			return err
		}
		return d.WaitReachable(ctx, names, o.tries)
	case "deploy":
		return deploy()
	case "validate":
		return validate()
	case "run":
		ns, names, _, err := nodes()
		if err != nil {
			return err
		}
		if o.doProvision {
			fmt.Println("== provision")
			if err := d.Provision(ctx, ns); err != nil {
				return err
			}
		}
		fmt.Println("== wait")
		if err := d.WaitReachable(ctx, names, o.tries); err != nil {
			return err
		}
		fmt.Println("== inventory")
		if err := writeInv(); err != nil {
			return err
		}
		if o.skipDeploy {
			return nil
		}
		fmt.Println("== deploy")
		if err := deploy(); err != nil {
			return err
		}
		fmt.Println("== validate")
		return validate()
	}
	usage()
	return nil
}

func runGuard(ctx context.Context, o opts) error {
	g := guard.Guard{Exec: workflow.LocalExec{}, User: o.xcatUser,
		Noderange: o.cfg.ControlPlaneGroup + "," + o.cfg.WorkerGroup}
	if o.xcatUser == "" {
		return fmt.Errorf("the guard needs -xcat-user")
	}
	switch o.node {
	case "install":
		exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
		if err := guard.EnsureIdentity(ctx, workflow.LocalExec{}, o.xcatUser, o.xcatHome, exists); err != nil {
			return err
		}
		n, err := g.Install(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("guard: %d policy rows written for noderange %s; xCAT identity %s\n", n, g.Noderange, o.xcatUser)
		return nil
	case "uninstall":
		n, err := g.Uninstall(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("guard: %d policy rows removed\n", n)
		return nil
	case "status", "":
		rep, err := g.Status(ctx)
		if err != nil {
			return err
		}
		for _, r := range rep.Missing {
			fmt.Printf("missing\t%s\t%s %s %s\n", r.Priority, r.Rule, r.Commands, r.Noderange)
		}
		for _, r := range rep.Stale {
			fmt.Printf("stale\t%s\t%s %s %s\n", r.Priority, r.Rule, r.Commands, r.Noderange)
		}
		for _, r := range rep.Foreign {
			fmt.Printf("foreign\t%s\tname=%s rule=%s\n", r.Priority, r.Name, r.Rule)
		}
		if !rep.Installed() {
			return fmt.Errorf("guard not installed")
		}
		fmt.Printf("guard installed for noderange %s\n", g.Noderange)
		return nil
	}
	return fmt.Errorf("guard: unknown action %q", o.node)
}

func serve(ctx context.Context, o opts, local *infra.Local) error {
	tokens, err := api.LoadTokens(o.tokens)
	if err != nil {
		return err
	}
	if len(tokens) == 0 {
		return fmt.Errorf("%s holds no token", o.tokens)
	}
	if err := local.Start(ctx); err != nil {
		return err
	}
	audit, err := os.OpenFile(filepath.Join(local.StateDir, "audit.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer audit.Close()
	srv := &http.Server{Addr: o.listen, Handler: (&api.Server{Provider: local, Tokens: tokens, Audit: audit}).Handler(),
		ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServeTLS(o.tlsCert, o.tlsKey) }()
	fmt.Printf("serving on %s (%d principals)\n", o.listen, len(tokens))
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	// A stop leaves running operations Interrupted; their lifecycle journals stay for resume.
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	srv.Shutdown(sctx)
	local.Wait()
	return nil
}
