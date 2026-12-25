package console

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/url"
	"slices"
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
	read    map[string]bool
}

const (
	keptRead   = 500 // the newest events kept of all that were listed
	eventPages = 40  // the most pages of them followed in one read
)

// newestEvents lists every event, page by page, and gives the newest of those the page can draw, oldest first. The
// API lists by name, so the first page is not the latest news.
func newestEvents(ctx context.Context, list func(context.Context, metav1.ListOptions) (*corev1.EventList, error)) ([]corev1.Event, error) {
	options := metav1.ListOptions{Limit: 500}
	var kept []corev1.Event
	for range eventPages {
		l, err := list(ctx, options)
		if err != nil {
			return nil, err
		}
		for _, e := range l.Items {
			switch e.InvolvedObject.Kind {
			case "Node", "Pod", "NodeClaim", "Deployment", "Service", "VirtaxNodeClass":
				kept = append(kept, e)
			}
		}
		slices.SortStableFunc(kept, func(x, y corev1.Event) int { return eventTime(x).Compare(eventTime(y)) })
		kept = kept[max(0, len(kept)-keptRead):]
		if l.Continue == "" {
			break
		}
		options.Continue = l.Continue
	}
	return kept, nil
}

func eventTime(e corev1.Event) time.Time {
	switch {
	case !e.LastTimestamp.IsZero():
		return e.LastTimestamp.Time
	case !e.EventTime.IsZero():
		return e.EventTime.Time
	}
	return e.CreationTimestamp.Time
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
	if c.read == nil {
		c.read = map[string]bool{}
	}
	known := func(kind string, err error) bool {
		if ok(kind, err) {
			c.read[kind] = true
			return true
		}
		return false
	}
	core, all := c.Client.CoreV1(), metav1.ListOptions{}
	if l, err := core.Nodes().List(ctx, all); known("nodes", err) {
		c.last.Nodes = l.Items
	}
	if l, err := core.Pods("").List(ctx, all); known("pods", err) {
		c.last.Pods = l.Items
	}
	if l, err := core.Services("").List(ctx, all); ok("services", err) {
		c.last.Services = l.Items
	}
	if l, err := newestEvents(ctx, core.Events("").List); ok("events", err) {
		c.last.Events = l
	}
	claims, err := c.Dynamic.Resource(nodeClaims).List(ctx, all)
	if apierrors.IsNotFound(err) {
		c.read["claims"] = true // there are none to know of yet
	}
	if ok("node claims", err) {
		c.last.Claims, c.read["claims"] = claims.Items, true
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
	c.last.Unread = map[string]bool{"nodes": !c.read["nodes"], "pods": !c.read["pods"], "claims": !c.read["claims"]}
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
