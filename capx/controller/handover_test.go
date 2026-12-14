package controller

import (
	"fmt"
	"testing"
	"time"

	coordv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	ctrl "sigs.k8s.io/controller-runtime"

	v1 "github.com/VersatusHPC/xcat-k8s/capx/api/v1alpha1"
)

// The envtest API server is also the workload cluster: the Secret c1-kubeconfig points
// at it. Each test uses its own Lease and node names.
type vipWorld struct {
	*world
	lease, old, new string
	clock           time.Time
}

func kubeconfig(t *testing.T) []byte {
	c := clientcmdapi.NewConfig()
	c.Clusters["w"] = &clientcmdapi.Cluster{Server: cfg.Host, CertificateAuthorityData: cfg.CAData}
	c.AuthInfos["w"] = &clientcmdapi.AuthInfo{ClientCertificateData: cfg.CertData, ClientKeyData: cfg.KeyData}
	c.Contexts["w"] = &clientcmdapi.Context{Cluster: "w", AuthInfo: "w"}
	c.CurrentContext = "w"
	b, err := clientcmd.Write(*c)
	must(t, err)
	return b
}

// cpNode makes a Ready control-plane node and its Ready VIP pod kube-vip-<name>.
func (w *vipWorld) cpNode(name string) {
	t := w.t
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"node-role.kubernetes.io/control-plane": ""}}}
	must(t, k8s.Create(w.ctx, n))
	// Nodes are cluster-wide: a node left by one test would be a VIP target in the next.
	t.Cleanup(func() { _ = k8s.Delete(w.ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}}) })
	n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
	must(t, k8s.Status().Update(w.ctx, n))
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: w.ns, Name: "kube-vip-" + name},
		Spec:       corev1.PodSpec{NodeName: name, Containers: []corev1.Container{{Name: "kube-vip", Image: "kube-vip"}}},
	}
	must(t, k8s.Create(w.ctx, p))
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	must(t, k8s.Status().Update(w.ctx, p))
}

// newVIPWorld: Machine m1 is the control plane on node old, which holds the VIP Lease
// since an hour. withLease sets controlPlaneVIPLease on the XCATCluster.
func newVIPWorld(t *testing.T, withLease bool, others ...string) *vipWorld {
	w := &vipWorld{world: newWorld(t, "#cloud-config", true)}
	w.lease, w.old = "vip-"+w.ns, w.ns+"-old"
	w.clock = time.Now().Truncate(time.Second)
	w.r.Now = func() time.Time { return w.clock }
	cl := &unstructured.Unstructured{}
	cl.SetAPIVersion("cluster.x-k8s.io/v1beta2")
	cl.SetKind("Cluster")
	cl.SetNamespace(w.ns)
	cl.SetName("c1")
	must(t, unstructured.SetNestedField(cl.Object, map[string]any{
		"infrastructureRef": map[string]any{"apiGroup": "infrastructure.cluster.x-k8s.io", "kind": "XCATCluster", "name": "xc1"},
	}, "spec"))
	must(t, k8s.Create(w.ctx, cl))
	xc := &v1.XCATCluster{ObjectMeta: metav1.ObjectMeta{Namespace: w.ns, Name: "xc1"}}
	if withLease {
		xc.Spec.ControlPlaneVIPLease = v1.LeaseRef{Namespace: w.ns, Name: w.lease, Pod: "kube-vip"}
	}
	must(t, k8s.Create(w.ctx, xc))
	must(t, k8s.Create(w.ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: w.ns, Name: "c1-kubeconfig"},
		Data:       map[string][]byte{"value": kubeconfig(t)},
	}))
	w.cpNode(w.old)
	for _, o := range others {
		w.cpNode(w.ns + "-" + o)
	}
	acq := metav1.NewMicroTime(w.clock.Add(-time.Hour))
	d := int32(5)
	must(t, k8s.Create(w.ctx, &coordv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Namespace: w.ns, Name: w.lease},
		Spec:       coordv1.LeaseSpec{HolderIdentity: &w.old, LeaseDurationSeconds: &d, AcquireTime: &acq, RenewTime: &acq},
	}))
	m := w.machine()
	m.SetLabels(map[string]string{"cluster.x-k8s.io/cluster-name": "c1", "cluster.x-k8s.io/control-plane": ""})
	m.SetFinalizers([]string{"test/keep"}) // the Machine stays while it is deleted
	must(t, unstructured.SetNestedField(m.Object, w.old, "status", "nodeRef", "name"))
	must(t, k8s.Update(w.ctx, m))
	return w
}

