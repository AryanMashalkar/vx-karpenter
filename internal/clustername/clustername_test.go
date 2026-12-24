package clustername

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestTwoClustersGetTwoNamesUnlessOneIsSaid(t *testing.T) {
	ctx := context.Background()
	system := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system", UID: "1b4e28ba-2fa1"}}
	if got, err := Get(ctx, "mine", fake.NewClientset()); err != nil || got != "mine" {
		t.Fatal(got, err)
	}
	if got, err := Get(ctx, "", fake.NewClientset(system)); err != nil || got != "1b4e28ba-2fa1" {
		t.Fatal(got, err)
	}
	if got, err := Get(ctx, "", fake.NewClientset()); err == nil {
		t.Fatalf("a name %q for a cluster that could not be read", got)
	}
}
