// Package inventory turns xCAT node definitions into a Kubespray inventory.
package inventory

import (
	"context"

	"github.com/VersatusHPC/xcat-k8s/xcat"
)

// Config names the xCAT groups that carry each Kubernetes role.
type Config struct {
	ControlPlaneGroup string
	WorkerGroup       string
	PodsSubnet        string
	ServiceSubnet     string
}

func Build(ctx context.Context, c xcat.Client, cfg Config) ([]byte, error) { return nil, nil }
func WriteIfChanged(path string, data []byte) (bool, error)                { return false, nil }
