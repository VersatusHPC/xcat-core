package capxcluster

import (
	"io"
	"os"
	"testing"

	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

type machineDeployment struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Rollout struct {
			Strategy struct {
				RollingUpdate struct {
					MaxSurge       *int `json:"maxSurge"`
					MaxUnavailable *int `json:"maxUnavailable"`
				} `json:"rollingUpdate"`
			} `json:"strategy"`
		} `json:"rollout"`
	} `json:"spec"`
}

func machineDeployments(t *testing.T, file string) map[string]machineDeployment {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]machineDeployment{}
	dec := k8syaml.NewYAMLReader(bufioReader(b))
	for {
		doc, err := dec.Read()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		var m machineDeployment
		if err := yaml.Unmarshal(doc, &m); err == nil && m.Kind == "MachineDeployment" {
			out[m.Metadata.Name] = m
		}
	}
}

// A capx pool has no spare node. With surge 1 a rollout waits for a free node, and Cluster API
// does not remediate a failed machine of the old MachineSet while the rollout runs, so a
// broken worker template cannot be replaced. c3-md deletes the old worker first.
func TestC3WorkerRolloutNeedsNoFreeNode(t *testing.T) {
	md, ok := machineDeployments(t, "c3.yaml")["c3-md"]
	if !ok {
		t.Fatal("c3.yaml: no MachineDeployment c3-md")
	}
	ru := md.Spec.Rollout.Strategy.RollingUpdate
	surge := 1 // the Cluster API default
	if ru.MaxSurge != nil {
		surge = *ru.MaxSurge
	}
	unavailable := 0 // the Cluster API default
	if ru.MaxUnavailable != nil {
		unavailable = *ru.MaxUnavailable
	}
	if surge != 0 || unavailable < 1 {
		t.Fatalf("c3-md rollout maxSurge %d maxUnavailable %d: want maxSurge 0 and maxUnavailable >= 1", surge, unavailable)
	}
}
