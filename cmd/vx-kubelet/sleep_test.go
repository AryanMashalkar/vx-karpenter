package main

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestEveryRealNodeMustBeWatched(t *testing.T) {
	node := func(name string, taints ...corev1.Taint) corev1.Node {
		return corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: corev1.NodeSpec{Taints: taints},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}
	}
	// A node that is not Ready runs no watcher, and is not waited for.
	down, silent := node("down"), node("silent")
	down.Status.Conditions[0].Status, silent.Status.Conditions = corev1.ConditionUnknown, nil
	nodes := realNodes([]corev1.Node{node("a"), node("virtax", corev1.Taint{Key: taint}), node("b"), down, silent})
	if !slices.Equal(nodes, []string{"a", "b"}) {
		t.Fatal(nodes)
	}
	c := newCoverage()
	c.heard("a")
	if !c.all(nodes).IsZero() {
		t.Fatal("covered with a node unwatched")
	}
	c.heard("b")
	if got := c.all(nodes); got.IsZero() || got != c.since["b"] {
		t.Fatal(got, c.since)
	}
}
