package capxcluster

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

// A capx install took 9 to 11 min on xcat141. nodeStartupTimeoutSeconds counts from the
// machine creation, so a shorter value replaces a machine during its install (the default
// 600 did that in the F12 lab).
const longestInstallSeconds = 15 * 60

type mhc struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		ClusterName string `json:"clusterName"`
		Selector    struct {
			MatchLabels map[string]string `json:"matchLabels"`
		} `json:"selector"`
		Checks struct {
			NodeStartupTimeoutSeconds *int `json:"nodeStartupTimeoutSeconds"`
			UnhealthyNodeConditions   []struct {
				Type           string `json:"type"`
				Status         string `json:"status"`
				TimeoutSeconds int    `json:"timeoutSeconds"`
			} `json:"unhealthyNodeConditions"`
			UnhealthyExpressions []struct {
				Expression string `json:"expression"`
				Message    string `json:"message"`
			} `json:"unhealthyExpressions"`
		} `json:"checks"`
	} `json:"spec"`
}

func healthChecks(t *testing.T, file string) []mhc {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var out []mhc
	dec := k8syaml.NewYAMLReader(bufioReader(b))
	for {
		doc, err := dec.Read()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		var m mhc
		if err := yaml.Unmarshal(doc, &m); err == nil && m.Kind == "MachineHealthCheck" {
			out = append(out, m)
		}
	}
}

// c3 can move its control plane, so a control plane that capx failed is replaced by KCP.
func TestC3ReplacesAControlPlaneThatCapxFailed(t *testing.T) {
	for _, m := range healthChecks(t, "c3.yaml") {
		if _, cp := m.Spec.Selector.MatchLabels["cluster.x-k8s.io/control-plane"]; !cp || m.Spec.ClusterName != "c3" {
			continue
		}
		for _, e := range m.Spec.Checks.UnhealthyExpressions {
			if strings.Contains(e.Expression, `"InfrastructureReady", "False", "ProvisionFailed"`) {
				return
			}
		}
	}
	t.Fatal("c3.yaml: no MachineHealthCheck on the c3 control plane checks InfrastructureReady False/ProvisionFailed")
}

// c3Workers returns the MachineHealthChecks that select the c3-md workers.
func c3Workers(t *testing.T) []mhc {
	var out []mhc
	for _, m := range healthChecks(t, "c3.yaml") {
		if m.Spec.ClusterName == "c3" && m.Spec.Selector.MatchLabels["cluster.x-k8s.io/deployment-name"] == "c3-md" {
			out = append(out, m)
		}
	}
	return out
}

// The MachineSet of c3-md replaces a worker that capx failed.
func TestC3ReplacesAWorkerThatCapxFailed(t *testing.T) {
	for _, m := range c3Workers(t) {
		for _, e := range m.Spec.Checks.UnhealthyExpressions {
			if strings.Contains(e.Expression, `"InfrastructureReady", "False", "ProvisionFailed"`) {
				return
			}
		}
	}
	t.Fatal("c3.yaml: no MachineHealthCheck on the c3-md workers checks InfrastructureReady False/ProvisionFailed")
}

// The MachineSet of c3-md replaces a worker whose kubelet stops answering (node powered off).
func TestC3ReplacesAWorkerThatStopsAnswering(t *testing.T) {
	for _, m := range c3Workers(t) {
		for _, c := range m.Spec.Checks.UnhealthyNodeConditions {
			if c.Type == "Ready" && c.Status == "Unknown" && c.TimeoutSeconds > 0 {
				return
			}
		}
	}
	t.Fatal("c3.yaml: no MachineHealthCheck on the c3-md workers checks node Ready Unknown")
}

// Every example MachineHealthCheck outlasts an install and carries the message the API requires.
func TestExampleHealthChecksOutlastAnInstall(t *testing.T) {
	files, _ := filepath.Glob("*.yaml")
	n := 0
	for _, f := range files {
		for _, m := range healthChecks(t, f) {
			n++
			to := 600 // the Cluster API default
			if m.Spec.Checks.NodeStartupTimeoutSeconds != nil {
				to = *m.Spec.Checks.NodeStartupTimeoutSeconds
			}
			if to <= longestInstallSeconds {
				t.Errorf("%s %s: nodeStartupTimeoutSeconds %d must exceed %d", f, m.Metadata.Name, to, longestInstallSeconds)
			}
			for _, e := range m.Spec.Checks.UnhealthyExpressions {
				if e.Message == "" {
					t.Errorf("%s %s: unhealthyExpressions %q has no message; the API refuses it", f, m.Metadata.Name, e.Expression)
				}
			}
		}
	}
	if n == 0 {
		t.Fatal("no MachineHealthCheck in the examples")
	}
}
