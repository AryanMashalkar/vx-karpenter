// Package console is what vx-console serves: the cluster's state as the web page draws it, and the few things the
// page may do to it.
package console

import (
	"cmp"
	"maps"
	"net"
	"slices"
	"strconv"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Options is what the state is assembled with.
type Options struct {
	Namespace   string // the demo namespace: the only one where anything may be done
	Deployment  string
	MaxReplicas int32
	VirtualNode string
	Started     time.Time     // what was made well before this is timed by the API's own times, to the second
	Every       time.Duration // how often the cluster is read, for the page to say
}

// Input is what was read from the cluster.
type Input struct {
	Nodes      []corev1.Node
	Claims     []unstructured.Unstructured // karpenter.sh NodeClaims
	Classes    []unstructured.Unstructured // VirtaxNodeClasses
	Pods       []corev1.Pod
	Services   []corev1.Service
	Events     []corev1.Event
	Deployment *appsv1.Deployment
	// Unread names the kinds ("nodes", "claims", "pods") that have never yet been listed: what is found of them
	// later was not necessarily made while we watched.
	Unread map[string]bool
}

// Mark is when something happened: At in Unix milliseconds, Source "seen" (this program saw it change) or "api" (a
// time the API server keeps, to the second).
type Mark struct {
	At     int64  `json:"at"`
	Source string `json:"src"`
}

type Marks map[string]Mark

type Cluster struct {
	Namespace   string `json:"namespace"`
	Deployment  string `json:"deployment"`
	Replicas    int32  `json:"replicas"`
	MaxReplicas int32  `json:"maxReplicas"`
	VirtualNode string `json:"virtualNode"`
	PollMillis  int64  `json:"pollMs,omitempty"` // how often the cluster is read
}

type Point struct {
	Class   string `json:"class"`
	Point   string `json:"point"`
	Network string `json:"network"`
	Ready   bool   `json:"ready"`
	Message string `json:"message,omitempty"`
}

type Node struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"` // server, restored or virtual
	Ready  bool   `json:"ready"`
	CPU    string `json:"cpu,omitempty"`
	Memory string `json:"memory,omitempty"`
	Marks  Marks  `json:"marks"`
	// Deleting is set once the node is on its way out.
	Deleting bool `json:"deleting,omitempty"`
}

type Claim struct {
	Name     string `json:"name"`
	Node     string `json:"node,omitempty"`
	Deleting bool   `json:"deleting,omitempty"`
	Marks    Marks  `json:"marks"`
}

type Pod struct {
	Namespace string `json:"ns"`
	Name      string `json:"name"`
	UID       string `json:"uid"`
	Node      string `json:"node,omitempty"`
	Phase     string `json:"phase"`
	Reason    string `json:"reason,omitempty"`
	Ready     bool   `json:"ready"`
	IP        string `json:"ip,omitempty"`
	Image     string `json:"image,omitempty"`
	Restarts  int32  `json:"restarts,omitempty"`
	Machine   bool   `json:"machine"` // a virtax machine of its own
	Actions   bool   `json:"actions"` // logs, exec and delete are offered
	Deleting  bool   `json:"deleting,omitempty"`
	Marks     Marks  `json:"marks"`
}

type Service struct {
	Namespace string   `json:"ns"`
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Ports     []int32  `json:"ports"`
	Ingress   []string `json:"ingress,omitempty"`
	Pods      []string `json:"pods"` // the ready pods it selects
}

type Event struct {
	ID      string `json:"id"`
	At      int64  `json:"at"`
	Type    string `json:"type"`
	Reason  string `json:"reason"`
	Object  string `json:"object"`
	Message string `json:"message"`
}

// State is all the page is given. It holds no credential and nothing of a pod's environment.
type State struct {
	Cluster  Cluster   `json:"cluster"`
	Points   []Point   `json:"points"`
	Nodes    []Node    `json:"nodes"`
	Claims   []Claim   `json:"claims"`
	Pods     []Pod     `json:"pods"`
	Services []Service `json:"services"`
	Events   []Event   `json:"events"`
	Errors   []string  `json:"errors,omitempty"`
}

const (
	keptEvents   = 40
	longestEvent = 300
)

// Assembler makes states, keeping what it saw of when things changed.
type Assembler struct {
	options Options
	mu      sync.Mutex
	seen    map[string]*history // by kind and UID or name
	read    map[string]bool     // the kinds that have been read at least once
}

func NewAssembler(o Options) *Assembler {
	return &Assembler{options: o, seen: map[string]*history{}, read: map[string]bool{}}
}

// How far the API server's clock may be from ours, and how long after the start a kind may first be readable.
const skew = time.Minute

type history struct {
	marks Marks
	fresh bool // made while we watched: all its marks are what we saw, otherwise all are the API's where it has them
}

