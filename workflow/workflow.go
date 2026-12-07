// Package workflow drives the Phase 1 steps: provision, wait, deploy, validate.
package workflow

import (
	"context"
	"time"

	"github.com/VersatusHPC/xcat-k8s/xcat"
)

// Exec runs a command in dir and returns its standard output.
type Exec interface {
	Run(ctx context.Context, dir, name string, args ...string) ([]byte, error)
}

// Driver runs the workflow steps through Exec.
type Driver struct {
	Exec         Exec
	Sleep        func(time.Duration)
	KubesprayDir string
	Ansible      string
}

func (d *Driver) Provision(ctx context.Context, nodes []xcat.Node) error             { return nil }
func (d *Driver) WaitReachable(ctx context.Context, names []string, tries int) error { return nil }
func (d *Driver) Kubespray(ctx context.Context, inv, playbook string) error          { return nil }
func (d *Driver) Validate(ctx context.Context, cp string, expected []string) error   { return nil }
