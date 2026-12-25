package console

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/url"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"
	"k8s.io/streaming/pkg/httpstream"
)

var (
	nodeClaims  = schema.GroupVersionResource{Group: "karpenter.sh", Version: "v1", Resource: "nodeclaims"}
	nodeClasses = schema.GroupVersionResource{Group: "karpenter.vx-karpenter.dev", Version: "v1alpha1", Resource: "virtaxnodeclasses"}
)

// Collector reads the cluster. What could not be read keeps its last value, so that nothing seems to vanish.
type Collector struct {
	Client  kubernetes.Interface
	Dynamic dynamic.Interface
	Options Options
	last    Input
}

// Collect gives what is in the cluster now, and what went wrong in reading it. A kind that the cluster does not know,
// as before Karpenter is installed, is simply empty.
func (c *Collector) Collect(ctx context.Context) (Input, []string) {
	var problems []string
	ok := func(what string, err error) bool {
		if err == nil {
			return true
		}
		if !apierrors.IsNotFound(err) {
			problems = append(problems, fmt.Sprintf("reading %s: %v", what, err))
		}
		return false
	}
	core, all := c.Client.CoreV1(), metav1.ListOptions{}
	if l, err := core.Nodes().List(ctx, all); ok("nodes", err) {
		c.last.Nodes = l.Items
	}
	if l, err := core.Pods("").List(ctx, all); ok("pods", err) {
		c.last.Pods = l.Items
	}
	if l, err := core.Services("").List(ctx, all); ok("services", err) {
		c.last.Services = l.Items
	}
	if l, err := core.Events("").List(ctx, metav1.ListOptions{Limit: 500}); ok("events", err) {
		c.last.Events = nil
		for _, e := range l.Items {
			switch e.InvolvedObject.Kind {
			case "Node", "Pod", "NodeClaim", "Deployment", "Service", "VirtaxNodeClass":
				c.last.Events = append(c.last.Events, e)
			}
		}
	}
	if l, err := c.Dynamic.Resource(nodeClaims).List(ctx, all); ok("node claims", err) {
		c.last.Claims = l.Items
	}
	if l, err := c.Dynamic.Resource(nodeClasses).List(ctx, all); ok("node classes", err) {
		c.last.Classes = l.Items
	}
	d, err := c.Client.AppsV1().Deployments(c.Options.Namespace).Get(ctx, c.Options.Deployment, metav1.GetOptions{})
	if ok("the demo deployment", err) {
		c.last.Deployment = d
	} else if apierrors.IsNotFound(err) {
		c.last.Deployment = nil
	}
	return c.last, problems
}

// Watch keeps the server's state up to date until ctx ends.
func (s *Server) Watch(ctx context.Context, c *Collector, every time.Duration) {
	assembler := NewAssembler(s.Options)
	said := ""
	for ctx.Err() == nil {
		one, cancel := context.WithTimeout(ctx, s.Timeout)
		in, problems := c.Collect(one)
		cancel()
		if ctx.Err() != nil {
			return
		}
		state := assembler.Assemble(in, time.Now())
		state.Errors = problems
		if now := fmt.Sprint(problems); now != said {
			said = now
			if len(problems) > 0 {
				log.Print(now)
			}
		}
		s.Publish(state)
		select {
		case <-ctx.Done():
		case <-time.After(every):
		}
	}
}

// PodExec runs commands through the API server, as kubectl exec does.
func PodExec(config *rest.Config, client kubernetes.Interface) Exec {
	return func(ctx context.Context, namespace, pod string, command []string, out io.Writer) (int, error) {
		to := client.CoreV1().RESTClient().Post().Resource("pods").Namespace(namespace).Name(pod).SubResource("exec").
			VersionedParams(&corev1.PodExecOptions{Command: command, Stdout: true, Stderr: true}, scheme.ParameterCodec).URL()
		executor, err := newExecutor(config, to)
		if err != nil {
			return 0, err
		}
		err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: out, Stderr: out})
		if exit, ok := err.(utilexec.ExitError); ok && exit.Exited() {
			return exit.ExitStatus(), nil
		}
		return 0, err
	}
}

func newExecutor(config *rest.Config, to *url.URL) (remotecommand.Executor, error) {
	spdy, err := remotecommand.NewSPDYExecutor(config, "POST", to)
	if err != nil {
		return nil, err
	}
	websocket, err := remotecommand.NewWebSocketExecutor(config, "GET", to.String())
	if err != nil {
		return nil, err
	}
	// Websockets first, and the older protocol where they cannot be had.
	return remotecommand.NewFallbackExecutor(websocket, spdy, func(err error) bool { return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err) })
}
