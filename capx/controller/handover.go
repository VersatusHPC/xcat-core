package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	coordv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/VersatusHPC/xcat-k8s/capx"
	v1 "github.com/VersatusHPC/xcat-k8s/capx/api/v1alpha1"
)

// handoverPoll is the requeue while a handover runs; the kube-vip retry period is 1 s.
const handoverPoll = time.Second

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// vipLease returns the controlPlaneVIPLease of the XCATCluster of the Cluster of m.
func (r *Reconciler) vipLease(ctx context.Context, m *unstructured.Unstructured) (v1.LeaseRef, error) {
	name, _, _ := unstructured.NestedString(m.Object, "spec", "clusterName")
	cl := &unstructured.Unstructured{}
	cl.SetAPIVersion(m.GetAPIVersion())
	cl.SetKind("Cluster")
	if err := r.Client.Get(ctx, types.NamespacedName{Namespace: m.GetNamespace(), Name: name}, cl); err != nil {
		return v1.LeaseRef{}, client.IgnoreNotFound(err)
	}
	kind, _, _ := unstructured.NestedString(cl.Object, "spec", "infrastructureRef", "kind")
	xcName, _, _ := unstructured.NestedString(cl.Object, "spec", "infrastructureRef", "name")
	if kind != "XCATCluster" || xcName == "" {
		return v1.LeaseRef{}, nil
	}
	xc := &v1.XCATCluster{}
	if err := r.Client.Get(ctx, types.NamespacedName{Namespace: m.GetNamespace(), Name: xcName}, xc); err != nil {
		return v1.LeaseRef{}, client.IgnoreNotFound(err)
	}
	return xc.Spec.ControlPlaneVIPLease, nil
}

// workload returns a client for the workload cluster, from the Cluster API Secret
// <cluster>-kubeconfig.
func (r *Reconciler) workload(ctx context.Context, ns, cluster string) (client.Client, error) {
	s := &corev1.Secret{}
	if err := r.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: cluster + "-kubeconfig"}, s); err != nil {
		return nil, err
	}
	cfg, err := clientcmd.RESTConfigFromKubeConfig(s.Data["value"])
	if err != nil {
		return nil, err
	}
	cfg.Timeout = 5 * time.Second
	sch := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(sch); err != nil {
		return nil, err
	}
	return client.New(cfg, client.Options{Scheme: sch})
}

func (r *Reconciler) setHook(ctx context.Context, m *unstructured.Unstructured, on bool) error {
	_, has := m.GetAnnotations()[HandoverHook]
	if has == on {
		return nil
	}
	val := any(nil)
	if on {
		val = "capx"
	}
	p := map[string]any{"metadata": map[string]any{"annotations": map[string]any{HandoverHook: val}}}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return r.Client.Patch(ctx, m, client.RawPatch(types.MergePatchType, b))
}

// handover keeps the hook on a control-plane machine of a cluster with a VIP Lease and,
// when the machine is deleted, moves the Lease to another control plane before it
// removes the hook. Cluster API removes the etcd member only after the last foreign
// pre-terminate hook, so the old node serves the API until the VIP left it.
func (r *Reconciler) handover(ctx context.Context, m *unstructured.Unstructured) (time.Duration, error) {
	if _, cp := m.GetLabels()["cluster.x-k8s.io/control-plane"]; !cp {
		return 0, nil
	}
	ref, err := r.vipLease(ctx, m)
	if err != nil {
		return 0, err
	}
	deleted := m.GetDeletionTimestamp()
	if ref.Name == "" || deleted == nil {
		return 0, r.setHook(ctx, m, ref.Name != "" && deleted == nil)
	}
	if _, has := m.GetAnnotations()[HandoverHook]; !has {
		return 0, nil
	}
	log := ctrl.LoggerFrom(ctx)
	now, deadline := r.now(), deleted.Add(HandoverTimeout)
	node, _, _ := unstructured.NestedString(m.Object, "status", "nodeRef", "name")
	step, err := r.handoverStep(ctx, m, ref, node, now, deadline)
	if err != nil {
		if now.After(deadline) {
			step = capx.HandoverStep{Done: true, Reason: "Timeout"}
		} else {
			log.Info("VIP handover waits", "node", node, "error", err.Error())
			return handoverPoll, nil
		}
	}
	if step.Done {
		log.Info("VIP handover done", "node", node, "reason", step.Reason)
		return 0, r.setHook(ctx, m, false)
	}
	return handoverPoll, nil
}

