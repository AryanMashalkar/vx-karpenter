package main

import (
	"context"
	"log"
	"net"
	"strconv"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/AryanMashalkar/vx-karpenter/internal/mesh"
)

// coverage knows which real nodes have their traffic watched, and since when.
type coverage struct {
	mu     sync.Mutex
	since  map[string]time.Time // by node, while its watcher is heard
	dialed map[string]bool      // addresses being talked to
}

func newCoverage() *coverage {
	return &coverage{since: map[string]time.Time{}, dialed: map[string]bool{}}
}

// all gives since when every one of the nodes has been watched, or zero when one is not.
func (c *coverage) all(nodes []string) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	var latest time.Time
	for _, node := range nodes {
		since, ok := c.since[node]
		if !ok {
			return time.Time{}
		}
		if since.After(latest) {
			latest = since
		}
	}
	return latest
}

func (c *coverage) heard(node string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.since[node]; !ok {
		c.since[node] = time.Now()
	}
}

// realNodes are those where pods' traffic passes and a watcher can be waited for: the Ready ones, and not the virtual
// ones, which have no network of their own.
func realNodes(nodes []corev1.Node) []string {
	var out []string
next:
	for _, n := range nodes {
		for _, t := range n.Spec.Taints {
			if t.Key == taint {
				continue next
			}
		}
		for _, c := range n.Status.Conditions {
			if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
				out = append(out, n.Name)
			}
		}
	}
	return out
}

// sleeper is what the watching needs of the provider.
type sleeper interface {
	Watched() []string
	Traffic([]string)
	Rest(time.Time)
}

// watch talks to the watcher on each real node (deploy/sleep.yaml), and puts idle pods to sleep while every node has
// one. Without the watchers no pod sleeps.
func watch(ctx context.Context, client kubernetes.Interface, namespace, token string, provider sleeper) {
	covered := newCoverage()
	var nodes []string
	var listed time.Time
	for ctx.Err() == nil {
		if time.Since(listed) >= 2*time.Second {
			listed = time.Now()
			all, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
			pods, err2 := client.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: "app=vx-watch"})
			if err != nil || err2 != nil {
				log.Printf("watching for traffic: %v %v", err, err2)
			} else {
				nodes = realNodes(all.Items)
				for _, pod := range pods.Items {
					if pod.Status.Phase == corev1.PodRunning && pod.Status.HostIP != "" && pod.DeletionTimestamp == nil {
						covered.talk(ctx, pod.Spec.NodeName, net.JoinHostPort(pod.Status.HostIP, strconv.Itoa(mesh.WatchPort)), token, provider)
					}
				}
			}
		}
		var since time.Time
		if len(nodes) > 0 {
			since = covered.all(nodes)
		}
		provider.Rest(since)
		time.Sleep(500 * time.Millisecond)
	}
}

// talk keeps one connection to the watcher at address; once it is lost the next look at the pods makes another.
func (c *coverage) talk(ctx context.Context, node, address, token string, provider sleeper) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dialed[address] {
		return
	}
	c.dialed[address] = true
	go func() {
		err := mesh.Watch(ctx, address, token, provider.Watched, func(sent []string) {
			c.heard(node)
			provider.Traffic(sent)
		})
		log.Printf("watching for traffic on %s: %v", node, err)
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.since, node)
		delete(c.dialed, address)
	}()
}
