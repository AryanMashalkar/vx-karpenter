package lb

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
)

type cloud struct {
	machines map[string]string
	ports    []virtax.PublicPort
	next     int
	only     func(uint32) bool // the ports the range gives out; all when nil
	lost     int               // how many allocations are made and then answer with an error
}

func (c *cloud) MachinesByAddress(context.Context, string) (map[string]string, error) {
	return c.machines, nil
}
func (c *cloud) Ports(context.Context) ([]virtax.PublicPort, error) { return c.ports, nil }
func (c *cloud) Allocate(_ context.Context, _, service string, port uint32, to virtax.Target, from []string) (virtax.PublicPort, error) {
	if c.only != nil && !c.only(port) {
		return virtax.PublicPort{}, fmt.Errorf("port %d is not of the range", port)
	}
	c.next++
	p := virtax.PublicPort{Ours: true, ID: fmt.Sprint("prt_", c.next), Address: "203.0.113.5", Port: port, To: to, Service: service, From: from}
	c.ports = append(c.ports, p)
	if c.lost > 0 {
		c.lost--
		return virtax.PublicPort{}, errors.New("the answer was lost")
	}
	return p, nil
}
func (c *cloud) Allow(_ context.Context, id string, from []string) error {
	for i := range c.ports {
		if c.ports[i].ID == id {
			c.ports[i].From = from
		}
	}
	return nil
}
func (c *cloud) Point(_ context.Context, id string, to virtax.Target) error {
	for i := range c.ports {
		if c.ports[i].ID == id {
			c.ports[i].To = to
		}
	}
	return nil
}
func (c *cloud) Release(_ context.Context, id string) error {
	for i, p := range c.ports {
		if p.ID == id {
			c.ports = append(c.ports[:i], c.ports[i+1:]...)
			return nil
		}
	}
	return virtax.ErrNotFound
}

func node(name, ip string) *corev1.Node {
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: corev1.NodeStatus{
		Addresses:  []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: ip}},
		Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
	}}
}

func service() *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web", UID: "u1"},
		Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer,
			Ports: []corev1.ServicePort{{Port: 80, NodePort: 31000, Protocol: corev1.ProtocolTCP}}},
	}
}

func setup() (*Controller, *cloud, *fake.Clientset) {
	v := &cloud{machines: map[string]string{"10.0.0.2": "mch_a", "10.0.0.3": "mch_b"}}
	k := fake.NewClientset(node("a", "10.0.0.2"), node("b", "10.0.0.3"), service())
	return &Controller{Cloud: v, Client: k, Network: "n", Range: "ports"}, v, k
}

