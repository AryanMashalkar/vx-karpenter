// Package v1alpha1 is the node class: which virtax point nodes are restored from.
package v1alpha1

import (
	"github.com/awslabs/operatorpkg/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/scheme"
)

const Group = "karpenter.vx-karpenter.dev"

// What a class must have to be Ready.
const (
	ConditionPointReady   = "PointReady"
	ConditionNetworkReady = "NetworkReady"
)

type VirtaxNodeClassSpec struct {
	// Point is the id of a point of a node that waits to join.
	Point string `json:"point"`
	// Network is the id of the network new nodes are on.
	Network string `json:"network"`
}

type VirtaxNodeClassStatus struct {
	Conditions []status.Condition `json:"conditions,omitempty"`
}

type VirtaxNodeClass struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              VirtaxNodeClassSpec   `json:"spec,omitempty"`
	Status            VirtaxNodeClassStatus `json:"status,omitempty"`
}

type VirtaxNodeClassList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []VirtaxNodeClass `json:"items"`
}

func (in *VirtaxNodeClass) StatusConditions(opts ...status.ForOption) status.ConditionSet {
	return status.NewReadyConditions(ConditionPointReady, ConditionNetworkReady).For(in, opts...)
}
func (in *VirtaxNodeClass) GetConditions() []status.Condition  { return in.Status.Conditions }
func (in *VirtaxNodeClass) SetConditions(c []status.Condition) { in.Status.Conditions = c }

func (in *VirtaxNodeClass) deepCopy() *VirtaxNodeClass {
	out := *in
	in.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	out.Status.Conditions = nil
	for _, c := range in.Status.Conditions {
		out.Status.Conditions = append(out.Status.Conditions, *c.DeepCopy())
	}
	return &out
}

func (in *VirtaxNodeClass) DeepCopyObject() runtime.Object { return in.deepCopy() }

func (in *VirtaxNodeClassList) DeepCopyObject() runtime.Object {
	out := *in
	in.ListMeta.DeepCopyInto(&out.ListMeta)
	out.Items = nil
	for i := range in.Items {
		out.Items = append(out.Items, *in.Items[i].deepCopy())
	}
	return &out
}

func init() {
	gv := schema.GroupVersion{Group: Group, Version: "v1alpha1"}
	metav1.AddToGroupVersion(scheme.Scheme, gv)
	scheme.Scheme.AddKnownTypes(gv, &VirtaxNodeClass{}, &VirtaxNodeClassList{})
}
