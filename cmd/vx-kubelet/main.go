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
	"strconv"
	"syscall"
	"time"

	"github.com/virtual-kubelet/virtual-kubelet/node"
	"github.com/virtual-kubelet/virtual-kubelet/node/nodeutil"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/record"

	"github.com/AryanMashalkar/vx-karpenter/internal/clustername"
	"github.com/AryanMashalkar/vx-karpenter/internal/csi"
	"github.com/AryanMashalkar/vx-karpenter/internal/kubelet"
	"github.com/AryanMashalkar/vx-karpenter/internal/lb"
	"github.com/AryanMashalkar/vx-karpenter/internal/mesh"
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
	cluster, err := clustername.Get(ctx, os.Getenv("CLUSTER_NAME"), client)
	if err != nil {
		log.Fatal(err)
	}
	machines, err := virtax.Dial(os.Getenv("VIRTAX_API"), os.Getenv("VIRTAX_API_KEY"), cluster, []byte(os.Getenv("VIRTAX_CA")))
	if err != nil {
		log.Fatal(err)
	}
	// Whatever the cluster is named, pod machines say which one made them: nothing else is ever collected.
	if machines.ClusterUID, err = clustername.UID(ctx, client); err != nil {
		log.Fatal(err)
	}
	provider := pods.New(machines, network, csi.Claims{Client: client})
	// Pods annotated to be forked are captured once Ready, and their later replicas restored from that.
	provider.Forking = &pods.Forking{Points: machines, Patience: 2 * time.Minute, Event: events(client),
		Original: func(ctx context.Context, namespace, name string) (*corev1.Pod, error) {
			return client.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
		},
		ReplicaSet: func(ctx context.Context, namespace, name string) (*appsv1.ReplicaSet, error) {
			return client.AppsV1().ReplicaSets(namespace).Get(ctx, name, metav1.GetOptions{})
		}}
	// Idle pods annotated to sleep are hibernated, and woken by what is sent to them.
	provider.Sleeping = &pods.Sleeping{Machines: machines, Event: provider.Forking.Event}
	// The relay and the watchers are each given their token alone, never the API key. Pod machines are given the
	// relay's, and never the watchers'.
	token, watchToken := mesh.Token(os.Getenv("VIRTAX_API_KEY")), mesh.WatchToken(os.Getenv("VIRTAX_API_KEY"))
	go watch(ctx, client, env("POD_NAMESPACE", "vx-system"), watchToken, provider)
	go func() {
		for ctx.Err() == nil {
			err := publish(ctx, client, env("POD_NAMESPACE", "vx-system"), token, watchToken)
			if err == nil {
				return
			}
			log.Printf("the relay has no token yet: %v", err)
			time.Sleep(5 * time.Second)
		}
	}()
	// Pod machines have no kube-proxy: an agent put in each reaches Services through the relay on a real node.
	if program, err := os.ReadFile(env("MESH_BINARY", "/vx-mesh")); err != nil {
		log.Printf("pods cannot reach ClusterIP Services: %v", err)
	} else {
		provider.Join = join(machines, client, program, token)
	}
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
		ready(c.Node)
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
	// Before virtual-kubelet starts: what it finds here it does not create again, so running pods stay as they are.
	for {
		all, err := listPods(ctx, client)
		if err == nil {
			err = provider.Recover(ctx, name, all)
		}
		if err == nil {
			break
		}
		log.Printf("taking up the node's pods: %v", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
	go func() {
		for ctx.Err() == nil {
			if err := provider.Sync(ctx); err != nil {
				log.Print(err)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}()
	// Machines and disks left behind, as by pods deleted while this program was not running.
	go func() {
		for ctx.Err() == nil {
			one, cancel := context.WithTimeout(ctx, 5*time.Minute)
			err := provider.Collect(one, name, func(ctx context.Context) ([]corev1.Pod, error) { return listPods(ctx, client) })
			cancel()
			if err != nil {
				log.Print(err)
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Minute):
			}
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

// events gives what records an event on a pod.
func events(client kubernetes.Interface) func(*corev1.Pod, bool, string, string) {
	broadcaster := record.NewBroadcaster()
	broadcaster.StartRecordingToSink(&typedcorev1.EventSinkImpl{Interface: client.CoreV1().Events("")})
	recorder := broadcaster.NewRecorder(scheme.Scheme, corev1.EventSource{Component: "vx-kubelet"})
	return func(pod *corev1.Pod, warning bool, reason, message string) {
		kind := corev1.EventTypeNormal
		if warning {
			kind = corev1.EventTypeWarning
		}
		recorder.Event(pod, kind, reason, message)
	}
}

func listPods(ctx context.Context, client kubernetes.Interface) ([]corev1.Pod, error) {
	all, err := client.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	return all.Items, nil
}

// ready has the node say from the start that it is ready. Left unsaid until virtual-kubelet says so, a restart would
// show the node as not ready for a moment, and Kubernetes would mark its pods not ready.
func ready(node *corev1.Node) {
	for i, c := range node.Status.Conditions {
		status := corev1.ConditionFalse
		if c.Type == corev1.NodeReady {
			status = corev1.ConditionTrue
		}
		node.Status.Conditions[i].Status, node.Status.Conditions[i].Reason = status, "VirtualNode"
	}
}

// publish keeps the Secret that the relay and the watchers read their tokens from.
func publish(ctx context.Context, client kubernetes.Interface, namespace, token, watchToken string) error {
	secrets := client.CoreV1().Secrets(namespace)
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "vx-mesh"}, Data: map[string][]byte{"token": []byte(token), "watch-token": []byte(watchToken)}}
	_, err := secrets.Create(ctx, secret, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		_, err = secrets.Update(ctx, secret, metav1.UpdateOptions{})
	}
	return err
}

// join gives what puts the agent in a pod's machine.
func join(machines *virtax.Client, client kubernetes.Interface, program []byte, token string) func(context.Context, string, string) error {
	services, namespace := env("SERVICE_CIDR", "10.43.0.0/16"), env("POD_NAMESPACE", "vx-system")
	return func(ctx context.Context, machine, podNamespace string) error {
		relays, err := client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: "app=vx-relay"})
		if err != nil {
			return err
		}
		var relay string
		for _, p := range relays.Items {
			// One being replaced still runs for a moment.
			if p.Status.Phase == corev1.PodRunning && p.Status.HostIP != "" && p.DeletionTimestamp == nil {
				relay = net.JoinHostPort(p.Status.HostIP, strconv.Itoa(mesh.RelayPort))
			}
		}
		if relay == "" {
			return fmt.Errorf("no vx-relay pod is running in %s", namespace)
		}
		dns, err := client.CoreV1().Services("kube-system").Get(ctx, "kube-dns", metav1.GetOptions{})
		if err != nil {
			return err
		}
		return machines.Join(ctx, machine, program,
			[]string{"agent", "-relay", relay, "-services", services, "-dns", dns.Spec.ClusterIP, "-namespace", podNamespace},
			map[string]string{mesh.TokenEnv: token})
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
