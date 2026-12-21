// Package controller runs the capx reconciler for XCATMachine resources. It reads the
// Cluster API Machine as an unstructured object, so it does not import Cluster API.
package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/VersatusHPC/xcat-k8s/capx"
	v1 "github.com/VersatusHPC/xcat-k8s/capx/api/v1alpha1"
)

// Reconciler reconciles XCATMachine resources.
type Reconciler struct {
	Client client.Client
	Capx   *capx.Reconciler
	Now    func() time.Time // nil: time.Now
}

// HandoverHook is the pre-terminate hook that keeps a control-plane machine until its
// VIP is on another node.
const HandoverHook = "pre-terminate.delete.hook.machine.cluster.x-k8s.io/capx-vip-handover"

// HandoverTimeout limits how long the hook holds a deleted machine.
const HandoverTimeout = 3 * time.Minute

// SetupWithManager registers the reconciler for XCATMachine.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	m := &unstructured.Unstructured{}
	m.SetAPIVersion("cluster.x-k8s.io/v1beta2")
	m.SetKind("Machine")
	return ctrl.NewControllerManagedBy(mgr).For(&v1.XCATMachine{}).
		Watches(m, handler.EnqueueRequestsFromMapFunc(infraMachine)).Complete(r)
}

// infraMachine maps a Machine to its XCATMachine, so a Machine delete starts the
// VIP handover at once.
func infraMachine(_ context.Context, o client.Object) []reconcile.Request {
	u, ok := o.(*unstructured.Unstructured)
	if !ok {
		return nil
	}
	kind, _, _ := unstructured.NestedString(u.Object, "spec", "infrastructureRef", "kind")
	name, _, _ := unstructured.NestedString(u.Object, "spec", "infrastructureRef", "name")
	if kind != "XCATMachine" || name == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: u.GetNamespace(), Name: name}}}
}

// owner returns the Cluster API Machine that owns xm, or nil.
func (r *Reconciler) owner(ctx context.Context, xm *v1.XCATMachine) (*unstructured.Unstructured, error) {
	for _, ref := range xm.OwnerReferences {
		if ref.Kind != "Machine" || !strings.HasPrefix(ref.APIVersion, "cluster.x-k8s.io/") {
			continue
		}
		m := &unstructured.Unstructured{}
		m.SetAPIVersion(ref.APIVersion)
		m.SetKind("Machine")
		if err := r.Client.Get(ctx, types.NamespacedName{Namespace: xm.Namespace, Name: ref.Name}, m); err != nil {
			return nil, err
		}
		return m, nil
	}
	return nil, nil
}

// bootstrap returns the bootstrap data of machine m, or nil when the bootstrap
// provider has not written it yet.
func (r *Reconciler) bootstrap(ctx context.Context, m *unstructured.Unstructured) ([]byte, error) {
	name, _, _ := unstructured.NestedString(m.Object, "spec", "bootstrap", "dataSecretName")
	if name == "" {
		return nil, nil
	}
	s := &corev1.Secret{}
	if err := r.Client.Get(ctx, types.NamespacedName{Namespace: m.GetNamespace(), Name: name}, s); err != nil {
		return nil, err
	}
	v, ok := s.Data["value"]
	if !ok {
		return nil, fmt.Errorf("secret %s/%s has no key value", s.Namespace, name)
	}
	return v, nil
}

