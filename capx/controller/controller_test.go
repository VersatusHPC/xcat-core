package controller

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/VersatusHPC/xcat-k8s/capx"
	v1 "github.com/VersatusHPC/xcat-k8s/capx/api/v1alpha1"
	"github.com/VersatusHPC/xcat-k8s/infra"
	"github.com/VersatusHPC/xcat-k8s/reserve"
)

var (
	k8s client.Client
	cfg *rest.Config
)

// TestMain starts a kube-apiserver and etcd from KUBEBUILDER_ASSETS
// (setup-envtest use -p path) with the XCATMachine CRDs and a Machine CRD.
func TestMain(m *testing.M) {
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{"../config/crd", "testdata"},
		ErrorIfCRDPathMissing: true,
	}
	var err error
	cfg, err = env.Start()
	if err != nil {
		fmt.Fprintln(os.Stderr, "envtest:", err)
		os.Exit(1)
	}
	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	_ = v1.AddToScheme(s)
	_ = apiextv1.AddToScheme(s)
	if k8s, err = client.New(cfg, client.Options{Scheme: s}); err != nil {
		fmt.Fprintln(os.Stderr, "client:", err)
		os.Exit(1)
	}
	code := m.Run()
	env.Stop()
	os.Exit(code)
}

// fakeInfra is the xCAT infrastructure API with nodes n1 and n2 in group compute.
// Every operation ends at once.
type fakeInfra struct {
	mu    sync.Mutex
	nodes []infra.Node
	res   map[string]string // node -> owner
	ops   []infra.Operation
	boot  map[string][]byte // node -> bootstrap data
	// bootFails leaves each provision Interrupted in the bootstrap step, and the node
	// reports the bootstrap Failed.
	bootFails bool
}

func newFake() *fakeInfra {
	return &fakeInfra{
		nodes: []infra.Node{
			{ID: "n1", IP: "10.0.0.1", Groups: []string{"compute"}},
			{ID: "n2", IP: "10.0.0.2", Groups: []string{"compute"}},
		},
		res: map[string]string{}, boot: map[string][]byte{},
	}
}

func (f *fakeInfra) ListNodes(_ context.Context, flt infra.Filter) ([]infra.Node, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []infra.Node
	for _, n := range f.nodes {
		if o, ok := f.res[n.ID]; ok {
			n.Reservation = &reserve.Reservation{Node: n.ID, Owner: o}
		}
		if flt.Available && n.Reservation != nil {
			continue
		}
		out = append(out, n)
	}
	return out, nil
}

func (f *fakeInfra) Reserve(_ context.Context, id, owner string, _ time.Duration) (reserve.Reservation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if o, ok := f.res[id]; ok && o != owner {
		return reserve.Reservation{}, infra.Errorf(infra.ReasonReservedByOther, id, "reserved by %s", o)
	}
	f.res[id] = owner
	return reserve.Reservation{Node: id, Owner: owner}, nil
}

func (f *fakeInfra) Release(_ context.Context, id, owner string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.res[id] == owner {
		delete(f.res, id)
	}
	return nil
}

func (f *fakeInfra) addOp(id, kind, owner string) infra.Operation {
	op := infra.Operation{ID: fmt.Sprintf("op-%d", len(f.ops)+1), Node: id, Kind: kind, Owner: owner, State: infra.Succeeded}
	f.ops = append(f.ops, op)
	return op
}

func (f *fakeInfra) ProvisionWithBootstrap(_ context.Context, id, image, owner string, b []byte) (infra.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.boot[id] = b
	op := f.addOp(id, "provision", owner)
	if f.bootFails {
		f.ops[len(f.ops)-1].State, f.ops[len(f.ops)-1].Step = infra.Interrupted, "bootstrap"
		op = f.ops[len(f.ops)-1]
	}
	return op, nil
}

func (f *fakeInfra) BootstrapState(_ context.Context, id string) (infra.BootstrapStatus, error) {
	if f.bootFails {
		return infra.BootstrapStatus{Node: id, State: infra.BootstrapFailed}, nil
	}
	return infra.BootstrapStatus{Node: id, State: infra.BootstrapSucceeded}, nil
}

func (f *fakeInfra) SetPower(_ context.Context, id string, s infra.PowerState, owner string) (infra.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addOp(id, "power-"+string(s), owner), nil
}

