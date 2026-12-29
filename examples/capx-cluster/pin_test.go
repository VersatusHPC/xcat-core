package capxcluster

import (
	"encoding/json"
	"os"
	"testing"

	jsonpatch "github.com/evanphx/json-patch/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The guide applies pin-cp.json with `kubectl patch --type merge` to every Deployment that
// `clusterctl init` installs. A pool node is reinstalled by capx, so a controller there
// stops with it.

var (
	controlPlane = corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "cp", Labels: map[string]string{
			"kubernetes.io/os": "linux", "node-role.kubernetes.io/control-plane": ""}},
		Spec: corev1.NodeSpec{Taints: []corev1.Taint{{
			Key: "node-role.kubernetes.io/control-plane", Effect: corev1.TaintEffectNoSchedule}}},
	}
	poolNode = corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "w2", Labels: map[string]string{"kubernetes.io/os": "linux"}},
	}
)

// clusterctlPods are the pod specs of the cert-manager v1.21.3 and Cluster API v1.15.0
// release manifests that clusterctl installed on xcat141.
var clusterctlPods = map[string]corev1.PodSpec{
	"cert-manager": {NodeSelector: map[string]string{"kubernetes.io/os": "linux"}},
	"capi-controller-manager": {Tolerations: []corev1.Toleration{
		{Key: "node-role.kubernetes.io/master", Effect: corev1.TaintEffectNoSchedule},
		{Key: "node-role.kubernetes.io/control-plane", Effect: corev1.TaintEffectNoSchedule}}},
}

// fits is the node selector and taint part of the scheduler filter.
func fits(p corev1.PodSpec, n corev1.Node) bool {
	for k, v := range p.NodeSelector {
		if got, ok := n.Labels[k]; !ok || got != v {
			return false
		}
	}
	for _, taint := range n.Spec.Taints {
		if taint.Effect == corev1.TaintEffectPreferNoSchedule {
			continue
		}
		ok := false
		for _, tol := range p.Tolerations {
			if tolerates(tol, taint) {
				ok = true
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

func tolerates(tol corev1.Toleration, taint corev1.Taint) bool {
	if tol.Effect != "" && tol.Effect != taint.Effect {
		return false
	}
	if tol.Key == "" {
		return tol.Operator == corev1.TolerationOpExists
	}
	if tol.Key != taint.Key {
		return false
	}
	return tol.Operator == corev1.TolerationOpExists || tol.Value == taint.Value
}

func pinned(t *testing.T, p corev1.PodSpec) corev1.PodSpec {
	t.Helper()
	patch, err := os.ReadFile("pin-cp.json")
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := json.Marshal(map[string]any{"spec": map[string]any{"template": map[string]any{"spec": p}}})
	out, err := jsonpatch.MergePatch(doc, patch)
	if err != nil {
		t.Fatalf("pin-cp.json: %v", err)
	}
	var d struct {
		Spec struct {
			Template struct {
				Spec corev1.PodSpec `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(out, &d); err != nil {
		t.Fatal(err)
	}
	return d.Spec.Template.Spec
}

func TestPinKeepsClusterAPIControllersOffPoolNodes(t *testing.T) {
	for name, p := range clusterctlPods {
		if !fits(p, poolNode) {
			t.Fatalf("%s: fixture does not reach a pool node; the test measures nothing", name)
		}
		got := pinned(t, p)
		if fits(got, poolNode) {
			t.Errorf("%s: after pin-cp.json the pod still fits pool node %s", name, poolNode.Name)
		}
		if !fits(got, controlPlane) {
			t.Errorf("%s: after pin-cp.json the pod does not fit the tainted control plane", name)
		}
		for k, v := range p.NodeSelector {
			if got.NodeSelector[k] != v {
				t.Errorf("%s: pin-cp.json dropped nodeSelector %s=%s", name, k, v)
			}
		}
	}
}
