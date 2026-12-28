// Package kubelet is what the virtual node needs to answer the API server as a kubelet does, for logs and exec.
package kubelet

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	certificatesv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// Authorize lets through callers that Kubernetes allows at the node: the client certificate, already checked
// against the cluster's CA, names the user, and a SubjectAccessReview says what that user may do, as for a kubelet.
func Authorize(next http.Handler, client kubernetes.Interface, node string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// As a kubelet does: reading metrics takes the right to read metrics, anything else the right to the node.
		metrics := r.Method == http.MethodGet && strings.TrimSuffix(r.URL.Path, "/") == "/metrics/resource"
		var name string
		var groups []string
		switch token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); {
		case r.TLS != nil && len(r.TLS.VerifiedChains) > 0:
			user := r.TLS.VerifiedChains[0][0].Subject
			name, groups = user.CommonName, user.Organization
		// metrics-server has a service account's token and no certificate. A token is good for the metrics only.
		case metrics && bearer:
			review, err := client.AuthenticationV1().TokenReviews().Create(r.Context(),
				&authenticationv1.TokenReview{Spec: authenticationv1.TokenReviewSpec{Token: token}}, metav1.CreateOptions{})
			if err != nil {
				http.Error(w, "asking who this is: "+err.Error(), http.StatusInternalServerError)
				return
			}
			if !review.Status.Authenticated {
				http.Error(w, "the token is not of this cluster", http.StatusUnauthorized)
				return
			}
			name, groups = review.Status.User.Username, review.Status.User.Groups
		default:
			http.Error(w, "a client certificate of the cluster is needed", http.StatusUnauthorized)
			return
		}
		verb, part := "create", "proxy"
		if metrics {
			verb, part = "get", "metrics"
		}
		review, err := client.AuthorizationV1().SubjectAccessReviews().Create(r.Context(), &authorizationv1.SubjectAccessReview{
			Spec: authorizationv1.SubjectAccessReviewSpec{User: name, Groups: groups,
				ResourceAttributes: &authorizationv1.ResourceAttributes{Verb: verb, Resource: "nodes", Subresource: part, Name: node}},
		}, metav1.CreateOptions{})
		if err != nil {
			http.Error(w, "asking whether this is allowed: "+err.Error(), http.StatusInternalServerError)
			return
		}
		if !review.Status.Allowed {
			http.Error(w, name+" may not use this node", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ServingCertificate has the cluster sign a certificate for the node's API at ip, approving the request itself.
func ServingCertificate(ctx context.Context, client kubernetes.Interface, node string, ip net.IP) (tls.Certificate, error) {
	var none tls.Certificate
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return none, err
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject:     pkix.Name{CommonName: "system:node:" + node, Organization: []string{"system:nodes"}},
		IPAddresses: []net.IP{ip},
	}, key)
	if err != nil {
		return none, err
	}
	requests := client.CertificatesV1().CertificateSigningRequests()
	csr, err := requests.Create(ctx, &certificatesv1.CertificateSigningRequest{
		ObjectMeta: metav1.ObjectMeta{GenerateName: node + "-serving-"},
		Spec: certificatesv1.CertificateSigningRequestSpec{
			Request:    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}),
			SignerName: certificatesv1.KubeletServingSignerName,
			Usages:     []certificatesv1.KeyUsage{certificatesv1.UsageDigitalSignature, certificatesv1.UsageServerAuth},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		return none, fmt.Errorf("asking for a certificate: %w", err)
	}
	csr.Status.Conditions = append(csr.Status.Conditions, certificatesv1.CertificateSigningRequestCondition{
		Type: certificatesv1.CertificateApproved, Status: corev1.ConditionTrue, Reason: "VirtualNode"})
	if csr, err = requests.UpdateApproval(ctx, csr.Name, csr, metav1.UpdateOptions{}); err != nil {
		return none, fmt.Errorf("approving the certificate: %w", err)
	}
	for len(csr.Status.Certificate) == 0 {
		select {
		case <-ctx.Done():
			return none, fmt.Errorf("waiting for the certificate: %w", ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
		if csr, err = requests.Get(ctx, csr.Name, metav1.GetOptions{}); err != nil {
			return none, err
		}
	}
	private, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return none, err
	}
	return tls.X509KeyPair(csr.Status.Certificate, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private}))
}