func (f *fakeInfra) GetOperation(_ context.Context, id string) (infra.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, op := range f.ops {
		if op.ID == id {
			return op, nil
		}
	}
	return infra.Operation{}, infra.Errorf(infra.ReasonNotFound, "", "no operation %s", id)
}

func (f *fakeInfra) ListOperations(_ context.Context, node string) ([]infra.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []infra.Operation
	for _, op := range f.ops {
		if op.Node == node {
			out = append(out, op)
		}
	}
	return out, nil
}

func (f *fakeInfra) kinds() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var k []string
	for _, op := range f.ops {
		k = append(k, op.Kind+" "+op.Node)
	}
	return k
}

type world struct {
	t    *testing.T
	ctx  context.Context
	ns   string
	f    *fakeInfra
	r    *Reconciler
	name string
}

var nsSeq int

// newWorld makes a namespace with a Machine "m1" of cluster "c1" and its XCATMachine.
// The Machine names the bootstrap Secret only when secret is set.
func newWorld(t *testing.T, secret string, owned bool) *world {
	nsSeq++
	w := &world{t: t, ctx: context.Background(), ns: fmt.Sprintf("t%d", nsSeq), f: newFake(), name: "m1"}
	w.r = &Reconciler{Client: k8s, Capx: &capx.Reconciler{Infra: w.f, TTL: time.Minute, Poll: time.Second}}
	must(t, k8s.Create(w.ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: w.ns}}))
	m := &unstructured.Unstructured{}
	m.SetAPIVersion("cluster.x-k8s.io/v1beta2")
	m.SetKind("Machine")
	m.SetNamespace(w.ns)
	m.SetName("m1")
	m.SetLabels(map[string]string{"cluster.x-k8s.io/cluster-name": "c1"})
	spec := map[string]any{"clusterName": "c1", "bootstrap": map[string]any{}}
	if secret != "" {
		spec["bootstrap"] = map[string]any{"dataSecretName": "m1-bootstrap"}
		must(t, k8s.Create(w.ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: w.ns, Name: "m1-bootstrap"},
			Data:       map[string][]byte{"value": []byte(secret), "format": []byte("cloud-config")},
		}))
	}
	must(t, unstructured.SetNestedField(m.Object, spec, "spec"))
	must(t, k8s.Create(w.ctx, m))
	xm := &v1.XCATMachine{
		ObjectMeta: metav1.ObjectMeta{Namespace: w.ns, Name: "m1"},
		Spec:       v1.XCATMachineSpec{OSImage: "img-capx", NodeSelector: v1.NodeSelector{Groups: []string{"compute"}}},
	}
	if owned {
		xm.OwnerReferences = []metav1.OwnerReference{{APIVersion: "cluster.x-k8s.io/v1beta2", Kind: "Machine", Name: "m1", UID: m.GetUID()}}
	}
	must(t, k8s.Create(w.ctx, xm))
	return w
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// run calls Reconcile n times, as the requeues would.
func (w *world) run(n int) {
	w.t.Helper()
	for i := 0; i < n; i++ {
		if _, err := w.r.Reconcile(w.ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: w.ns, Name: w.name}}); err != nil {
			w.t.Fatalf("reconcile %d: %v", i, err)
		}
	}
}

func (w *world) get() *v1.XCATMachine {
	w.t.Helper()
	xm := &v1.XCATMachine{}
	must(w.t, k8s.Get(w.ctx, types.NamespacedName{Namespace: w.ns, Name: w.name}, xm))
	return xm
}

