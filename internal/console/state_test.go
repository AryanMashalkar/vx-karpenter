package console

import (
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

var t0 = time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

func at(s float64) metav1.Time {
	return metav1.NewTime(t0.Add(time.Duration(s * float64(time.Second))))
}

func node(name string, ready bool, labels map[string]string, created float64) corev1.Node {
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	return corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels, CreationTimestamp: at(created)},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: status, LastTransitionTime: at(created + 3)}}}}
}

func claim(name, nodeName string, conditions map[string]float64, created float64) unstructured.Unstructured {
	var cs []any
	for t, s := range conditions {
		cs = append(cs, map[string]any{"type": t, "status": "True", "lastTransitionTime": at(s).UTC().Format(time.RFC3339)})
	}
	u := unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "karpenter.sh/v1", "kind": "NodeClaim",
		"metadata": map[string]any{"name": name, "creationTimestamp": at(created).UTC().Format(time.RFC3339)},
		"status":   map[string]any{"nodeName": nodeName, "conditions": cs},
	}}
	return u
}

func pod(ns, name, nodeName string, phase corev1.PodPhase, ready bool, labels map[string]string) corev1.Pod {
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID("u-" + name), Labels: labels, CreationTimestamp: at(1)},
		Spec: corev1.PodSpec{NodeName: nodeName, Containers: []corev1.Container{{Name: "c", Image: "busybox",
			Env: []corev1.EnvVar{{Name: "SECRET", Value: "hunter2"}}}}},
		Status: corev1.PodStatus{Phase: phase, PodIP: "10.0.0.1", Conditions: []corev1.PodCondition{
			{Type: corev1.PodScheduled, Status: corev1.ConditionTrue, LastTransitionTime: at(2)},
			{Type: corev1.PodReady, Status: status, LastTransitionTime: at(5)}},
			ContainerStatuses: []corev1.ContainerStatus{{RestartCount: 2, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: at(4)}}}}}}
}

func options() Options {
	return Options{Namespace: "vx-demo", Deployment: "work", MaxReplicas: 4, VirtualNode: "virtax", Started: t0.Add(time.Hour)}
}

func TestAssembleNodes(t *testing.T) {
	in := Input{Nodes: []corev1.Node{
		node("server", true, nil, 0),
		node("work-abc", false, map[string]string{"karpenter.sh/nodepool": "default"}, 10),
		node("virtax", true, map[string]string{"type": "virtual-kubelet"}, 0),
	}, Claims: []unstructured.Unstructured{claim("work-abc", "work-abc", map[string]float64{"Launched": 11, "Registered": 12}, 9)}}
	s := NewAssembler(options()).Assemble(in, t0.Add(time.Minute))
	kinds := map[string]string{}
	for _, n := range s.Nodes {
		kinds[n.Name] = n.Kind
	}
	want := map[string]string{"server": "server", "work-abc": "restored", "virtax": "virtual"}
	for k, v := range want {
		if kinds[k] != v {
			t.Errorf("%s is %q, want %q", k, kinds[k], v)
		}
	}
	if len(s.Claims) != 1 || s.Claims[0].Node != "work-abc" {
		t.Fatalf("claims: %+v", s.Claims)
	}
	m := s.Claims[0].Marks
	if m["launched"].At != at(11).UnixMilli() || m["launched"].Source != "api" || m["created"].At != at(9).UnixMilli() {
		t.Errorf("marks of an old claim come from the API: %+v", m)
	}
	if _, ok := m["ready"]; ok {
		t.Error("a claim that is not Ready has no ready mark")
	}
}

// Objects made while the console watches are timed by when it saw each change, which is finer than the API's seconds.
func TestMarksAreObservedForNewObjects(t *testing.T) {
	o := options()
	o.Started = t0
	a := NewAssembler(o)
	a.Assemble(Input{}, t0)
	in := Input{Claims: []unstructured.Unstructured{claim("c1", "", nil, 5)}}
	first := a.Assemble(in, t0.Add(5200*time.Millisecond))
	if m := first.Claims[0].Marks["created"]; m.Source != "seen" || m.At != t0.Add(5200*time.Millisecond).UnixMilli() {
		t.Fatalf("created: %+v", m)
	}
	in.Claims = []unstructured.Unstructured{claim("c1", "n1", map[string]float64{"Launched": 6}, 5)}
	a.Assemble(in, t0.Add(6700*time.Millisecond))
	third := a.Assemble(in, t0.Add(9*time.Second))
	if m := third.Claims[0].Marks["launched"]; m.At != t0.Add(6700*time.Millisecond).UnixMilli() {
		t.Errorf("the first sight is kept: %+v", m)
	}
}

