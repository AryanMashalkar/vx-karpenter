// vx-kubelet adds a node to Kubernetes whose pods each run as a virtax machine, and gives Services of type
// LoadBalancer public ports of virtax.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/virtual-kubelet/virtual-kubelet/node"
	"github.com/virtual-kubelet/virtual-kubelet/node/nodeutil"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/AryanMashalkar/vx-karpenter/internal/csi"
	"github.com/AryanMashalkar/vx-karpenter/internal/kubelet"
	"github.com/AryanMashalkar/vx-karpenter/internal/lb"
	"github.com/AryanMashalkar/vx-karpenter/internal/pods"
	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
)

// Taint keeps a pod off the node unless it asks for it.
const taint = "virtual-kubelet.io/provider"

func env(name, otherwise string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return otherwise
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	network := os.Getenv("VIRTAX_NETWORK")
	if network == "" {
		log.Fatal("VIRTAX_NETWORK is not set: the network pod machines join, which the cluster's nodes must be on")
	}
	machines, err := virtax.Dial(os.Getenv("VIRTAX_API"), os.Getenv("VIRTAX_API_KEY"), env("CLUSTER_NAME", "default"), []byte(os.Getenv("VIRTAX_CA")))
	if err != nil {
		log.Fatal(err)
	}
	// An empty KUBECONFIG means the program runs inside the cluster.
	config, err := clientcmd.BuildConfigFromFlags("", os.Getenv("KUBECONFIG"))
	if err != nil {
		log.Fatal(err)
	}
	config.QPS, config.Burst = 50, 100
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		log.Fatal(err)
	}
	provider := pods.New(machines, network, csi.Claims{Client: client})
	// The CSI driver, served for the external-provisioner beside this program.
	if socket := os.Getenv("CSI_SOCKET"); socket != "" {
		go func() {
			if err := csi.Serve(ctx, socket, machines); err != nil {
				log.Fatal(err)
			}
		}()
	}
	name := env("NODE_NAME", "virtax")
	options := []nodeutil.NodeOpt{nodeutil.WithClient(client)}
	// Inside the cluster the node has an address the API server can call, for kubectl logs and exec.
	ip := net.ParseIP(os.Getenv("POD_IP"))
	if ip != nil {
		serving, err := serve(ctx, client, name, ip)
		if err != nil {
			log.Fatal(err)
		}
		options = append(options, serving...)
	}
	n, err := nodeutil.NewNode(name, func(c nodeutil.ProviderConfig) (nodeutil.Provider, node.NodeProvider, error) {
		c.Node.Spec.Taints = []corev1.Taint{{Key: taint, Value: "virtax", Effect: corev1.TaintEffectNoSchedule}}
		c.Node.Labels["kubernetes.io/os"] = "linux"
		c.Node.Labels["kubernetes.io/arch"] = "amd64"
		room := corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(env("NODE_CPU", "64")),
			corev1.ResourceMemory: resource.MustParse(env("NODE_MEMORY", "256Gi")),
			corev1.ResourcePods:   resource.MustParse(env("NODE_PODS", "200")),
		}
		c.Node.Status.Capacity, c.Node.Status.Allocatable = room, room
		if ip != nil {
			c.Node.Status.Addresses = []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: ip.String()}}
			c.Node.Status.DaemonEndpoints.KubeletEndpoint.Port = port
		}
		return provider, nil, nil
	}, options...)
	if err != nil {
		log.Fatal(err)
	}
	go func() {
		for ctx.Err() == nil {
			if err := provider.Sync(ctx); err != nil {
				log.Print(err)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}()
	balancer := &lb.Controller{Cloud: machines, Client: client, Network: network, Range: env("VIRTAX_PORT_RANGE", "ports")}
	go func() {
		for ctx.Err() == nil {
			if err := balancer.Sync(ctx); err != nil {
				log.Print(err)
			}
			time.Sleep(time.Second)
		}
	}()
	if err := n.Run(ctx); err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}

const port = 10250

// serve makes the node answer as a kubelet does: over TLS, with a certificate the cluster signed, to callers the
// cluster lets at the node.
func serve(ctx context.Context, client kubernetes.Interface, name string, ip net.IP) ([]nodeutil.NodeOpt, error) {
	wait, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	certificate, err := kubelet.ServingCertificate(wait, client, name, ip)
	if err != nil {
		return nil, err
	}
	// Where the cluster says which CA its API server's own certificate comes from.
	authentication, err := client.CoreV1().ConfigMaps("kube-system").Get(wait, "extension-apiserver-authentication", metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	callers := x509.NewCertPool()
	if !callers.AppendCertsFromPEM([]byte(authentication.Data["client-ca-file"])) {
		return nil, errors.New("the cluster names no client CA")
	}
	mux := http.NewServeMux()
	return []nodeutil.NodeOpt{nodeutil.AttachProviderRoutes(mux), func(c *nodeutil.NodeConfig) error {
		c.HTTPListenAddr = fmt.Sprintf(":%d", port)
		c.Handler = kubelet.Authorize(mux, client, name)
		c.TLSConfig = &tls.Config{Certificates: []tls.Certificate{certificate}, ClientCAs: callers,
			ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS12}
		return nil
	}}, nil
}
