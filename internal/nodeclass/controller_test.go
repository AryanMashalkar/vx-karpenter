package nodeclass

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/awslabs/operatorpkg/status"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
	"github.com/AryanMashalkar/vx-karpenter/pkg/apis/v1alpha1"
)

type cloud struct{ point, network error }

func (c *cloud) CheckPoint(context.Context, string) error   { return c.point }
func (c *cloud) CheckNetwork(context.Context, string) error { return c.network }

func setup(t *testing.T) (client.Client, *cloud, func() (*v1alpha1.VirtaxNodeClass, error)) {
	t.Helper()
	class := &v1alpha1.VirtaxNodeClass{ObjectMeta: metav1.ObjectMeta{Name: "default"}, Spec: v1alpha1.VirtaxNodeClassSpec{Point: "pnt_1", Network: "net_1"}}
	kube := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(class).WithStatusSubresource(class).Build()
	virt := &cloud{}
	c := New(kube, virt)
	return kube, virt, func() (*v1alpha1.VirtaxNodeClass, error) {
		now := &v1alpha1.VirtaxNodeClass{}
		if err := kube.Get(context.Background(), types.NamespacedName{Name: "default"}, now); err != nil {
			t.Fatal(err)
		}
		_, err := c.Reconcile(context.Background(), now.DeepCopyObject().(*v1alpha1.VirtaxNodeClass))
		if err := kube.Get(context.Background(), types.NamespacedName{Name: "default"}, now); err != nil {
			t.Fatal(err)
		}
		return now, err
	}
}

func want(t *testing.T, class *v1alpha1.VirtaxNodeClass, condition string, is metav1.ConditionStatus, reason string) {
	t.Helper()
	for _, c := range class.Status.Conditions {
		if c.Type == condition {
			if c.Status != is || reason != "" && c.Reason != reason {
				t.Errorf("%s is %s (%s), wanted %s (%s)", condition, c.Status, c.Reason, is, reason)
			}
			return
		}
	}
	t.Errorf("no condition %s in %+v", condition, class.Status.Conditions)
}

func TestAClassIsReadyOnlyWhileItsPointAndNetworkAreThere(t *testing.T) {
	_, virt, reconcile := setup(t)

	class, err := reconcile()
	if err != nil {
		t.Fatal(err)
	}
	want(t, class, v1alpha1.ConditionPointReady, metav1.ConditionTrue, "")
	want(t, class, v1alpha1.ConditionNetworkReady, metav1.ConditionTrue, "")
	want(t, class, status.ConditionReady, metav1.ConditionTrue, "")

	virt.point = &virtax.Unusable{Reason: "PointNotFound", Message: "no point"}
	class, err = reconcile()
	if err != nil {
		t.Fatal(err)
	}
	want(t, class, v1alpha1.ConditionPointReady, metav1.ConditionFalse, "PointNotFound")
	want(t, class, v1alpha1.ConditionNetworkReady, metav1.ConditionTrue, "")
	want(t, class, status.ConditionReady, metav1.ConditionFalse, "")

	virt.point, virt.network = nil, &virtax.Unusable{Reason: "NetworkNotFound", Message: "no network"}
	class, _ = reconcile()
	want(t, class, v1alpha1.ConditionNetworkReady, metav1.ConditionFalse, "NetworkNotFound")
	want(t, class, status.ConditionReady, metav1.ConditionFalse, "")
}

func TestVirtaxOutOfReachChangesNothing(t *testing.T) {
	_, virt, reconcile := setup(t)
	virt.point = errors.New("unreachable")
	class, err := reconcile()
	if err == nil || len(class.Status.Conditions) != 0 {
		t.Fatalf("a class never checked: err %v, conditions %+v", err, class.Status.Conditions)
	}
	virt.point = nil
	if _, err := reconcile(); err != nil {
		t.Fatal(err)
	}
	virt.network = errors.New("unreachable")
	class, err = reconcile()
	if err == nil {
		t.Fatal("no error to try again by")
	}
	want(t, class, status.ConditionReady, metav1.ConditionTrue, "")
}

// The API server must not call a class Ready before anything has looked at it.
func TestTheDefinitionDoesNotSayAClassIsReady(t *testing.T) {
	file, err := os.ReadFile("../../deploy/virtaxnodeclass.yaml")
	if err != nil {
		t.Fatal(err)
	}
	crd := &apiextensionsv1.CustomResourceDefinition{}
	if err := yaml.UnmarshalStrict(file, crd); err != nil {
		t.Fatal(err)
	}
	said := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["status"]
	if said.Default != nil {
		t.Fatalf("status is filled in by default: %s", said.Default.Raw)
	}
}