// The API server's clock may differ from ours: the times of one object must all come from one of them.
func TestOneClockForAnObject(t *testing.T) {
	o := options()
	o.Started = t0
	a := NewAssembler(o)
	// The API server is five minutes behind, and the claim was there before the console.
	old := Input{Claims: []unstructured.Unstructured{claim("c1", "", nil, -300)}}
	a.Assemble(old, t0.Add(time.Second))
	old.Claims = []unstructured.Unstructured{claim("c1", "n1", map[string]float64{"Launched": -297}, -300)}
	m := a.Assemble(old, t0.Add(4*time.Second)).Claims[0].Marks
	if m["created"].Source != "api" || m["launched"].Source != "api" || m["launched"].At-m["created"].At != 3000 {
		t.Errorf("old object: %+v", m)
	}
	// Five seconds behind, and made while the console watches: all of it by what the console saw.
	in := Input{Claims: []unstructured.Unstructured{claim("c2", "", nil, 5)}}
	a.Assemble(in, t0.Add(10*time.Second))
	in.Claims = []unstructured.Unstructured{claim("c2", "n2", map[string]float64{"Launched": 7}, 5)}
	m = a.Assemble(in, t0.Add(12*time.Second)).Claims[0].Marks
	if m["created"].Source != "seen" || m["launched"].At-m["created"].At != 2000 {
		t.Errorf("new object: %+v", m)
	}
}

func TestAssemblePods(t *testing.T) {
	in := Input{Pods: []corev1.Pod{
		pod("vx-demo", "a", "n1", corev1.PodRunning, true, map[string]string{"app": "work"}),
		pod("kube-system", "dns", "server", corev1.PodRunning, true, nil),
		pod("vx-demo", "m", "virtax", corev1.PodPending, false, nil),
	}}
	s := NewAssembler(options()).Assemble(in, t0.Add(time.Minute))
	by := map[string]Pod{}
	for _, p := range s.Pods {
		by[p.Name] = p
	}
	if !by["a"].Actions || by["dns"].Actions {
		t.Error("actions are only offered for pods of the demo namespace")
	}
	if !by["m"].Machine || by["a"].Machine {
		t.Error("only pods of the virtual node are machines")
	}
	steady := pod("vx-demo", "s", "n1", corev1.PodRunning, true, nil)
	steady.Status.ContainerStatuses[0].RestartCount = 0
	one := NewAssembler(options()).Assemble(Input{Pods: []corev1.Pod{steady}}, t0.Add(time.Minute)).Pods[0]
	if by["a"].Restarts != 2 || one.Marks["running"].At != at(4).UnixMilli() || one.Marks["ready"].At != at(5).UnixMilli() {
		t.Errorf("pods: %+v %+v", by["a"], one)
	}
	// Nothing of a pod's environment leaves the server.
	if got := jsonOf(t, s); contains(got, "hunter2") {
		t.Error("the state holds a pod's environment")
	}
}

func TestAssemblePointsServicesEventsDeployment(t *testing.T) {
	class := unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "default"},
		"spec":     map[string]any{"point": "pnt_1", "network": "net_1"},
		"status": map[string]any{"conditions": []any{
			map[string]any{"type": "Ready", "status": "False", "reason": "UnhealthyDependents", "message": "no such point"}}}}}
	replicas := int32(2)
	in := Input{
		Classes:    []unstructured.Unstructured{class},
		Deployment: &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: &replicas}},
		Services: []corev1.Service{{ObjectMeta: metav1.ObjectMeta{Namespace: "vx-demo", Name: "web"},
			Spec:   corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer, Selector: map[string]string{"app": "work"}, Ports: []corev1.ServicePort{{Port: 80}}},
			Status: corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{Ingress: []corev1.LoadBalancerIngress{{IP: "1.2.3.4"}}}}}},
		Pods: []corev1.Pod{pod("vx-demo", "a", "n1", corev1.PodRunning, true, map[string]string{"app": "work"}),
			pod("vx-demo", "b", "n1", corev1.PodPending, false, map[string]string{"app": "work"}),
			pod("other", "c", "n1", corev1.PodRunning, true, map[string]string{"app": "work"})},
		Events: []corev1.Event{{ObjectMeta: metav1.ObjectMeta{UID: "e1"}, Type: "Normal", Reason: "Nominated", Message: "pod should schedule",
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "a"}, LastTimestamp: at(3)}},
	}
	s := NewAssembler(options()).Assemble(in, t0.Add(time.Minute))
	if len(s.Points) != 1 || s.Points[0].Ready || s.Points[0].Point != "pnt_1" || s.Points[0].Message != "no such point" {
		t.Errorf("points: %+v", s.Points)
	}
	if s.Cluster.Replicas != 2 || s.Cluster.MaxReplicas != 4 || s.Cluster.Namespace != "vx-demo" {
		t.Errorf("cluster: %+v", s.Cluster)
	}
	if len(s.Services) != 1 || len(s.Services[0].Pods) != 1 || s.Services[0].Pods[0] != "vx-demo/a" {
		t.Fatalf("a service sends to the ready pods it selects in its namespace: %+v", s.Services)
	}
	if got := s.Services[0].Ingress; len(got) != 1 || got[0] != "1.2.3.4:80" {
		t.Errorf("ingress: %v", got)
	}
	if len(s.Events) != 1 || s.Events[0].Object != "Pod/a" {
		t.Errorf("events: %+v", s.Events)
	}
}