func address(t *testing.T, k *fake.Clientset) []corev1.LoadBalancerIngress {
	s, err := k.CoreV1().Services("default").Get(context.Background(), "web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return s.Status.LoadBalancer.Ingress
}

func TestAServiceIsPublishedOnItsOwnPort(t *testing.T) {
	c, v, k := setup()
	for range 2 {
		if err := c.Sync(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(v.ports) != 1 || v.ports[0].Port != 80 || v.ports[0].To != (virtax.Target{Machine: "mch_a", Port: 31000}) {
		t.Fatalf("%+v", v.ports)
	}
	if in := address(t, k); len(in) != 1 || in[0].Ports[0].Port != 80 {
		t.Fatalf("%+v", in)
	}
}

func TestAPortTheRangeDoesNotGiveOutFallsBackToTheNodePort(t *testing.T) {
	c, v, k := setup()
	v.only = func(p uint32) bool { return p >= 30000 }
	for range 2 {
		if err := c.Sync(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(v.ports) != 1 || v.ports[0].Port != 31000 || v.ports[0].To != (virtax.Target{Machine: "mch_a", Port: 31000}) {
		t.Fatalf("%+v", v.ports)
	}
	in := address(t, k)
	if len(in) != 1 || in[0].IP != "203.0.113.5" || in[0].Ports[0].Port != 31000 {
		t.Fatalf("%+v", in)
	}
}

func TestThePortMovesWhenItsNodeIsGone(t *testing.T) {
	c, v, k := setup()
	ctx := context.Background()
	c.Sync(ctx)
	k.CoreV1().Nodes().Delete(ctx, "a", metav1.DeleteOptions{})
	if err := c.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if len(v.ports) != 1 || v.ports[0].To.Machine != "mch_b" {
		t.Fatalf("%+v", v.ports)
	}
}

func TestThePortIsGivenBackWithTheService(t *testing.T) {
	c, v, k := setup()
	ctx := context.Background()
	c.Sync(ctx)
	k.CoreV1().Services("default").Delete(ctx, "web", metav1.DeleteOptions{})
	if err := c.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if len(v.ports) != 0 {
		t.Fatalf("still held: %+v", v.ports)
	}
}

func TestAServiceOfAnotherClassIsLeftAlone(t *testing.T) {
	ctx := context.Background()
	for class, want := range map[string]int{"example.com/other": 0, Class: 1} {
		c, v, k := setup()
		s := service()
		s.Spec.LoadBalancerClass = &class
		k.CoreV1().Services("default").Update(ctx, s, metav1.UpdateOptions{})
		if err := c.Sync(ctx); err != nil {
			t.Fatal(err)
		}
		if len(v.ports) != want || len(address(t, k)) != want {
			t.Fatalf("%s: %+v", class, v.ports)
		}
	}
}

func TestOnlyTheServicesSourceRangesAreLetIn(t *testing.T) {
	ctx := context.Background()
	c, v, k := setup()
	for _, ranges := range [][]string{{"203.0.113.0/24"}, {"198.51.100.0/24", "203.0.113.0/24"}, nil} {
		s := service()
		s.Spec.LoadBalancerSourceRanges = ranges
		k.CoreV1().Services("default").Update(ctx, s, metav1.UpdateOptions{})
		if err := c.Sync(ctx); err != nil {
			t.Fatal(err)
		}
		if len(v.ports) != 1 || !slices.Equal(v.ports[0].From, ranges) {
			t.Fatalf("want %v: %+v", ranges, v.ports)
		}
	}
}

func TestAPortAllocatedWithoutAnAnswerIsNotKeptTwice(t *testing.T) {
	ctx := context.Background()
	c, v, k := setup()
	v.lost = 1
	for range 3 {
		if err := c.Sync(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// The one on the Service's own port stays.
	if len(v.ports) != 1 || v.ports[0].Port != 80 {
		t.Fatalf("%+v", v.ports)
	}
	if in := address(t, k); len(in) != 1 || in[0].Ports[0].Port != 80 {
		t.Fatalf("%+v", in)
	}
}

// A port made before ports carried the cluster's UID may be another cluster's of the same name.
func TestAPortWithoutTheClustersUIDIsReleasedOnlyOnceItIsKnownToBeOurs(t *testing.T) {
	c, v, k := setup()
	ctx := context.Background()
	v.ports = []virtax.PublicPort{
		{ID: "prt_other", Port: 90, Service: "u9-90"},
		{ID: "prt_mine", Port: 80, Service: "u1-80", Address: "203.0.113.5", To: virtax.Target{Machine: "mch_a", Port: 31000}},
	}
	if err := c.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if len(v.ports) != 2 || v.ports[0].Ours || !v.ports[1].Ours {
		t.Fatalf("%+v", v.ports)
	}
	if err := k.CoreV1().Services("default").Delete(ctx, "web", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if len(v.ports) != 1 || v.ports[0].ID != "prt_other" {
		t.Fatalf("%+v", v.ports)
	}
}

func (c *cloud) Claim(_ context.Context, id, _ string) error {
	for i := range c.ports {
		if c.ports[i].ID == id {
			c.ports[i].Ours = true
		}
	}
	return nil
}