func (w *vipWorld) machine() *unstructured.Unstructured {
	m := &unstructured.Unstructured{}
	m.SetAPIVersion("cluster.x-k8s.io/v1beta2")
	m.SetKind("Machine")
	must(w.t, k8s.Get(w.ctx, types.NamespacedName{Namespace: w.ns, Name: "m1"}, m))
	return m
}

func (w *vipWorld) hooked() bool {
	_, ok := w.machine().GetAnnotations()[HandoverHook]
	return ok
}

func (w *vipWorld) holder() string {
	l := &coordv1.Lease{}
	must(w.t, k8s.Get(w.ctx, types.NamespacedName{Namespace: w.ns, Name: w.lease}, l))
	return *l.Spec.HolderIdentity
}

func (w *vipWorld) deleteMachine() {
	must(w.t, k8s.Delete(w.ctx, w.machine()))
	if w.machine().GetDeletionTimestamp() == nil {
		w.t.Fatal("machine has no deletionTimestamp")
	}
}

func TestControlPlaneMachineGetsTheHandoverHook(t *testing.T) {
	w := newVIPWorld(t, true, "new")
	w.run(1)
	if !w.hooked() {
		t.Fatalf("control-plane machine of a cluster with a VIP Lease: want annotation %s", HandoverHook)
	}
}

func TestNoHookWithoutAVIPLease(t *testing.T) {
	w := newVIPWorld(t, false, "new")
	w.run(1)
	if w.hooked() {
		t.Fatal("no controlPlaneVIPLease on the XCATCluster: want no hook")
	}
}

func TestDeletedControlPlaneHandsTheVIPOver(t *testing.T) {
	w := newVIPWorld(t, true, "new")
	w.run(1)
	w.deleteMachine()
	w.run(1)
	if h := w.holder(); h != w.ns+"-new" {
		t.Fatalf("lease holder after the handover: want %s-new, got %s", w.ns, h)
	}
	if !w.hooked() {
		t.Fatal("hook removed in the same second as the handover: the old holder can still hold the VIP")
	}
	w.clock = w.clock.Add(6 * time.Second)
	w.run(1)
	if w.hooked() {
		t.Fatal("6 s after the handover of a 5 s lease: want the hook removed")
	}
	// The XCATMachine is not deleted yet: capx must not power the node off before the hook.
	if k := w.f.kinds(); fmt.Sprint(k) != "[provision n1]" {
		t.Fatalf("operations: want [provision n1], got %v", k)
	}
}

func TestLastControlPlaneDoesNotBlockTheDelete(t *testing.T) {
	w := newVIPWorld(t, true)
	w.run(1)
	w.deleteMachine()
	w.run(1)
	if w.hooked() {
		t.Fatal("no other control plane: want the hook removed")
	}
	if h := w.holder(); h != w.old {
		t.Fatalf("no target: want the Lease unchanged, got holder %s", h)
	}
}

func TestUnreachableWorkloadClusterGivesUpAfterTheTimeout(t *testing.T) {
	w := newVIPWorld(t, true, "new")
	w.run(1)
	s := &corev1.Secret{}
	must(t, k8s.Get(w.ctx, types.NamespacedName{Namespace: w.ns, Name: "c1-kubeconfig"}, s))
	must(t, k8s.Delete(w.ctx, s))
	w.deleteMachine()
	_, _ = w.r.Reconcile(w.ctx, w.req())
	if !w.hooked() {
		t.Fatal("no kubeconfig yet, inside the timeout: want the hook kept")
	}
	w.clock = w.machine().GetDeletionTimestamp().Add(HandoverTimeout + time.Second)
	w.run(1)
	if w.hooked() {
		t.Fatal("after HandoverTimeout: want the hook removed")
	}
}

func (w *vipWorld) req() ctrl.Request {
	return ctrl.Request{NamespacedName: types.NamespacedName{Namespace: w.ns, Name: w.name}}
}