// The Cluster API contract: the provider sets spec.providerID and
// status.initialization.provisioned, and the Machine controller does the rest.
func TestMachineGetsANodeAndTheProviderID(t *testing.T) {
	w := newWorld(t, "#cloud-config\nruncmd: [kubeadm join]\n", true)
	w.run(4)
	xm := w.get()
	if xm.Spec.ProviderID != "xcat:///n1" {
		t.Fatalf("spec.providerID %q, status %+v", xm.Spec.ProviderID, xm.Status)
	}
	if p := xm.Status.Initialization.Provisioned; p == nil || !*p || !xm.Status.Ready {
		t.Fatalf("status %+v", xm.Status)
	}
	if len(xm.Status.Addresses) != 1 || xm.Status.Addresses[0] != (v1.MachineAddress{Type: "InternalIP", Address: "10.0.0.1"}) {
		t.Fatalf("addresses %+v", xm.Status.Addresses)
	}
	if string(w.f.boot["n1"]) != "#cloud-config\nruncmd: [kubeadm join]\n" {
		t.Fatalf("bootstrap data %q", w.f.boot["n1"])
	}
	if w.f.res["n1"] != "capx/"+w.ns+"/c1/m1/"+string(xm.UID) {
		t.Fatalf("reservations %v", w.f.res)
	}
	if !hasFinalizer(xm) {
		t.Fatalf("finalizers %v", xm.Finalizers)
	}
}

// Until the bootstrap provider wrote the Secret, the machine holds its node and waits.
func TestMachineWaitsForTheBootstrapData(t *testing.T) {
	w := newWorld(t, "", true)
	w.run(3)
	xm := w.get()
	if xm.Status.Phase != capx.PhaseWaiting || xm.Status.Node != "n1" || xm.Spec.ProviderID != "" {
		t.Fatalf("spec %+v status %+v", xm.Spec, xm.Status)
	}
	if k := w.f.kinds(); len(k) != 0 {
		t.Fatalf("operations %v", k)
	}
	if !hasFinalizer(xm) {
		t.Fatalf("finalizers %v", xm.Finalizers)
	}
}

// The Cluster API contract: an infrastructure machine with no owner Machine yet is
// not acted on.
func TestMachineWithoutOwnerIsLeftAlone(t *testing.T) {
	w := newWorld(t, "#cloud-config\n", false)
	w.run(2)
	xm := w.get()
	if len(w.f.res) != 0 || hasFinalizer(xm) || xm.Status.Phase != "" {
		t.Fatalf("reservations %v finalizers %v status %+v", w.f.res, xm.Finalizers, xm.Status)
	}
}

