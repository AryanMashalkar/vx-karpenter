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
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	certificatesv1 "k8s.io/api/certificates/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// allows lets only the user "apiserver" through, when asked for the node's proxy.
func allows() *fake.Clientset {
	k := fake.NewClientset()
	k.PrependReactor("create", "subjectaccessreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		r := a.(k8stesting.CreateAction).GetObject().(*authorizationv1.SubjectAccessReview).DeepCopy()
		at := r.Spec.ResourceAttributes
		r.Status.Allowed = r.Spec.User == "apiserver" && at.Resource == "nodes" && at.Subresource == "proxy" && at.Name == "virtax"
		return true, r, nil
	})
	return k
}

func TestOnlyACallerKubernetesLetsAtTheNodeGetsIn(t *testing.T) {
	ran := 0
	h := Authorize(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { ran++ }), allows(), "virtax")
	for user, want := range map[string]int{"": 401, "someone": 403, "apiserver": 200} {
		r := httptest.NewRequest("GET", "/containerLogs/a/b/c", nil)
		r.TLS = &tls.ConnectionState{}
		if user != "" {
			cert := &x509.Certificate{Subject: pkix.Name{CommonName: user}}
			r.TLS.VerifiedChains = [][]*x509.Certificate{{cert}}
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%q: %d, want %d", user, w.Code, want)
		}
	}
	if ran != 1 {
		t.Fatal(ran)
	}
}

func TestTheServingCertificateIsSignedByTheCluster(t *testing.T) {
	ca, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	k := fake.NewClientset()
	// The cluster's signer: it issues once the request is approved.
	k.PrependReactor("update", "certificatesigningrequests", func(a k8stesting.Action) (bool, runtime.Object, error) {
		csr := a.(k8stesting.UpdateAction).GetObject().(*certificatesv1.CertificateSigningRequest)
		block, _ := pem.Decode(csr.Spec.Request)
		asked, err := x509.ParseCertificateRequest(block.Bytes)
		if err != nil || csr.Spec.SignerName != certificatesv1.KubeletServingSignerName || asked.Subject.CommonName != "system:node:virtax" {
			t.Errorf("asked %v %v %v", asked.Subject, csr.Spec.SignerName, err)
		}
		template := &x509.Certificate{SerialNumber: big.NewInt(1), IPAddresses: asked.IPAddresses, NotAfter: time.Now().Add(time.Hour)}
		der, err := x509.CreateCertificate(rand.Reader, template, template, asked.PublicKey, ca)
		if err != nil {
			t.Error(err)
		}
		csr.Status.Certificate = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		return false, csr, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cert, err := ServingCertificate(ctx, k, "virtax", net.ParseIP("10.42.0.9"))
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil || len(leaf.IPAddresses) != 1 || leaf.IPAddresses[0].String() != "10.42.0.9" {
		t.Fatal(leaf.IPAddresses, err)
	}
}

// metrics-server may read the node's metrics with no more right than a kubelet would ask of it.
func TestMetricsAreReadWithTheRightToReadMetrics(t *testing.T) {
	k := fake.NewClientset()
	k.PrependReactor("create", "subjectaccessreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		review := a.(k8stesting.CreateAction).GetObject().(*authorizationv1.SubjectAccessReview)
		r := review.Spec.ResourceAttributes
		review.Status.Allowed = r.Verb == "get" && r.Subresource == "metrics"
		return true, review, nil
	})
	h := Authorize(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), k, "virtax")
	for request, want := range map[string]int{"GET /metrics/resource": 200, "GET /containerLogs/a/b/c": 403, "POST /metrics/resource": 403} {
		method, path, _ := strings.Cut(request, " ")
		r := httptest.NewRequest(method, path, nil)
		r.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{{Subject: pkix.Name{CommonName: "metrics-server"}}}}}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: %d, want %d", request, w.Code, want)
		}
	}
}

// metrics-server says who it is with its service account's token, not with a certificate. A token opens the metrics
// and nothing else.
func TestATokenOpensTheMetricsAndNothingElse(t *testing.T) {
	k := fake.NewClientset()
	k.PrependReactor("create", "tokenreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		review := a.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenReview)
		if review.Spec.Token == "good" {
			review.Status.Authenticated = true
			review.Status.User = authenticationv1.UserInfo{Username: "system:serviceaccount:kube-system:metrics-server"}
		}
		return true, review, nil
	})
	k.PrependReactor("create", "subjectaccessreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		review := a.(k8stesting.CreateAction).GetObject().(*authorizationv1.SubjectAccessReview)
		review.Status.Allowed = review.Spec.User == "system:serviceaccount:kube-system:metrics-server"
		return true, review, nil
	})
	h := Authorize(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), k, "virtax")
	for _, c := range []struct {
		path, token string
		want        int
	}{
		{"/metrics/resource", "good", 200},
		{"/metrics/resource", "bad", 401},
		{"/metrics/resource", "", 401},
		{"/containerLogs/a/b/c", "good", 401},
		{"/exec/a/b/c", "good", 401},
	} {
		r := httptest.NewRequest("GET", c.path, nil)
		r.TLS = &tls.ConnectionState{}
		if c.token != "" {
			r.Header.Set("Authorization", "Bearer "+c.token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Fatalf("%s with %q: %d, want %d", c.path, c.token, w.Code, c.want)
		}
	}
}
