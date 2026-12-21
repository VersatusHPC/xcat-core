// Package v1alpha1 holds the XCATCluster, XCATMachine and XCATMachineTemplate resources of the
// Cluster API infrastructure provider for xCAT (xcat-internal #462 Phase 4).
package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// GroupVersion is the API group of Cluster API infrastructure providers.
var GroupVersion = schema.GroupVersion{Group: "infrastructure.cluster.x-k8s.io", Version: "v1alpha1"}

// AddToScheme adds the types of this package to a scheme.
func AddToScheme(s *runtime.Scheme) error {
	s.AddKnownTypes(GroupVersion, &XCATMachine{}, &XCATMachineList{}, &XCATMachineTemplate{}, &XCATMachineTemplateList{},
		&XCATCluster{}, &XCATClusterList{}, &XCATClusterTemplate{}, &XCATClusterTemplateList{})
	metav1.AddToGroupVersion(s, GroupVersion)
	return nil
}

// Finalizer keeps an XCATMachine until its node is released. The API server wants a
// path in a finalizer name.
const Finalizer = "infrastructure.cluster.x-k8s.io/xcatmachine"

// LegacyFinalizer is the finalizer name of earlier capx builds. The controller
// replaces it, and a delete honours it.
const LegacyFinalizer = "xcatmachine.infrastructure.cluster.x-k8s.io"

// XCATMachineSpec selects and installs one xCAT node.
type XCATMachineSpec struct {
	// ProviderID is xcat:///<node>, set when the node is provisioned.
	ProviderID string `json:"providerID,omitempty"`
	// NodeSelector selects the node by xCAT group: the node must be in every group.
	NodeSelector NodeSelector `json:"nodeSelector,omitempty"`
	// OSImage is the xCAT osimage to install.
	OSImage string `json:"osImage"`
	// Cleanup is PowerOff (default) or Release.
	Cleanup string `json:"cleanup,omitempty"`
}

// NodeSelector selects xCAT nodes.
type NodeSelector struct {
	Groups []string `json:"groups,omitempty"`
}

// MachineAddress is an address of the node, in the Cluster API form.
type MachineAddress struct {
	Type    string `json:"type"`
	Address string `json:"address"`
}

// Initialization is the Cluster API v1beta2 contract field.
type Initialization struct {
	Provisioned *bool `json:"provisioned,omitempty"`
}

// XCATMachineStatus is the observed state.
type XCATMachineStatus struct {
	Initialization Initialization `json:"initialization,omitempty"`
	// Conditions holds the Ready condition. Cluster API copies it into the Machine
	// InfrastructureReady condition.
	Conditions     []metav1.Condition `json:"conditions,omitempty"`
	Deprecated     *Deprecated        `json:"deprecated,omitempty"`
	Ready          bool               `json:"ready,omitempty"` // Cluster API v1beta1 contract
	Addresses      []MachineAddress   `json:"addresses,omitempty"`
	Node           string             `json:"node,omitempty"`
	Operation      string             `json:"operation,omitempty"`
	Phase          string             `json:"phase,omitempty"`
	FailureReason  string             `json:"failureReason,omitempty"`
	FailureMessage string             `json:"failureMessage,omitempty"`
}

// Deprecated holds the fields of older contracts. Cluster API v1.15 reads the terminal
// failure of a v1beta2 infrastructure machine from status.deprecated.v1beta1.
type Deprecated struct {
	V1Beta1 *V1Beta1Status `json:"v1beta1,omitempty"`
}

// V1Beta1Status is the terminal failure in the v1beta1 form.
type V1Beta1Status struct {
	FailureReason  string `json:"failureReason,omitempty"`
	FailureMessage string `json:"failureMessage,omitempty"`
}

// XCATMachine is one physical machine that xCAT installs for Cluster API.
type XCATMachine struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              XCATMachineSpec   `json:"spec,omitempty"`
	Status            XCATMachineStatus `json:"status,omitempty"`
}

// XCATMachineList is a list of XCATMachine.
type XCATMachineList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []XCATMachine `json:"items"`
}

// XCATMachineTemplate is the template of a MachineDeployment or a control plane.
type XCATMachineTemplate struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              XCATMachineTemplateSpec `json:"spec,omitempty"`
}

// XCATMachineTemplateSpec holds the machine template.
type XCATMachineTemplateSpec struct {
	Template XCATMachineTemplateResource `json:"template"`
}

// XCATMachineTemplateResource is the template body.
type XCATMachineTemplateResource struct {
	Spec XCATMachineSpec `json:"spec"`
}

// XCATMachineTemplateList is a list of XCATMachineTemplate.
type XCATMachineTemplateList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []XCATMachineTemplate `json:"items"`
}

// APIEndpoint is the address of the workload cluster API server.
type APIEndpoint struct {
	Host string `json:"host,omitempty"`
	Port int32  `json:"port,omitempty"`
}

// XCATClusterSpec is the infrastructure of one workload cluster. xCAT has no load
// balancer, so the user gives the control-plane endpoint.
type XCATClusterSpec struct {
	ControlPlaneEndpoint APIEndpoint `json:"controlPlaneEndpoint,omitempty"`
	// ControlPlaneVIPLease names the Lease of the VIP holder (kube-vip) in the workload
	// cluster. When it is set, capx moves the VIP off a deleted control-plane machine
	// before Cluster API removes its etcd member. The VIP pod of node N is <pod>-N.
	ControlPlaneVIPLease LeaseRef `json:"controlPlaneVIPLease,omitempty"`
}

// LeaseRef names a Lease and the static pod that holds it.
type LeaseRef struct {
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name,omitempty"`
	Pod       string `json:"pod,omitempty"` // static pod name without the node suffix
}

// XCATClusterStatus is the observed state.
type XCATClusterStatus struct {
	Initialization Initialization `json:"initialization,omitempty"`
	Ready          bool           `json:"ready,omitempty"` // Cluster API v1beta1 contract
	Phase          string         `json:"phase,omitempty"`
}

// XCATCluster is the infrastructure cluster of a Cluster API Cluster.
type XCATCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              XCATClusterSpec   `json:"spec,omitempty"`
	Status            XCATClusterStatus `json:"status,omitempty"`
}

// XCATClusterList is a list of XCATCluster.
type XCATClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []XCATCluster `json:"items"`
}

// XCATClusterTemplate is the infrastructure cluster template of a ClusterClass.
type XCATClusterTemplate struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              XCATClusterTemplateSpec `json:"spec,omitempty"`
}

// XCATClusterTemplateSpec holds the cluster template.
type XCATClusterTemplateSpec struct {
	Template XCATClusterTemplateResource `json:"template"`
}

// XCATClusterTemplateResource is the template body.
type XCATClusterTemplateResource struct {
	Spec XCATClusterSpec `json:"spec"`
}

// XCATClusterTemplateList is a list of XCATClusterTemplate.
type XCATClusterTemplateList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []XCATClusterTemplate `json:"items"`
}
