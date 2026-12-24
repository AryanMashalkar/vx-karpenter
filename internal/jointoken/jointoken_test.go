package jointoken

import (
	"context"
	"regexp"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestEachTokenIsNewAndStored(t *testing.T) {
	kube := fake.NewClientBuilder().Build()
	m := &Minter{kube: kube, authority: func(context.Context) ([]byte, error) { return []byte("ca"), nil }}
	form := regexp.MustCompile(`^K10[0-9a-f]{64}::[a-z0-9]{6}\.[a-z0-9]{16}$`)
	first, err := m.Mint(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.Mint(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !form.MatchString(first) || !form.MatchString(second) || first == second {
		t.Fatalf("tokens %q %q", first, second)
	}
	secrets := &corev1.SecretList{}
	if err := kube.List(context.Background(), secrets); err != nil || len(secrets.Items) != 2 {
		t.Fatalf("stored %d, %v", len(secrets.Items), err)
	}
	if s := secrets.Items[0]; s.Type != corev1.SecretTypeBootstrapToken || s.StringData["expiration"] == "" {
		t.Fatalf("secret %+v", s)
	}
}