// Reconcile moves an XCATMachine one step through capx.Reconciler.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	xm := &v1.XCATMachine{}
	if err := r.Client.Get(ctx, req.NamespacedName, xm); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	deleting := !xm.DeletionTimestamp.IsZero()
	m, err := r.owner(ctx, xm)
	if err != nil && !(deleting && apierrors.IsNotFound(err)) {
		return ctrl.Result{}, err
	}
	if m == nil && !deleting {
		return ctrl.Result{}, nil // the Machine controller sets the owner reference
	}
	legacy := controllerutil.ContainsFinalizer(xm, v1.LegacyFinalizer)
	if deleting && !legacy && !controllerutil.ContainsFinalizer(xm, v1.Finalizer) {
		return ctrl.Result{}, nil
	}
	if !deleting && (legacy || !controllerutil.ContainsFinalizer(xm, v1.Finalizer)) {
		// The finalizer is stored before the reservation, so a delete always releases.
		base := xm.DeepCopy()
		controllerutil.RemoveFinalizer(xm, v1.LegacyFinalizer)
		controllerutil.AddFinalizer(xm, v1.Finalizer)
		if err := r.Client.Patch(ctx, xm, client.MergeFrom(base)); err != nil {
			return ctrl.Result{}, err
		}
	}
	cm := &capx.Machine{
		Namespace: xm.Namespace, Name: xm.Name, UID: string(xm.UID),
		Groups: xm.Spec.NodeSelector.Groups, Image: xm.Spec.OSImage, Cleanup: xm.Spec.Cleanup,
		Deleting: deleting,
		Status: capx.Status{
			Node: xm.Status.Node, ProviderID: xm.Spec.ProviderID, Operation: xm.Status.Operation,
			Phase: xm.Status.Phase, Ready: xm.Status.Ready,
			FailureReason: xm.Status.FailureReason, FailureMessage: xm.Status.FailureMessage,
		},
	}
	for _, a := range xm.Status.Addresses {
		cm.Status.Addresses = append(cm.Status.Addresses, a.Address)
	}
	if m != nil {
		cm.Cluster, _, _ = unstructured.NestedString(m.Object, "spec", "clusterName")
		_, cm.ControlPlane = m.GetLabels()["cluster.x-k8s.io/control-plane"]
		if !deleting {
			if cm.Bootstrap, err = r.bootstrap(ctx, m); err != nil {
				return ctrl.Result{}, err
			}
		}
	}
	var hold time.Duration
	if m != nil && !deleting {
		if hold, err = r.handover(ctx, m); err != nil {
			return ctrl.Result{}, err
		}
	}
	res, rerr := r.Capx.Reconcile(ctx, cm)
	if hold > 0 && (res.RequeueAfter == 0 || hold < res.RequeueAfter) {
		res.RequeueAfter = hold
	}
	if res.Done {
		base := xm.DeepCopy()
		controllerutil.RemoveFinalizer(xm, v1.Finalizer)
		controllerutil.RemoveFinalizer(xm, v1.LegacyFinalizer)
		return ctrl.Result{}, r.Client.Patch(ctx, xm, client.MergeFrom(base))
	}
	if err := r.write(ctx, xm, cm.Status); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: res.RequeueAfter}, rerr
}

// write stores s: spec.providerID, then the status subresource. Merge patches carry
// only the fields capx owns, so a change by another writer is no conflict.
func (r *Reconciler) write(ctx context.Context, xm *v1.XCATMachine, s capx.Status) error {
	if s.ProviderID != "" && xm.Spec.ProviderID != s.ProviderID {
		base := xm.DeepCopy()
		xm.Spec.ProviderID = s.ProviderID
		if err := r.Client.Patch(ctx, xm, client.MergeFrom(base)); err != nil {
			return err
		}
	}
	base := xm.DeepCopy()
	st := v1.XCATMachineStatus{
		Ready: s.Ready, Node: s.Node, Operation: s.Operation, Phase: s.Phase,
		FailureReason: s.FailureReason, FailureMessage: s.FailureMessage,
	}
	if s.Ready {
		t := true
		st.Initialization.Provisioned = &t
	}
	for _, a := range s.Addresses {
		st.Addresses = append(st.Addresses, v1.MachineAddress{Type: "InternalIP", Address: a})
	}
	if s.FailureReason != "" {
		st.Deprecated = &v1.Deprecated{V1Beta1: &v1.V1Beta1Status{FailureReason: s.FailureReason, FailureMessage: s.FailureMessage}}
	}
	st.Conditions = append([]metav1.Condition(nil), xm.Status.Conditions...)
	setCondition(&st.Conditions, readyCondition(s, xm.Generation), r.now())
	xm.Status = st
	return r.Client.Status().Patch(ctx, xm, client.MergeFrom(base))
}

// readyCondition is the Ready condition of the contract: True once the node is
// provisioned, else False with the failure reason or the phase as the reason.
func readyCondition(s capx.Status, gen int64) metav1.Condition {
	c := metav1.Condition{Type: "Ready", Status: metav1.ConditionFalse, Reason: s.Phase, ObservedGeneration: gen}
	switch {
	case s.Ready:
		c.Status, c.Reason = metav1.ConditionTrue, capx.PhaseProvisioned
	case s.FailureReason != "":
		c.Reason, c.Message = s.FailureReason, s.FailureMessage
	case s.Phase == "":
		c.Reason = capx.PhasePending
	}
	return c
}

// setCondition stores c in cs. The transition time moves only when the status changes,
// because a MachineHealthCheck counts its timeout from it.
func setCondition(cs *[]metav1.Condition, c metav1.Condition, now time.Time) {
	c.LastTransitionTime = metav1.NewTime(now.UTC().Truncate(time.Second))
	for i := range *cs {
		if (*cs)[i].Type != c.Type {
			continue
		}
		if (*cs)[i].Status == c.Status {
			c.LastTransitionTime = (*cs)[i].LastTransitionTime
		}
		(*cs)[i] = c
		return
	}
	*cs = append(*cs, c)
}
