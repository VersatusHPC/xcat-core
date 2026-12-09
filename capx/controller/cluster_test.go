package controller

import (
	"context"
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	v1 "github.com/VersatusHPC/xcat-k8s/capx/api/v1alpha1"
)

// newCluster makes a namespace with XCATCluster "c1", owned by a Cluster when owned is set.
func newCluster(t *testing.T, host string, port int32, owned bool) (context.Context, types.NamespacedName) {
	nsSeq++
	ctx := context.Background()
	ns := fmt.Sprintf("t%d", nsSeq)
	must(t, k8s.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}))
	xc := &v1.XCATCluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "c1"},
		Spec:       v1.XCATClusterSpec{ControlPlaneEndpoint: v1.APIEndpoint{Host: host, Port: port}},
	}
	if owned {
		xc.OwnerReferences = []metav1.OwnerReference{{APIVersion: "cluster.x-k8s.io/v1beta2", Kind: "Cluster", Name: "c1", UID: "u-c1"}}
	}
	must(t, k8s.Create(ctx, xc))
	nn := types.NamespacedName{Namespace: ns, Name: "c1"}
	r := &ClusterReconciler{Client: k8s}
	for i := 0; i < 2; i++ {
		if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: nn}); err != nil {
			t.Fatalf("reconcile %d: %v", i, err)
		}
	}
	return ctx, nn
}

func getCluster(t *testing.T, ctx context.Context, nn types.NamespacedName) *v1.XCATCluster {
	t.Helper()
	xc := &v1.XCATCluster{}
	must(t, k8s.Get(ctx, nn, xc))
	return xc
}

// The Cluster API contract: the infrastructure cluster sets
// status.initialization.provisioned, and Cluster API reads the endpoint from spec.
func TestClusterWithEndpointIsProvisioned(t *testing.T) {
	ctx, nn := newCluster(t, "192.0.2.10", 6443, true)
	xc := getCluster(t, ctx, nn)
	if p := xc.Status.Initialization.Provisioned; p == nil || !*p || !xc.Status.Ready || xc.Status.Phase != "Provisioned" {
		t.Fatalf("status %+v", xc.Status)
	}
}

// xCAT has no load balancer: without an endpoint the cluster is not provisioned.
func TestClusterWithoutEndpointWaits(t *testing.T) {
	ctx, nn := newCluster(t, "", 0, true)
	xc := getCluster(t, ctx, nn)
	if p := xc.Status.Initialization.Provisioned; (p != nil && *p) || xc.Status.Ready || xc.Status.Phase != "WaitingForEndpoint" {
		t.Fatalf("status %+v", xc.Status)
	}
}

// The Cluster API contract: no owner Cluster yet, no action.
func TestClusterWithoutOwnerIsLeftAlone(t *testing.T) {
	ctx, nn := newCluster(t, "192.0.2.10", 6443, false)
	xc := getCluster(t, ctx, nn)
	if xc.Status.Initialization.Provisioned != nil || xc.Status.Phase != "" {
		t.Fatalf("status %+v", xc.Status)
	}
}
