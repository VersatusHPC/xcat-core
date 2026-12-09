package controller

import (
	"context"
	"strings"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/VersatusHPC/xcat-k8s/capx/api/v1alpha1"
)

// Phases of an XCATCluster.
const (
	ClusterProvisioned        = "Provisioned"
	ClusterWaitingForEndpoint = "WaitingForEndpoint"
)

// ClusterReconciler reconciles XCATCluster resources.
type ClusterReconciler struct {
	Client client.Client
}

// SetupWithManager registers the reconciler for XCATCluster.
func (r *ClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&v1.XCATCluster{}).Complete(r)
}

// Reconcile marks the XCATCluster provisioned when it has a control-plane endpoint.
// xCAT has no load balancer to create, so the endpoint is all the infrastructure a
// workload cluster needs from capx. The Cluster API Cluster controller copies
// spec.controlPlaneEndpoint to the Cluster.
func (r *ClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	xc := &v1.XCATCluster{}
	if err := r.Client.Get(ctx, req.NamespacedName, xc); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !ownedByCluster(xc) || !xc.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	base := xc.DeepCopy()
	ep := xc.Spec.ControlPlaneEndpoint
	ok := ep.Host != "" && ep.Port > 0
	xc.Status.Ready = ok
	xc.Status.Initialization.Provisioned = &ok
	xc.Status.Phase = ClusterWaitingForEndpoint
	if ok {
		xc.Status.Phase = ClusterProvisioned
	}
	return ctrl.Result{}, r.Client.Status().Patch(ctx, xc, client.MergeFrom(base))
}

func ownedByCluster(xc *v1.XCATCluster) bool {
	for _, ref := range xc.OwnerReferences {
		if ref.Kind == "Cluster" && strings.HasPrefix(ref.APIVersion, "cluster.x-k8s.io/") {
			return true
		}
	}
	return false
}
