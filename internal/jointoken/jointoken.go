// Package jointoken makes the k3s join token a new node is given: a bootstrap token that soon expires.
package jointoken

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// How long a token works: far longer than a restored node takes to join.
const life = 10 * time.Minute

type Minter struct {
	kube   client.Client
	config *rest.Config
	// authority reads the cluster's CA, which the token carries so that the node can tell the server is the right one.
	authority func(context.Context) ([]byte, error)
}

// New reads the CA from the k3s server that config reaches.
func New(kube client.Client, config *rest.Config) (*Minter, error) {
	httpClient, err := rest.HTTPClientFor(config)
	if err != nil {
		return nil, err
	}
	url := strings.TrimSuffix(config.Host, "/") + "/cacerts"
	return &Minter{kube: kube, config: config, authority: func(ctx context.Context) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		res, err := httpClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("%s: %s", url, res.Status)
		}
		return io.ReadAll(io.LimitReader(res.Body, 1<<20))
	}}, nil
}

// random gives n lower-case letters and digits, as bootstrap tokens are written.
func random(n int) string {
	return strings.ToLower(rand.Text() + rand.Text())[:n]
}

// Mint stores a new bootstrap token in the cluster and returns it in k3s's full form.
func (m *Minter) Mint(ctx context.Context) (string, error) {
	ca, err := m.authority(ctx)
	if err != nil {
		return "", fmt.Errorf("reading the cluster CA: %w", err)
	}
	id, secret := random(6), random(16)
	err = m.kube.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "bootstrap-token-" + id},
		Type:       corev1.SecretTypeBootstrapToken,
		StringData: map[string]string{
			"token-id":                       id,
			"token-secret":                   secret,
			"expiration":                     time.Now().Add(life).UTC().Format(time.RFC3339),
			"usage-bootstrap-authentication": "true",
			"usage-bootstrap-signing":        "true",
			"auth-extra-groups":              "system:bootstrappers:k3s:default-node-token",
		},
	})
	if err != nil {
		return "", fmt.Errorf("storing the bootstrap token: %w", err)
	}
	return fmt.Sprintf("K10%x::%s.%s", sha256.Sum256(ca), id, secret), nil
}

// short is the part of a token in k3s's full form that the API server knows it by.
func short(token string) (string, error) {
	_, both, ok := strings.Cut(token, "::")
	if id, secret, dot := strings.Cut(both, "."); !ok || !dot || id == "" || secret == "" {
		return "", errors.New("not a join token of k3s's full form")
	}
	return both, nil
}

// Revoke removes a token that Mint made.
func (m *Minter) Revoke(ctx context.Context, token string) error {
	both, err := short(token)
	if err != nil {
		return err
	}
	id, _, _ := strings.Cut(both, ".")
	err = m.kube.Delete(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "bootstrap-token-" + id}})
	return client.IgnoreNotFound(err)
}

// Refused asks the API server, with nothing but the token, whether it still lets it in. It goes on to do so for a few
// seconds after the token is revoked.
func (m *Minter) Refused(ctx context.Context, token string) (bool, error) {
	both, err := short(token)
	if err != nil {
		return false, err
	}
	only := rest.AnonymousClientConfig(m.config)
	only.BearerToken = both
	httpClient, err := rest.HTTPClientFor(only)
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(only.Host, "/")+"/api", nil)
	if err != nil {
		return false, err
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	return res.StatusCode == http.StatusUnauthorized, nil
}
