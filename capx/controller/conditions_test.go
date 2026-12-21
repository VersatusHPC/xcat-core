package controller

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/VersatusHPC/xcat-k8s/capx"
)

// raw reads the XCATMachine as the Cluster API Machine controller does: unstructured,
// after the API server pruned the fields the CRD does not declare.
func (w *world) raw() *unstructured.Unstructured {
	w.t.Helper()
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("infrastructure.cluster.x-k8s.io/v1alpha1")
	u.SetKind("XCATMachine")
	must(w.t, k8s.Get(w.ctx, types.NamespacedName{Namespace: w.ns, Name: w.name}, u))
	return u
}

// ready returns the Ready condition at status.conditions, the path that Cluster API
// v1.15 mirrors into the Machine InfrastructureReady condition.
func ready(t *testing.T, u *unstructured.Unstructured) map[string]any {
	t.Helper()
	cs, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, c := range cs {
		m, _ := c.(map[string]any)
		if m["type"] == "Ready" {
			return m
		}
	}
	t.Fatalf("no Ready condition in status %v", u.Object["status"])
	return nil
}

func TestReadyConditionFollowsThePhase(t *testing.T) {
	w := newWorld(t, "", true)
	w.run(3)
	c := ready(t, w.raw())
	if c["status"] != "False" || c["reason"] != capx.PhaseWaiting {
		t.Fatalf("waiting machine: %v", c)
	}

	w = newWorld(t, "#cloud-config\n", true)
	w.run(4)
	c = ready(t, w.raw())
	if c["status"] != "True" || c["reason"] != capx.PhaseProvisioned {
		t.Fatalf("provisioned machine: %v", c)
	}
}

// A failed machine must reach the Machine: the Ready condition carries the reason and
// message, and status.deprecated.v1beta1 carries the terminal failure of the v1beta2
// contract. status.failureReason alone is not read by Cluster API v1.15.
func TestFailedMachineReportsTheFailureWhereClusterAPIReadsIt(t *testing.T) {
	w := newWorld(t, "#cloud-config\n", true)
	w.f.bootFails = true
	w.controlPlane()
	w.run(4)
	u := w.raw()
	c := ready(t, u)
	if c["status"] != "False" || c["reason"] != "ProvisionFailed" || !strings.Contains(c["message"].(string), "etcd member") {
		t.Fatalf("Ready %v", c)
	}
	r, _, _ := unstructured.NestedString(u.Object, "status", "deprecated", "v1beta1", "failureReason")
	m, _, _ := unstructured.NestedString(u.Object, "status", "deprecated", "v1beta1", "failureMessage")
	if r != "ProvisionFailed" || !strings.Contains(m, "etcd member") {
		t.Fatalf("deprecated.v1beta1 %q %q, status %v", r, m, u.Object["status"])
	}
}

// A MachineHealthCheck counts its timeout from lastTransitionTime, so a reconcile that
// keeps the status must keep the time.
func TestReadyConditionKeepsItsTransitionTime(t *testing.T) {
	now := time.Date(2026, 12, 21, 5, 0, 0, 0, time.UTC)
	w := newWorld(t, "", true)
	w.r.Now = func() time.Time { return now }
	w.run(3)
	first := ready(t, w.raw())["lastTransitionTime"]
	now = now.Add(time.Hour)
	w.run(2)
	if again := ready(t, w.raw())["lastTransitionTime"]; again != first || first != "2026-12-21T05:00:00Z" {
		t.Fatalf("lastTransitionTime %v then %v", first, again)
	}
	must(t, k8s.Create(w.ctx, secretFor(w)))
	setSecret(w)
	w.run(4)
	if c := ready(t, w.raw()); c["status"] != "True" || c["lastTransitionTime"] != "2026-12-21T06:00:00Z" {
		t.Fatalf("after provision: %v", c)
	}
}

// controlPlane gives the Machine the control-plane label.
func (w *world) controlPlane() {
	w.t.Helper()
	m := w.machine()
	l := m.GetLabels()
	l["cluster.x-k8s.io/control-plane"] = ""
	m.SetLabels(l)
	must(w.t, k8s.Update(w.ctx, m))
}

func (w *world) machine() *unstructured.Unstructured {
	w.t.Helper()
	m := &unstructured.Unstructured{}
	m.SetAPIVersion("cluster.x-k8s.io/v1beta2")
	m.SetKind("Machine")
	must(w.t, k8s.Get(w.ctx, types.NamespacedName{Namespace: w.ns, Name: "m1"}, m))
	return m
}

func secretFor(w *world) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: w.ns, Name: "m1-bootstrap"},
		Data:       map[string][]byte{"value": []byte("#cloud-config\n")},
	}
}

// setSecret names the bootstrap Secret on the Machine, as the bootstrap provider does.
func setSecret(w *world) {
	w.t.Helper()
	m := w.machine()
	must(w.t, unstructured.SetNestedField(m.Object, "m1-bootstrap", "spec", "bootstrap", "dataSecretName"))
	must(w.t, k8s.Update(w.ctx, m))
}
