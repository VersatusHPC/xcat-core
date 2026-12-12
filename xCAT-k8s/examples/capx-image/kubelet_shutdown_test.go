package capximage

import (
	"os"
	"testing"
	"time"

	"sigs.k8s.io/yaml"
)

// kubeletShutdown is the part of a KubeletConfiguration that the capx drop-in sets.
type kubeletShutdown struct {
	APIVersion                      string `json:"apiVersion"`
	Kind                            string `json:"kind"`
	ShutdownGracePeriod             string `json:"shutdownGracePeriod"`
	ShutdownGracePeriodCriticalPods string `json:"shutdownGracePeriodCriticalPods"`
}

// The power-off budget of xcat-k8s serve on the lab: -shutdown-tries 12 polls, -interval 10s.
// After it, capx cuts the power.
const powerOffBudget = 12 * 10 * time.Second

func TestKubeletShutdownDropIn(t *testing.T) {
	b, err := os.ReadFile("capx-kubelet-shutdown.conf")
	if err != nil {
		t.Fatal(err)
	}
	var c kubeletShutdown
	if err := yaml.UnmarshalStrict(b, &c); err != nil {
		t.Fatalf("not a strict KubeletConfiguration subset: %v", err)
	}
	if c.APIVersion != "kubelet.config.k8s.io/v1beta1" || c.Kind != "KubeletConfiguration" {
		t.Fatalf("apiVersion/kind = %q/%q", c.APIVersion, c.Kind)
	}
	total, err := time.ParseDuration(c.ShutdownGracePeriod)
	if err != nil {
		t.Fatalf("shutdownGracePeriod: %v", err)
	}
	crit, err := time.ParseDuration(c.ShutdownGracePeriodCriticalPods)
	if err != nil {
		t.Fatalf("shutdownGracePeriodCriticalPods: %v", err)
	}
	// A zero period turns graceful node shutdown off: systemd then stops every container
	// at once, and kube-apiserver waits for the stopped etcd until the 90 s stop timeout.
	if crit <= 0 || crit >= total {
		t.Fatalf("need 0 < critical (%v) < total (%v): the kubelet stops other pods first", crit, total)
	}
	if total >= powerOffBudget {
		t.Fatalf("total %v must end inside the capx power-off budget %v", total, powerOffBudget)
	}
}
