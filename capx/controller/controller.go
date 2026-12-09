// Package controller runs the capx reconciler for XCATMachine resources.
package controller

import (
	"context"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/VersatusHPC/xcat-k8s/capx"
)

// Reconciler reconciles XCATMachine resources.
type Reconciler struct {
	Client client.Client
	Capx   *capx.Reconciler
}

// Reconcile is a stub.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	return ctrl.Result{}, nil
}
