package controller

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	coordv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/VersatusHPC/xcat-k8s/capx"
	v1 "github.com/VersatusHPC/xcat-k8s/capx/api/v1alpha1"
	"github.com/VersatusHPC/xcat-k8s/infra"
)

const managerManifest = "../config/manager/capx-controller.yaml"

// manifest reads the capx-controller manifest: every object, and the Deployment.
func manifest(t *testing.T) (objs []*unstructured.Unstructured, dep *unstructured.Unstructured) {
	t.Helper()
	b, err := os.ReadFile(managerManifest)
	must(t, err)
	for _, doc := range bytes.Split(b, []byte("\n---\n")) {
		u := &unstructured.Unstructured{}
		must(t, yaml.Unmarshal(doc, &u.Object))
		if len(u.Object) == 0 {
			continue
		}
		if u.GetKind() == "Deployment" {
			dep = u
		}
		objs = append(objs, u)
	}
	if dep == nil {
		t.Fatalf("%s: no Deployment", managerManifest)
	}
	return objs, dep
}

// asServiceAccount applies the manifest, except the Deployment, and returns a config
// that acts as the ServiceAccount of the Deployment.
func asServiceAccount(t *testing.T, ctx context.Context) *rest.Config {
	objs, dep := manifest(t)
	for _, u := range objs {
		if u.GetKind() == "Deployment" {
			continue
		}
		if err := k8s.Create(ctx, u); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatalf("create %s %s: %v", u.GetKind(), u.GetName(), err)
		}
	}
	sa, _, _ := unstructured.NestedString(dep.Object, "spec", "template", "spec", "serviceAccountName")
	if sa == "" || dep.GetNamespace() != LeaderElectionNamespace {
		t.Fatalf("Deployment %s/%s: serviceAccountName %q", dep.GetNamespace(), dep.GetName(), sa)
	}
	c := rest.CopyConfig(cfg)
	c.Impersonate = rest.ImpersonationConfig{
		UserName: "system:serviceaccount:" + dep.GetNamespace() + ":" + sa,
		Groups:   []string{"system:serviceaccounts", "system:serviceaccounts:" + dep.GetNamespace(), "system:authenticated"},
	}
	return c
}

// eventually waits up to 30 s for ok.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("after 30 s: %s", what)
}

