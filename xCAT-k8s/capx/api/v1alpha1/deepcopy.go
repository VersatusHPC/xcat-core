package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// DeepCopyInto copies s into out.
func (s *XCATMachineSpec) DeepCopyInto(out *XCATMachineSpec) {
	*out = *s
	out.NodeSelector.Groups = append([]string(nil), s.NodeSelector.Groups...)
}

// DeepCopyInto copies s into out.
func (s *XCATMachineStatus) DeepCopyInto(out *XCATMachineStatus) {
	*out = *s
	if s.Initialization.Provisioned != nil {
		p := *s.Initialization.Provisioned
		out.Initialization.Provisioned = &p
	}
	out.Addresses = append([]MachineAddress(nil), s.Addresses...)
	if s.Conditions != nil {
		out.Conditions = make([]metav1.Condition, len(s.Conditions))
		for i := range s.Conditions {
			s.Conditions[i].DeepCopyInto(&out.Conditions[i])
		}
	}
	if s.Deprecated != nil {
		d := Deprecated{}
		if s.Deprecated.V1Beta1 != nil {
			v := *s.Deprecated.V1Beta1
			d.V1Beta1 = &v
		}
		out.Deprecated = &d
	}
}

// DeepCopy returns a copy of m.
func (m *XCATMachine) DeepCopy() *XCATMachine {
	if m == nil {
		return nil
	}
	out := &XCATMachine{TypeMeta: m.TypeMeta}
	m.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	m.Spec.DeepCopyInto(&out.Spec)
	m.Status.DeepCopyInto(&out.Status)
	return out
}

// DeepCopyObject implements runtime.Object.
func (m *XCATMachine) DeepCopyObject() runtime.Object { return m.DeepCopy() }

// DeepCopyObject implements runtime.Object.
func (l *XCATMachineList) DeepCopyObject() runtime.Object {
	if l == nil {
		return nil
	}
	out := &XCATMachineList{TypeMeta: l.TypeMeta}
	l.ListMeta.DeepCopyInto(&out.ListMeta)
	for i := range l.Items {
		out.Items = append(out.Items, *l.Items[i].DeepCopy())
	}
	return out
}

// DeepCopy returns a copy of t.
func (t *XCATMachineTemplate) DeepCopy() *XCATMachineTemplate {
	if t == nil {
		return nil
	}
	out := &XCATMachineTemplate{TypeMeta: t.TypeMeta}
	t.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	t.Spec.Template.Spec.DeepCopyInto(&out.Spec.Template.Spec)
	return out
}

// DeepCopyObject implements runtime.Object.
func (t *XCATMachineTemplate) DeepCopyObject() runtime.Object { return t.DeepCopy() }

// DeepCopyObject implements runtime.Object.
func (l *XCATMachineTemplateList) DeepCopyObject() runtime.Object {
	if l == nil {
		return nil
	}
	out := &XCATMachineTemplateList{TypeMeta: l.TypeMeta}
	l.ListMeta.DeepCopyInto(&out.ListMeta)
	for i := range l.Items {
		out.Items = append(out.Items, *l.Items[i].DeepCopy())
	}
	return out
}

// DeepCopy returns a copy of c.
func (c *XCATCluster) DeepCopy() *XCATCluster {
	if c == nil {
		return nil
	}
	out := &XCATCluster{TypeMeta: c.TypeMeta, Spec: c.Spec, Status: c.Status}
	c.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	if c.Status.Initialization.Provisioned != nil {
		p := *c.Status.Initialization.Provisioned
		out.Status.Initialization.Provisioned = &p
	}
	return out
}

// DeepCopyObject implements runtime.Object.
func (c *XCATCluster) DeepCopyObject() runtime.Object { return c.DeepCopy() }

// DeepCopyObject implements runtime.Object.
func (l *XCATClusterList) DeepCopyObject() runtime.Object {
	if l == nil {
		return nil
	}
	out := &XCATClusterList{TypeMeta: l.TypeMeta}
	l.ListMeta.DeepCopyInto(&out.ListMeta)
	for i := range l.Items {
		out.Items = append(out.Items, *l.Items[i].DeepCopy())
	}
	return out
}

// DeepCopy returns a copy of t.
func (t *XCATClusterTemplate) DeepCopy() *XCATClusterTemplate {
	if t == nil {
		return nil
	}
	out := &XCATClusterTemplate{TypeMeta: t.TypeMeta, Spec: t.Spec}
	t.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	return out
}

// DeepCopyObject implements runtime.Object.
func (t *XCATClusterTemplate) DeepCopyObject() runtime.Object { return t.DeepCopy() }

// DeepCopyObject implements runtime.Object.
func (l *XCATClusterTemplateList) DeepCopyObject() runtime.Object {
	if l == nil {
		return nil
	}
	out := &XCATClusterTemplateList{TypeMeta: l.TypeMeta}
	l.ListMeta.DeepCopyInto(&out.ListMeta)
	for i := range l.Items {
		out.Items = append(out.Items, *l.Items[i].DeepCopy())
	}
	return out
}
