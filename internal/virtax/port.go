package virtax

import (
	"context"
	"fmt"
	"strings"

	cluster "github.com/AryanMashalkar/vx-karpenter/internal/pb/cluster"
	cmachine "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/machine"
	portpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/port"
	machine "github.com/AryanMashalkar/vx-karpenter/internal/pb/machine"
)

// PortOwner is the label on the public ports this program holds; the label "service" says for which Service.
const PortOwner = "vx-cloud"

// Target is where a public port sends what arrives: a port of a machine's net eth0.
type Target struct {
	Machine string
	Port    uint32
}

// PublicPort is an address and port outside the cluster.
type PublicPort struct {
	ID      string
	Address string
	Port    uint32
	To      Target
	Service string
	From    []string // the address blocks let in; everyone when empty
	// Ours is set for a port labelled with this cluster's UID. One that is not was made before ports were, by this
	// cluster or by another of the same name.
	Ours bool
}

// MachinesByAddress gives the running machines of the network by their address on it.
func (c *Client) MachinesByAddress(ctx context.Context, network string) (map[string]string, error) {
	answer, err := c.machines.List(ctx, &cmachine.ListRequest{Network: &network})
	if err != nil {
		return nil, fmt.Errorf("listing machines: %w", err)
	}
	out := map[string]string{}
	for _, p := range answer.GetMachines() {
		if p.GetPhase() != machine.Phase_PHASE_RUNNING {
			continue
		}
		for _, d := range p.GetShape().GetDevices() {
			if n := d.GetNet(); n.GetNetwork() == network {
				a, _, _ := strings.Cut(n.GetAddress(), "/")
				out[a] = p.GetId()
			}
		}
	}
	return out, nil
}

func publicPort(p *cluster.PublicPort) PublicPort {
	return PublicPort{ID: p.GetId(), Address: p.GetAddress(), Port: p.GetPort(), Service: p.GetLabels()["service"], From: p.GetFrom(),
		To: Target{Machine: p.GetTo().GetMachine(), Port: p.GetTo().GetPort()}}
}

func (c *Client) portLabels(service string) *machine.Labels {
	labels := map[string]string{PortOwner: c.cluster, "service": service}
	if c.ClusterUID != "" {
		labels[ClusterUID] = c.ClusterUID
	}
	return &machine.Labels{Labels: labels}
}

// Ports gives the public ports held under this cluster's name, leaving out those another cluster's UID is on.
func (c *Client) Ports(ctx context.Context) ([]PublicPort, error) {
	answer, err := c.ports.List(ctx, &portpb.ListRequest{Matching: &machine.Matching{Labels: map[string]string{PortOwner: c.cluster}}})
	if err != nil {
		return nil, fmt.Errorf("listing public ports: %w", err)
	}
	var out []PublicPort
	for _, p := range answer.GetPorts() {
		if c.foreign(p.GetLabels()) {
			continue
		}
		one := publicPort(p)
		one.Ours = p.GetLabels()[ClusterUID] == c.ClusterUID
		out = append(out, one)
	}
	return out, nil
}

func target(to Target) *cluster.Target {
	return &cluster.Target{Machine: to.Machine, Net: "eth0", Port: to.Port}
}

// Allocate takes a TCP port of the range for the Service, open to the address blocks of from, or to everyone.
func (c *Client) Allocate(ctx context.Context, rangeName, service string, port uint32, to Target, from []string) (PublicPort, error) {
	p, err := c.ports.Allocate(ctx, &portpb.AllocateRequest{
		Range: rangeName, Protocol: cluster.Protocol_PROTOCOL_TCP,
		Port:      &machine.PortOrRange{PortOrRange: &machine.PortOrRange_Port{Port: port}},
		To:        target(to),
		From:      &machine.AddressBlocks{Blocks: from},
		Described: &machine.Described{Labels: c.portLabels(service)},
	})
	if err != nil {
		return PublicPort{}, fmt.Errorf("allocating port %d: %w", port, err)
	}
	return publicPort(p), nil
}

// Claim puts this cluster's UID on a port that is held for the Service.
func (c *Client) Claim(ctx context.Context, id, service string) error {
	_, err := c.ports.Update(ctx, &portpb.UpdateRequest{Port: id, Described: &machine.Described{Labels: c.portLabels(service)}})
	return err
}

// Point sends what arrives at the public port somewhere else.
func (c *Client) Point(ctx context.Context, id string, to Target) error {
	_, err := c.ports.Point(ctx, &portpb.PointRequest{Port: id, To: target(to)})
	return err
}

// Allow lets in only callers of the address blocks, or everyone when there are none.
func (c *Client) Allow(ctx context.Context, id string, from []string) error {
	_, err := c.ports.Allow(ctx, &portpb.AllowRequest{Port: id, From: &machine.AddressBlocks{Blocks: from}})
	return err
}

// Release gives the public port back.
func (c *Client) Release(ctx context.Context, id string) error {
	_, err := c.ports.Release(ctx, &portpb.ReleaseRequest{Port: id})
	return err
}