// The capx-controller Deployment runs the manager of cmd/capx-controller as its own
// ServiceAccount. With the rights of the manifest, the manager takes the leader Lease,
// provisions a machine with its bootstrap data, puts the VIP hook on a control-plane
// Machine and provisions an XCATCluster. On stop it gives the Lease up, so another
// replica takes over at once.
func TestManagerRunsAsItsServiceAccount(t *testing.T) {
	w := newVIPWorld(t, true, "new")
	xc := &v1.XCATCluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: w.ns, Name: "owned",
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "cluster.x-k8s.io/v1beta2", Kind: "Cluster", Name: "c1", UID: "u-c1"}}},
		Spec: v1.XCATClusterSpec{ControlPlaneEndpoint: v1.APIEndpoint{Host: "192.0.2.10", Port: 6443}},
	}
	must(t, k8s.Create(w.ctx, xc))
	// The manager also reconciles the machines that other tests left, and they take nodes.
	for i := 3; i <= 40; i++ {
		w.f.nodes = append(w.f.nodes, infra.Node{ID: fmt.Sprintf("n%d", i), IP: fmt.Sprintf("10.0.0.%d", i), Groups: []string{"compute"}})
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sc, err := Scheme()
	must(t, err)
	opts := Options(sc, true)
	skip := true
	opts.Controller.SkipNameValidation = &skip
	mgr, err := ctrl.NewManager(asServiceAccount(t, ctx), opts)
	must(t, err)
	must(t, Setup(mgr, &capx.Reconciler{Infra: w.f, TTL: time.Minute, Poll: time.Second}))
	done := make(chan error, 1)
	go func() { done <- mgr.Start(ctx) }()

	lease := types.NamespacedName{Namespace: LeaderElectionNamespace, Name: opts.LeaderElectionID}
	holder := func() string {
		l := &coordv1.Lease{}
		if err := k8s.Get(w.ctx, lease, l); err != nil || l.Spec.HolderIdentity == nil {
			return ""
		}
		return *l.Spec.HolderIdentity
	}
	eventually(t, "no leader Lease "+lease.String(), func() bool { return holder() != "" })
	// kubectl -n capx-system get events names the replica that leads.
	eventually(t, "no LeaderElection event in "+LeaderElectionNamespace, func() bool {
		ev := &corev1.EventList{}
		if err := k8s.List(w.ctx, ev, client.InNamespace(LeaderElectionNamespace)); err != nil {
			return false
		}
		for _, e := range ev.Items {
			if e.Reason == "LeaderElection" && strings.Contains(e.Message, holder()) {
				return true
			}
		}
		return false
	})
	eventually(t, "XCATMachine not Ready", func() bool {
		xm := w.get()
		return xm.Status.Node != "" && xm.Spec.ProviderID == "xcat:///"+xm.Status.Node && xm.Status.Ready
	})
	node := w.get().Status.Node
	w.f.mu.Lock()
	boot := string(w.f.boot[node])
	w.f.mu.Unlock()
	if boot != "#cloud-config" {
		t.Fatalf("node %s provisioned with bootstrap data %q", node, boot)
	}
	eventually(t, "control-plane Machine has no VIP hook", w.hooked)
	eventually(t, "XCATCluster not provisioned", func() bool {
		got := &v1.XCATCluster{}
		return k8s.Get(w.ctx, types.NamespacedName{Namespace: w.ns, Name: "owned"}, got) == nil && got.Status.Ready
	})

	cancel()
	select {
	case err := <-done:
		if err != nil && !strings.Contains(err.Error(), "context canceled") {
			t.Fatalf("manager: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("manager did not stop")
	}
	if h := holder(); h != "" {
		t.Fatalf("leader Lease still held by %q after stop", h)
	}
}

// The ServiceAccount gets only what the controller uses: it cannot write Secrets,
// Pods or Nodes, and it writes Leases only in its own namespace.
func TestServiceAccountRightsAreNarrow(t *testing.T) {
	ctx := context.Background()
	c, err := client.New(asServiceAccount(t, ctx), client.Options{Scheme: k8s.Scheme()})
	must(t, err)
	can := func(verb, group, resource, ns string) bool {
		r := &authv1.SelfSubjectAccessReview{Spec: authv1.SelfSubjectAccessReviewSpec{
			ResourceAttributes: &authv1.ResourceAttributes{Verb: verb, Group: group, Resource: resource, Namespace: ns},
		}}
		must(t, c.Create(ctx, r))
		return r.Status.Allowed
	}
	for _, a := range []struct {
		verb, group, resource, ns string
		want                      bool
	}{
		{"patch", "infrastructure.cluster.x-k8s.io", "xcatmachines", "capx-lab", true},
		{"patch", "infrastructure.cluster.x-k8s.io", "xcatmachines/status", "capx-lab", true},
		{"patch", "infrastructure.cluster.x-k8s.io", "xcatclusters/status", "capx-lab", true},
		{"patch", "cluster.x-k8s.io", "machines", "capx-lab", true},
		{"get", "", "secrets", "capx-lab", true},
		{"update", "coordination.k8s.io", "leases", LeaderElectionNamespace, true},
		{"create", "", "secrets", "capx-lab", false},
		{"update", "", "secrets", "capx-lab", false},
		{"delete", "cluster.x-k8s.io", "machines", "capx-lab", false},
		{"delete", "infrastructure.cluster.x-k8s.io", "xcatmachines", "capx-lab", false},
		{"create", "", "pods", "capx-lab", false},
		{"patch", "", "nodes", "", false},
		{"update", "coordination.k8s.io", "leases", "kube-system", false},
	} {
		if got := can(a.verb, a.group, a.resource, a.ns); got != a.want {
			t.Errorf("%s %s.%s in %q: allowed %v, want %v", a.verb, a.resource, a.group, a.ns, got, a.want)
		}
	}
}
