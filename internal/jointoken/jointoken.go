// Package jointoken makes the k3s join token a new node is given: a bootstrap token that soon expires.
package jointoken

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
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
	kube client.Client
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
	return &Minter{kube: kube, authority: func(ctx context.Context) ([]byte, error) {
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
