// vx-kubelet adds a node to Kubernetes whose pods each run as a virtax machine, and gives Services of type
// LoadBalancer public ports of virtax.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/virtual-kubelet/virtual-kubelet/node"
	"github.com/virtual-kubelet/virtual-kubelet/node/nodeutil"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/AryanMashalkar/vx-karpenter/internal/csi"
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
	machines, err := virtax.Dial(os.Getenv("VIRTAX_API"), os.Getenv("VIRTAX_API_KEY"), env("CLUSTER_NAME", "default"))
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
	n, err := nodeutil.NewNode(env("NODE_NAME", "virtax"), func(c nodeutil.ProviderConfig) (nodeutil.Provider, node.NodeProvider, error) {
		c.Node.Spec.Taints = []corev1.Taint{{Key: taint, Value: "virtax", Effect: corev1.TaintEffectNoSchedule}}
		c.Node.Labels["kubernetes.io/os"] = "linux"
		c.Node.Labels["kubernetes.io/arch"] = "amd64"
		room := corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(env("NODE_CPU", "64")),
			corev1.ResourceMemory: resource.MustParse(env("NODE_MEMORY", "256Gi")),
			corev1.ResourcePods:   resource.MustParse(env("NODE_PODS", "200")),
		}
		c.Node.Status.Capacity, c.Node.Status.Allocatable = room, room
		return provider, nil, nil
	}, nodeutil.WithClient(client))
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