func (r *Reconciler) handoverStep(ctx context.Context, m *unstructured.Unstructured, ref v1.LeaseRef, node string, now, deadline time.Time) (capx.HandoverStep, error) {
	if node == "" {
		return capx.HandoverStep{Done: true, Reason: "NoNode"}, nil
	}
	cluster, _, _ := unstructured.NestedString(m.Object, "spec", "clusterName")
	wc, err := r.workload(ctx, m.GetNamespace(), cluster)
	if err != nil {
		return capx.HandoverStep{}, err
	}
	ns := ref.Namespace
	if ns == "" {
		ns = "kube-system"
	}
	l := &coordv1.Lease{}
	if err := wc.Get(ctx, types.NamespacedName{Namespace: ns, Name: ref.Name}, l); err != nil {
		if apierrors.IsNotFound(err) {
			return capx.HandoverStep{Done: true, Reason: "NoLease"}, nil
		}
		return capx.HandoverStep{}, err
	}
	vl := capx.VIPLease{}
	if l.Spec.HolderIdentity != nil {
		vl.Holder = *l.Spec.HolderIdentity
	}
	if l.Spec.AcquireTime != nil {
		vl.Acquire = l.Spec.AcquireTime.Time
	}
	if l.Spec.LeaseDurationSeconds != nil {
		vl.Duration = time.Duration(*l.Spec.LeaseDurationSeconds) * time.Second
	}
	var cps []capx.CPNode
	if vl.Holder == node {
		if cps, err = r.cpNodes(ctx, wc, ns, ref.Pod); err != nil {
			return capx.HandoverStep{}, err
		}
	}
	step := capx.Handover(node, vl, cps, now, deadline)
	if step.Target == "" {
		return step, nil
	}
	t := metav1.NewMicroTime(now)
	l.Spec.HolderIdentity, l.Spec.AcquireTime, l.Spec.RenewTime = &step.Target, &t, &t
	n := int32(1)
	if l.Spec.LeaseTransitions != nil {
		n += *l.Spec.LeaseTransitions
	}
	l.Spec.LeaseTransitions = &n
	if err := wc.Update(ctx, l); err != nil {
		return capx.HandoverStep{}, fmt.Errorf("move lease %s/%s to %s: %w", ns, ref.Name, step.Target, err)
	}
	ctrl.LoggerFrom(ctx).Info("VIP lease moved", "from", node, "to", step.Target)
	return step, nil
}

// cpNodes lists the control-plane nodes, Ready, with the state of their VIP pod.
func (r *Reconciler) cpNodes(ctx context.Context, wc client.Client, ns, pod string) ([]capx.CPNode, error) {
	if pod == "" {
		pod = "kube-vip"
	}
	nl := &corev1.NodeList{}
	if err := wc.List(ctx, nl, client.HasLabels{"node-role.kubernetes.io/control-plane"}); err != nil {
		return nil, err
	}
	pl := &corev1.PodList{}
	if err := wc.List(ctx, pl, client.InNamespace(ns)); err != nil {
		return nil, err
	}
	ready := map[string]bool{}
	for _, p := range pl.Items {
		if strings.HasPrefix(p.Name, pod+"-") && podReady(&p) {
			ready[p.Name] = true
		}
	}
	var out []capx.CPNode
	for _, n := range nl.Items {
		c := capx.CPNode{Name: n.Name, VIPRunning: ready[pod+"-"+n.Name]}
		for _, cond := range n.Status.Conditions {
			if cond.Type == corev1.NodeReady && cond.Status == corev1.ConditionTrue {
				c.Ready = true
			}
		}
		out = append(out, c)
	}
	return out, nil
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}
