package controller

import (
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/VersatusHPC/xcat-k8s/capx"
	v1 "github.com/VersatusHPC/xcat-k8s/capx/api/v1alpha1"
)

// LeaderElectionNamespace holds the Lease of the capx-controller replicas.
const LeaderElectionNamespace = "capx-system"

// Scheme returns the types that the controllers read and write.
func Scheme() (*runtime.Scheme, error) {
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		return nil, err
	}
	if err := v1.AddToScheme(s); err != nil {
		return nil, err
	}
	return s, nil
}

// Options returns the manager options of capx-controller.
func Options(s *runtime.Scheme, leader bool) ctrl.Options {
	return ctrl.Options{
		Scheme:                  s,
		Metrics:                 metricsserver.Options{BindAddress: "0"},
		LeaderElection:          leader,
		LeaderElectionID:        "capx-controller.infrastructure.cluster.x-k8s.io",
		LeaderElectionNamespace: LeaderElectionNamespace,
		// main exits when Start returns, so the stopping replica gives the Lease up
		// and the other replica does not wait for it to expire.
		LeaderElectionReleaseOnCancel: true,
	}
}

// Setup adds the XCATMachine and XCATCluster controllers to mgr.
func Setup(mgr ctrl.Manager, infra capx.Infra, ttl, poll time.Duration) error {
	r := &Reconciler{Client: mgr.GetClient(), Capx: &capx.Reconciler{Infra: infra, TTL: ttl, Poll: poll}}
	if err := r.SetupWithManager(mgr); err != nil {
		return err
	}
	return (&ClusterReconciler{Client: mgr.GetClient()}).SetupWithManager(mgr)
}
