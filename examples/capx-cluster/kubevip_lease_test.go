package capxcluster

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"strconv"
	"testing"

	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

// In a control-plane move the old kube-vip does not release its Lease on SIGTERM: the
// release reuses the canceled context. The new holder takes the VIP only when the old
// record expires, after the lease duration that the old holder wrote. Measured on
// xcat141: 15 s gives an API gap of 16 s, 5 s gives 5.5 s.
const maxLeaseSeconds = 5

type kcp struct {
	Kind string `json:"kind"`
	Spec struct {
		KubeadmConfigSpec struct {
			Files []struct {
				Path    string `json:"path"`
				Content string `json:"content"`
			} `json:"files"`
		} `json:"kubeadmConfigSpec"`
	} `json:"spec"`
}

type pod struct {
	Spec struct {
		Containers []struct {
			Name string `json:"name"`
			Env  []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"env"`
		} `json:"containers"`
	} `json:"spec"`
}

// kubeVIPLease returns the lease duration, renew deadline and retry period of the
// kube-vip static pod in the KubeadmControlPlane of a manifest file.
func kubeVIPLease(t *testing.T, file string) (lease, renew, retry int) {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	dec := k8syaml.NewYAMLReader(bufioReader(b))
	found := false
	for {
		doc, err := dec.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		var k kcp
		if err := yaml.Unmarshal(doc, &k); err != nil || k.Kind != "KubeadmControlPlane" {
			continue
		}
		for _, f := range k.Spec.KubeadmConfigSpec.Files {
			if f.Path != "/etc/kubernetes/manifests/kube-vip.yaml" {
				continue
			}
			var p pod
			if err := yaml.Unmarshal([]byte(f.Content), &p); err != nil {
				t.Fatalf("kube-vip manifest: %v", err)
			}
			env := map[string]string{}
			for _, c := range p.Spec.Containers {
				for _, e := range c.Env {
					env[e.Name] = e.Value
				}
			}
			num := func(n string) int {
				v, err := strconv.Atoi(env[n])
				if err != nil {
					t.Fatalf("%s = %q: %v", n, env[n], err)
				}
				return v
			}
			lease, renew, retry = num("vip_leaseduration"), num("vip_renewdeadline"), num("vip_retryperiod")
			found = true
		}
	}
	if !found {
		t.Fatalf("%s: no kube-vip static pod in a KubeadmControlPlane", file)
	}
	return
}

func TestKubeVIPLeaseBoundsTheControlPlaneMove(t *testing.T) {
	lease, renew, retry := kubeVIPLease(t, "c3.yaml")
	if lease > maxLeaseSeconds {
		t.Errorf("vip_leaseduration %d s > %d s: the API is down for the whole lease in a control-plane move", lease, maxLeaseSeconds)
	}
	// client-go leader election refuses lease <= renew, and renew <= 1.2 x retry.
	if lease <= renew || float64(renew) <= 1.2*float64(retry) {
		t.Errorf("need lease (%d) > renew (%d) > 1.2 x retry (%d)", lease, renew, retry)
	}
}

func bufioReader(b []byte) *bufio.Reader { return bufio.NewReader(bytes.NewReader(b)) }
