// Command xcat-k8s deploys Kubernetes with Kubespray on nodes that xCAT manages.
//
//	xcat-k8s inventory [flags]   write the Kubespray inventory from xCAT
//	xcat-k8s provision [flags]   nodeset + rpower boot the nodes of both groups
//	xcat-k8s wait      [flags]   wait until every node answers ssh
//	xcat-k8s deploy    [flags]   run a Kubespray playbook (default cluster.yml)
//	xcat-k8s validate  [flags]   check that every node is Ready
//	xcat-k8s run       [flags]   [provision,] wait, inventory, deploy, validate
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/VersatusHPC/xcat-k8s/inventory"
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
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	var o opts
	fs.StringVar(&o.cfg.ControlPlaneGroup, "cp-group", "k8s-cp", "xCAT group of the control-plane nodes")
	fs.StringVar(&o.cfg.WorkerGroup, "worker-group", "k8s-worker", "xCAT group of the worker nodes")
	fs.StringVar(&o.cfg.PodsSubnet, "pods-subnet", inventory.DefaultPodsSubnet, "kube_pods_subnet")
	fs.StringVar(&o.cfg.ServiceSubnet, "service-subnet", inventory.DefaultServiceSubnet, "kube_service_addresses")
	fs.StringVar(&o.out, "o", "inventory/xcat/inventory.ini", "inventory file to write")
	fs.StringVar(&o.kubespray, "kubespray-dir", "kubespray", "Kubespray checkout")
	fs.StringVar(&o.ansible, "ansible-playbook", "ansible-playbook", "ansible-playbook binary")
	fs.StringVar(&o.playbook, "playbook", "cluster.yml", "Kubespray playbook to run")
	fs.StringVar(&o.tags, "tags", "", "deploy: run only these Kubespray tags (client,network resumes an interrupted control-plane join)")
	fs.IntVar(&o.tries, "tries", 60, "reachability rounds before giving up")
	fs.DurationVar(&o.interval, "interval", 30*time.Second, "time between reachability rounds")
	fs.BoolVar(&o.doProvision, "provision", false, "run: provision the nodes first")
	fs.BoolVar(&o.skipDeploy, "skip-deploy", false, "run: stop after writing the inventory")
	fs.Parse(os.Args[2:])
	if abs, err := filepath.Abs(o.out); err == nil {
		o.out = abs
	}
	if err := dispatch(context.Background(), cmd, o); err != nil {
		fmt.Fprintf(os.Stderr, "xcat-k8s %s: %v\n", cmd, err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: xcat-k8s {inventory|provision|wait|deploy|validate|run} [flags]")
	os.Exit(2)
}

func dispatch(ctx context.Context, cmd string, o opts) error {
	client := &xcat.LsdefClient{Runner: xcat.ExecRunner{}}
	d := &workflow.Driver{Exec: workflow.LocalExec{}, Interval: o.interval,
		KubesprayDir: o.kubespray, Ansible: o.ansible, Tags: o.tags}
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
		d.Exec = workflow.LocalExec{Stream: true}
		defer func() { d.Exec = workflow.LocalExec{} }()
		return d.Kubespray(ctx, o.out, o.playbook)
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
	switch cmd {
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