// marks keeps the first time each mark of an object was seen. api holds the marks that have happened, with the
// API's time for each, which may be zero where the API keeps none.
func (a *Assembler) marks(kind, key string, created, now time.Time, api map[string]time.Time, live map[string]bool) Marks {
	live[key] = true
	kept := a.seen[key]
	if kept == nil {
		// One that was not there at the first read, and is not old either.
		kept = &history{marks: Marks{}, fresh: a.read[kind] && !created.Before(a.options.Started.Add(-skew))}
		a.seen[key] = kept
	}
	for name, t := range api {
		if _, ok := kept.marks[name]; ok {
			continue
		}
		if kept.fresh || t.IsZero() {
			// An old object with no time for this is timed only if it changes while watched.
			if !kept.fresh && !a.read[kind] {
				continue
			}
			kept.marks[name] = Mark{now.UnixMilli(), "seen"}
			continue
		}
		kept.marks[name] = Mark{t.UnixMilli(), "api"}
	}
	return maps.Clone(kept.marks)
}

// Assemble makes the state of what was read at now.
func (a *Assembler) Assemble(in Input, now time.Time) State {
	a.mu.Lock()
	defer a.mu.Unlock()
	live := map[string]bool{}
	o := a.options
	s := State{
		Cluster: Cluster{Namespace: o.Namespace, Deployment: o.Deployment, MaxReplicas: o.MaxReplicas, VirtualNode: o.VirtualNode, PollMillis: o.Every.Milliseconds()},
		Points:  []Point{}, Nodes: []Node{}, Claims: []Claim{}, Pods: []Pod{}, Services: []Service{}, Events: []Event{},
	}
	if in.Deployment != nil && in.Deployment.Spec.Replicas != nil {
		s.Cluster.Replicas = *in.Deployment.Spec.Replicas
	}
	for _, c := range in.Classes {
		p := Point{Class: c.GetName()}
		p.Point, _, _ = unstructured.NestedString(c.Object, "spec", "point")
		p.Network, _, _ = unstructured.NestedString(c.Object, "spec", "network")
		for _, cond := range conditions(c) {
			if cond.kind == "Ready" {
				p.Ready = cond.true
				if !cond.true {
					p.Message = cond.message
				}
			}
		}
		s.Points = append(s.Points, p)
	}
	for _, c := range in.Claims {
		made := c.GetCreationTimestamp().Time
		api := map[string]time.Time{"created": made}
		for _, cond := range conditions(c) {
			name := map[string]string{"Launched": "launched", "Registered": "registered", "Initialized": "initialized", "Ready": "ready"}[cond.kind]
			if name != "" && cond.true {
				api[name] = cond.since
			}
		}
		out := Claim{Name: c.GetName(), Deleting: c.GetDeletionTimestamp() != nil}
		out.Node, _, _ = unstructured.NestedString(c.Object, "status", "nodeName")
		out.Marks = a.marks("claims", "claim/"+c.GetName()+"/"+string(c.GetUID()), made, now, api, live)
		s.Claims = append(s.Claims, out)
	}
	for _, n := range in.Nodes {
		out := Node{Name: n.Name, Kind: "server", Deleting: n.DeletionTimestamp != nil}
		switch {
		case n.Name == o.VirtualNode || n.Labels["type"] == "virtual-kubelet":
			out.Kind = "virtual"
		case n.Labels["karpenter.sh/nodepool"] != "":
			out.Kind = "restored"
		}
		if q, ok := n.Status.Capacity[corev1.ResourceCPU]; ok {
			out.CPU = q.String()
		}
		if q, ok := n.Status.Capacity[corev1.ResourceMemory]; ok {
			out.Memory = q.String()
		}
		api := map[string]time.Time{"created": n.CreationTimestamp.Time}
		for _, c := range n.Status.Conditions {
			if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
				out.Ready = true
				api["ready"] = c.LastTransitionTime.Time
			}
		}
		out.Marks = a.marks("nodes", "node/"+n.Name+"/"+string(n.UID), n.CreationTimestamp.Time, now, api, live)
		s.Nodes = append(s.Nodes, out)
	}
	for _, p := range in.Pods {
		out := Pod{Namespace: p.Namespace, Name: p.Name, UID: string(p.UID), Node: p.Spec.NodeName, Phase: string(p.Status.Phase),
			Reason: p.Status.Reason, IP: p.Status.PodIP, Machine: p.Spec.NodeName == o.VirtualNode, Actions: p.Namespace == o.Namespace,
			Deleting: p.DeletionTimestamp != nil}
		if len(p.Spec.Containers) > 0 {
			out.Image = p.Spec.Containers[0].Image
		}
		api := map[string]time.Time{"created": p.CreationTimestamp.Time}
		if p.Spec.NodeName != "" {
			api["scheduled"] = time.Time{}
		}
		if p.Status.Phase == corev1.PodRunning {
			api["running"] = time.Time{}
		}
		for _, c := range p.Status.Conditions {
			switch {
			case c.Type == corev1.PodScheduled && c.Status == corev1.ConditionTrue:
				api["scheduled"] = c.LastTransitionTime.Time
			case c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue:
				out.Ready = true
				api["ready"] = c.LastTransitionTime.Time
			}
		}
		for _, c := range p.Status.ContainerStatuses {
			out.Restarts += c.RestartCount
			if c.State.Running != nil && p.Status.Phase == corev1.PodRunning {
				api["running"] = c.State.Running.StartedAt.Time
			}
			if w := c.State.Waiting; w != nil && out.Reason == "" {
				out.Reason = w.Reason
			}
		}
		// After a restart, Running and Ready are the latest ones: no time from creation can be told by them.
		out.Marks = a.marks("pods", "pod/"+string(p.UID), p.CreationTimestamp.Time, now, api, live)
		if out.Restarts > 0 {
			delete(out.Marks, "running")
			delete(out.Marks, "ready")
		}
		s.Pods = append(s.Pods, out)
	}
	for _, svc := range in.Services {
		out := Service{Namespace: svc.Namespace, Name: svc.Name, Type: string(svc.Spec.Type), Ports: []int32{}, Pods: []string{}}
		for _, p := range svc.Spec.Ports {
			out.Ports = append(out.Ports, p.Port)
		}
		for _, in := range svc.Status.LoadBalancer.Ingress {
			host := cmp.Or(in.IP, in.Hostname)
			port := int32(0)
			if len(in.Ports) > 0 {
				port = in.Ports[0].Port
			} else if len(svc.Spec.Ports) > 0 {
				port = svc.Spec.Ports[0].Port
			}
			out.Ingress = append(out.Ingress, net.JoinHostPort(host, strconv.Itoa(int(port))))
		}
		// Only those the page can draw something of: a selector's ready pods.
		for _, p := range in.Pods {
			if p.Namespace == svc.Namespace && selects(svc.Spec.Selector, p.Labels) && ready(p) {
				out.Pods = append(out.Pods, p.Namespace+"/"+p.Name)
			}
		}
		slices.Sort(out.Pods)
		s.Services = append(s.Services, out)
	}
	for _, e := range in.Events {
		when := e.LastTimestamp.Time
		if when.IsZero() {
			when = e.EventTime.Time
		}
		if when.IsZero() {
			when = e.CreationTimestamp.Time
		}
		message := e.Message
		if len(message) > longestEvent {
			message = message[:longestEvent] + "…"
		}
		s.Events = append(s.Events, Event{ID: string(e.UID), At: when.UnixMilli(), Type: e.Type, Reason: e.Reason,
			Object: e.InvolvedObject.Kind + "/" + e.InvolvedObject.Name, Message: message})
	}
	slices.SortFunc(s.Events, func(x, y Event) int { return cmp.Or(cmp.Compare(x.At, y.At), cmp.Compare(x.ID, y.ID)) })
	s.Events = s.Events[max(0, len(s.Events)-keptEvents):]
	// In a set order, so that a state that has not changed reads the same.
	slices.SortFunc(s.Points, func(x, y Point) int { return cmp.Compare(x.Class, y.Class) })
	slices.SortFunc(s.Nodes, func(x, y Node) int { return cmp.Compare(x.Name, y.Name) })
	slices.SortFunc(s.Claims, func(x, y Claim) int { return cmp.Compare(x.Name, y.Name) })
	slices.SortFunc(s.Pods, func(x, y Pod) int { return cmp.Or(cmp.Compare(x.Namespace, y.Namespace), cmp.Compare(x.Name, y.Name)) })
	slices.SortFunc(s.Services, func(x, y Service) int {
		return cmp.Or(cmp.Compare(x.Namespace, y.Namespace), cmp.Compare(x.Name, y.Name))
	})
	maps.DeleteFunc(a.seen, func(k string, _ *history) bool { return !live[k] })
	for _, kind := range []string{"nodes", "claims", "pods"} {
		a.read[kind] = a.read[kind] || !in.Unread[kind]
	}
	return s
}

type condition struct {
	kind, message string
	true          bool
	since         time.Time
}

func conditions(u unstructured.Unstructured) []condition {
	list, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	var out []condition
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		str := func(k string) string { v, _ := m[k].(string); return v }
		since, _ := time.Parse(time.RFC3339, str("lastTransitionTime"))
		out = append(out, condition{kind: str("type"), message: str("message"), true: str("status") == "True", since: since})
	}
	return out
}

func selects(selector, labels map[string]string) bool {
	for k, v := range selector {
		if got, ok := labels[k]; !ok || got != v {
			return false
		}
	}
	return len(selector) > 0
}

func ready(p corev1.Pod) bool {
	return p.DeletionTimestamp == nil && slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	})
}
