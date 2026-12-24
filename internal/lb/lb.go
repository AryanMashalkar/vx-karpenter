// Package lb gives Services of type LoadBalancer a public port of virtax, which sends to the Service's NodePort on a
// node that is a machine; Kubernetes spreads from there over the pods.
package lb

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
)

// Class is the loadBalancerClass of Services this controller handles, besides those that name no class.
const Class = "vx-karpenter.dev/virtax"

// Cloud is what the controller needs of virtax.
type Cloud interface {
	MachinesByAddress(ctx context.Context, network string) (map[string]string, error)
	Ports(context.Context) ([]virtax.PublicPort, error)
	Allocate(ctx context.Context, rangeName, service string, port uint32, to virtax.Target, from []string) (virtax.PublicPort, error)
	Allow(ctx context.Context, id string, from []string) error
	Point(ctx context.Context, id string, to virtax.Target) error
	Release(ctx context.Context, id string) error
	Claim(ctx context.Context, id, service string) error
}

// Controller keeps public ports in step with Services.
type Controller struct {
	Cloud   Cloud
	Client  kubernetes.Interface
	Network string // the virtax network the nodes are on
	Range   string // the virtax range public ports are taken from
}

// Sync brings the public ports and the Services' addresses up to date.
func (c *Controller) Sync(ctx context.Context) error {
	machines, err := c.nodeMachines(ctx)
	if err != nil {
		return err
	}
	held, err := c.Cloud.Ports(ctx)
	if err != nil {
		return err
	}
	// More than one is held for a name when an allocation was made and its answer lost.
	byService := map[string][]virtax.PublicPort{}
	for _, p := range held {
		byService[p.Service] = append(byService[p.Service], p)
	}
	services, err := c.Client.CoreV1().Services("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	var failures []error
	wanted := map[string]bool{}
	for _, s := range services.Items {
		if s.Spec.Type != corev1.ServiceTypeLoadBalancer || (s.Spec.LoadBalancerClass != nil && *s.Spec.LoadBalancerClass != Class) {
			continue
		}
		var from []string
		for _, r := range s.Spec.LoadBalancerSourceRanges {
			from = append(from, strings.TrimSpace(r))
		}
		var ingress []corev1.LoadBalancerIngress
		for _, port := range s.Spec.Ports {
			if port.Protocol != corev1.ProtocolTCP || port.NodePort == 0 {
				continue
			}
			name := fmt.Sprintf("%s-%d", s.UID, port.Port)
			wanted[name] = true
			p, err := c.port(ctx, byService[name], name, port, from, machines)
			if err != nil {
				failures = append(failures, fmt.Errorf("service %s/%s: %w", s.Namespace, s.Name, err))
				continue
			}
			if p.ID != "" {
				ingress = append(ingress, corev1.LoadBalancerIngress{IP: p.Address,
					Ports: []corev1.PortStatus{{Port: int32(p.Port), Protocol: corev1.ProtocolTCP}}})
			}
		}
		if len(ingress) == 0 || equality.Semantic.DeepEqual(ingress, s.Status.LoadBalancer.Ingress) {
			continue
		}
		s.Status.LoadBalancer.Ingress = ingress
		if _, err := c.Client.CoreV1().Services(s.Namespace).UpdateStatus(ctx, &s, metav1.UpdateOptions{}); err != nil {
			failures = append(failures, err)
		}
	}
	for _, p := range held {
		// One without this cluster's UID may be another cluster's, unless a Service here has claimed it.
		if p.Ours && !wanted[p.Service] {
			if err := c.release(ctx, p.ID); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}

func (c *Controller) release(ctx context.Context, id string) error {
	if err := c.Cloud.Release(ctx, id); err != nil && !errors.Is(err, virtax.ErrNotFound) {
		return err
	}
	return nil
}

// port makes the Service port's public port send to a node, keeping the node it has while that one serves, and
// gives back any port held twice.
func (c *Controller) port(ctx context.Context, held []virtax.PublicPort, name string, port corev1.ServicePort, from, machines []string) (virtax.PublicPort, error) {
	var p virtax.PublicPort
	if len(held) > 0 {
		// The one on the Service's own port, if there is one, otherwise the oldest.
		p = held[max(0, slices.IndexFunc(held, func(h virtax.PublicPort) bool { return h.Port == uint32(port.Port) }))]
		// The name holds the Service's UID, so a port of that name is this cluster's.
		if !p.Ours {
			if err := c.Cloud.Claim(ctx, p.ID, name); err != nil {
				return p, err
			}
		}
		for _, extra := range held {
			if extra.ID != p.ID {
				if err := c.release(ctx, extra.ID); err != nil {
					return p, err
				}
			}
		}
		if !slices.Equal(slices.Sorted(slices.Values(p.From)), slices.Sorted(slices.Values(from))) {
			if err := c.Cloud.Allow(ctx, p.ID, from); err != nil {
				return p, err
			}
		}
	}
	if len(machines) == 0 {
		return p, nil
	}
	to := virtax.Target{Machine: machines[0], Port: uint32(port.NodePort)}
	if len(held) == 0 {
		// The Service's own port when the range gives it out and it is free, otherwise the NodePort's number.
		if p, err := c.Cloud.Allocate(ctx, c.Range, name, uint32(port.Port), to, from); err == nil {
			return p, nil
		}
		return c.Cloud.Allocate(ctx, c.Range, name, uint32(port.NodePort), to, from)
	}
	if p.To.Port == to.Port && slices.Contains(machines, p.To.Machine) {
		return p, nil
	}
	return p, c.Cloud.Point(ctx, p.ID, to)
}

// nodeMachines gives the machines of the ready nodes, in the order of the nodes' names.
func (c *Controller) nodeMachines(ctx context.Context) ([]string, error) {
	nodes, err := c.Client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	byAddress, err := c.Cloud.MachinesByAddress(ctx, c.Network)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(nodes.Items, func(a, b corev1.Node) int { return strings.Compare(a.Name, b.Name) })
	var out []string
	for _, n := range nodes.Items {
		ready := slices.ContainsFunc(n.Status.Conditions, func(c corev1.NodeCondition) bool {
			return c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue
		})
		for _, a := range n.Status.Addresses {
			if id := byAddress[a.Address]; ready && a.Type == corev1.NodeInternalIP && id != "" {
				out = append(out, id)
			}
		}
	}
	return out, nil
}
