package jointoken

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestARevokedTokenIsGoneAndSaidToBeRefused(t *testing.T) {
	ctx := context.Background()
	kube := fake.NewClientBuilder().Build()
	stored := func() []corev1.Secret {
		s := &corev1.SecretList{}
		if err := kube.List(ctx, s); err != nil {
			t.Fatal(err)
		}
		return s.Items
	}
	// An API server that lets in exactly the bootstrap tokens that are stored.
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, s := range stored() {
			if r.Header.Get("Authorization") == "Bearer "+s.StringData["token-id"]+"."+s.StringData["token-secret"] {
				return
			}
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	// The configuration's own credentials must not be sent: they would be let in whatever the token.
	config := &rest.Config{Host: server.URL, TLSClientConfig: rest.TLSClientConfig{Insecure: true}, Username: "admin", Password: "admin"}
	m, err := New(kube, config)
	if err != nil {
		t.Fatal(err)
	}
	m.authority = func(context.Context) ([]byte, error) { return []byte("ca"), nil }
	token, err := m.Mint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if refused, err := m.Refused(ctx, token); err != nil || refused {
		t.Fatalf("a stored token: refused %v, %v", refused, err)
	}
	if err := m.Revoke(ctx, token); err != nil {
		t.Fatal(err)
	}
	if n := len(stored()); n != 0 {
		t.Fatalf("%d secrets left", n)
	}
	if refused, err := m.Refused(ctx, token); err != nil || !refused {
		t.Fatalf("a revoked token: refused %v, %v", refused, err)
	}
	if err := m.Revoke(ctx, token); err != nil {
		t.Fatalf("revoking again: %v", err)
	}
	if err := m.Revoke(ctx, strings.Repeat("x", 10)); err == nil {
		t.Fatal("no error for what is no token")
	}
}