// Delete powers the node off, releases it, and then the finalizer goes.
func TestDeletedMachineReleasesItsNode(t *testing.T) {
	w := newWorld(t, "#cloud-config\n", true)
	w.run(4)
	must(t, k8s.Delete(w.ctx, w.get()))
	w.run(4)
	err := k8s.Get(w.ctx, types.NamespacedName{Namespace: w.ns, Name: w.name}, &v1.XCATMachine{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("XCATMachine still there: %v", err)
	}
	if k := w.f.kinds(); len(k) != 2 || k[1] != "power-off n1" {
		t.Fatalf("operations %v", k)
	}
	if len(w.f.res) != 0 {
		t.Fatalf("reservations %v", w.f.res)
	}
}

// racingClient changes the XCATMachine on the server after each Get, as another
// writer (the Machine controller, kubectl label) does between a read and a write.
type racingClient struct {
	client.Client
	n int
}

func (c *racingClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := c.Client.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	if _, ok := obj.(*v1.XCATMachine); ok {
		c.n++
		other := &v1.XCATMachine{}
		if err := c.Client.Get(ctx, key, other); err != nil {
			return err
		}
		other.Labels = map[string]string{"other-writer": fmt.Sprint(c.n)}
		return c.Client.Update(ctx, other)
	}
	return nil
}

// A write from another client between the read and the write must not fail the
// reconcile: the controller patches the fields it owns.
func TestConcurrentChangeDoesNotFailTheReconcile(t *testing.T) {
	w := newWorld(t, "#cloud-config\n", true)
	w.r.Client = &racingClient{Client: k8s}
	w.run(4)
	xm := w.get()
	if xm.Spec.ProviderID != "xcat:///n1" || !xm.Status.Ready || !hasFinalizer(xm) {
		t.Fatalf("spec %+v status %+v finalizers %v", xm.Spec, xm.Status, xm.Finalizers)
	}
	if xm.Labels["other-writer"] == "" {
		t.Fatalf("the other writer did not run: labels %v", xm.Labels)
	}
}

func hasFinalizer(xm *v1.XCATMachine) bool {
	for _, f := range xm.Finalizers {
		if f == v1.Finalizer {
			return true
		}
	}
	return false
}

// warnings records the warnings that the API server sends with each response.
type warnings struct {
	mu   sync.Mutex
	text []string
}

func (w *warnings) HandleWarningHeader(code int, agent string, text string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.text = append(w.text, text)
}

// The API server warns about a finalizer name without a path on every write of an
// XCATMachine. The finalizer must not draw that warning.
func TestFinalizerDrawsNoAPIWarning(t *testing.T) {
	w := newWorld(t, "#cloud-config\n", true)
	rec := &warnings{}
	c := rest.CopyConfig(cfg)
	c.WarningHandler = rec
	wc, err := client.New(c, client.Options{Scheme: k8s.Scheme()})
	must(t, err)
	w.r.Client = wc
	w.run(4)
	if xm := w.get(); !hasFinalizer(xm) {
		t.Fatalf("finalizers %v", xm.Finalizers)
	}
	for _, s := range rec.text {
		if strings.Contains(s, "finalizer") {
			t.Fatalf("API warning: %s", s)
		}
	}
}

// An XCATMachine written by an older capx carries the old finalizer name. The
// controller replaces it, so the object keeps exactly one capx finalizer.
func TestOldFinalizerIsReplaced(t *testing.T) {
	w := newWorld(t, "#cloud-config\n", true)
	xm := w.get()
	xm.Finalizers = []string{v1.LegacyFinalizer, "other.example.com/keep"}
	must(t, k8s.Update(w.ctx, xm))
	w.run(4)
	xm = w.get()
	if len(xm.Finalizers) != 2 || xm.Finalizers[0] != "other.example.com/keep" || xm.Finalizers[1] != v1.Finalizer {
		t.Fatalf("finalizers %v", xm.Finalizers)
	}
	if !xm.Status.Ready {
		t.Fatalf("status %+v", xm.Status)
	}
}

// A machine deleted while it carries only the old finalizer still releases its node.
func TestDeletedMachineWithOldFinalizerReleasesItsNode(t *testing.T) {
	w := newWorld(t, "#cloud-config\n", true)
	w.run(4)
	xm := w.get()
	xm.Finalizers = []string{v1.LegacyFinalizer}
	must(t, k8s.Update(w.ctx, xm))
	must(t, k8s.Delete(w.ctx, w.get()))
	w.run(4)
	err := k8s.Get(w.ctx, types.NamespacedName{Namespace: w.ns, Name: w.name}, &v1.XCATMachine{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("XCATMachine still there: %v", err)
	}
	if k := w.f.kinds(); len(k) != 2 || k[1] != "power-off n1" {
		t.Fatalf("operations %v", k)
	}
	if len(w.f.res) != 0 {
		t.Fatalf("reservations %v", w.f.res)
	}
}

func (f *fakeInfra) provisions() int {
	n := 0
	for _, k := range f.kinds() {
		if strings.HasPrefix(k, "provision ") {
			n++
		}
	}
	return n
}

// The control-plane label of the Machine decides what capx does with a bootstrap that a
// restart of the infrastructure API stopped: a worker installs again, a control plane
// fails, because kubeadm can have added an etcd member.
func TestInterruptedBootstrapOfAControlPlaneFailsTheMachine(t *testing.T) {
	for _, cp := range []bool{false, true} {
		w := newWorld(t, "#cloud-config\n", true)
		w.f.bootFails = true
		if cp {
			m := &unstructured.Unstructured{}
			m.SetAPIVersion("cluster.x-k8s.io/v1beta2")
			m.SetKind("Machine")
			must(t, k8s.Get(w.ctx, types.NamespacedName{Namespace: w.ns, Name: "m1"}, m))
			l := m.GetLabels()
			l["cluster.x-k8s.io/control-plane"] = ""
			m.SetLabels(l)
			must(t, k8s.Update(w.ctx, m))
		}
		w.run(4)
		xm := w.get()
		switch {
		case cp && (xm.Status.Phase != capx.PhaseFailed || !strings.Contains(xm.Status.FailureMessage, "etcd member") || w.f.provisions() != 1):
			t.Fatalf("control plane: status %+v provisions %d", xm.Status, w.f.provisions())
		case !cp && (w.f.provisions() < 2 || strings.Contains(xm.Status.FailureMessage, "etcd member")):
			t.Fatalf("worker: status %+v provisions %d", xm.Status, w.f.provisions())
		}
	}
}
