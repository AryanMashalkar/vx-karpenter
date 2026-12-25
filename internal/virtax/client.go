// Package virtax makes and removes the machines that are Kubernetes nodes, through virtax's gRPC API.
package virtax

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	cluster "github.com/AryanMashalkar/vx-karpenter/internal/pb/cluster"
	diskpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/disk"
	fspb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/fs"
	insidepb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/inside"
	cmachine "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/machine"
	networkpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/network"
	pointpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/point"
	portpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/port"
	machine "github.com/AryanMashalkar/vx-karpenter/internal/pb/machine"
)

// Labels on the machines and disks this program makes. Only what carries Owner is ever removed.
const (
	Owner     = "vx-karpenter"
	NodePool  = "nodepool"
	NodeClass = "nodeclass"
	PointID   = "point"
)

// ErrNotFound says there is no machine of that name made by this program.
var ErrNotFound = errors.New("no such machine")

// Machine is a node's machine.
type Machine struct {
	Name   string
	Labels map[string]string
	Made   time.Time
}

// Shape is what a machine made from a point has.
type Shape struct {
	CPUs   uint32
	Memory uint64 // bytes
}

// Client talks to one virtax cluster. Cluster names whose machines are this program's.
type Client struct {
	machines cmachine.MachineClient
	disks    diskpb.DiskClient
	points   pointpb.PointClient
	files    fspb.FsClient
	inside   insidepb.InsideClient
	ports    portpb.PortClient
	networks networkpb.NetworkClient
	cluster  string
	poll     time.Duration
	// How long a hibernated machine that is to be stopped has to wake.
	wakeLongest time.Duration

	// ClusterUID, if set, is the UID of the cluster's kube-system namespace. See the label of that name.
	ClusterUID string
}

// Dial connects to api: host:port of a control node (plaintext, as virtax serves it inside), or https://name.
// ca, when given, is what https://name is trusted by in place of the system's roots, as virtax's own issuer needs.
func Dial(api, key, cluster string, ca []byte) (*Client, error) {
	creds := insecure.NewCredentials()
	if name, ok := strings.CutPrefix(api, "https://"); ok {
		config := &tls.Config{ServerName: name, MinVersion: tls.VersionTLS12}
		if len(ca) > 0 {
			config.RootCAs = x509.NewCertPool()
			if !config.RootCAs.AppendCertsFromPEM(ca) {
				return nil, errors.New("the CA given holds no certificate")
			}
		}
		api, creds = name+":443", credentials.NewTLS(config)
	}
	bearer := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		return invoker(metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+key), method, req, reply, cc, opts...)
	}
	streams := func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		return streamer(metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+key), desc, cc, method, opts...)
	}
	conn, err := grpc.NewClient(api, grpc.WithTransportCredentials(creds), grpc.WithUnaryInterceptor(bearer), grpc.WithStreamInterceptor(streams))
	if err != nil {
		return nil, err
	}
	return New(conn, cluster), nil
}

// New uses a connection that is already made.
func New(conn grpc.ClientConnInterface, cluster string) *Client {
	return &Client{
		machines: cmachine.NewMachineClient(conn),
		disks:    diskpb.NewDiskClient(conn),
		points:   pointpb.NewPointClient(conn),
		files:    fspb.NewFsClient(conn),
		inside:   insidepb.NewInsideClient(conn),
		ports:    portpb.NewPortClient(conn),
		networks: networkpb.NewNetworkClient(conn),
		cluster:  cluster,
		poll:     100 * time.Millisecond,

		wakeLongest: time.Minute,
	}
}

// Shape reads how big machines made from the point are.
func (c *Client) Shape(ctx context.Context, point string) (Shape, error) {
	p, err := c.points.Get(ctx, &pointpb.GetRequest{Point: point})
	if err != nil {
		return Shape{}, fmt.Errorf("point %s: %w", point, err)
	}
	return Shape{CPUs: p.GetShape().GetCpus(), Memory: p.GetShape().GetMemory()}, nil
}

// Launch makes a machine named name from the point, on the network. It may be called again with the same name:
// a machine or boot disk that is already there is used.
func (c *Client) Launch(ctx context.Context, name, point, network string, labels map[string]string) (Machine, error) {
	if m, err := c.Get(ctx, name); !errors.Is(err, ErrNotFound) {
		return m, err
	}
	all := map[string]string{Owner: c.cluster, PointID: point}
	for k, v := range labels {
		all[k] = v
	}
	boot, err := c.bootDisk(ctx, name, point, all)
	if err != nil {
		return Machine{}, err
	}
	placed, err := c.machines.Create(ctx, &cmachine.CreateRequest{
		Start:     &machine.Start{From: &machine.Start_Point{Point: &machine.FromPoint{Point: point, Disk: boot}}},
		Described: &machine.Described{Name: &name, Labels: &machine.Labels{Labels: all}},
		Devices:   []*machine.Device{netDevice(network)},
	})
	if err != nil {
		return Machine{}, fmt.Errorf("creating machine %s: %w", name, err)
	}
	return Machine{Name: placed.GetName(), Labels: placed.GetLabels(), Made: placed.GetMade().AsTime()}, nil
}

// netDevice is eth0 on the network, with everything outward allowed.
func netDevice(network string) *machine.Device {
	return &machine.Device{Kind: &machine.Device_Net{Net: &machine.NetDevice{
		Name: "eth0", Network: network,
		Egress: &machine.Egress{Egress: &machine.Egress_Everything{Everything: true}},
	}}}
}

// bootDisk returns a ready copy of the point's boot disk for the machine.
func (c *Client) bootDisk(ctx context.Context, name, point string, labels map[string]string) (string, error) {
	diskName := name + "-boot"
	list, err := c.disks.List(ctx, &diskpb.ListRequest{Matching: &machine.Matching{Name: &diskName, Labels: map[string]string{Owner: c.cluster}}})
	if err != nil {
		return "", fmt.Errorf("listing disks: %w", err)
	}
	var id string
	if len(list.GetDisks()) > 0 {
		id = list.GetDisks()[0].GetId()
	} else {
		p, err := c.points.Get(ctx, &pointpb.GetRequest{Point: point})
		if err != nil {
			return "", fmt.Errorf("point %s: %w", point, err)
		}
		from := ""
		for _, d := range p.GetDisks() {
			if d.GetName() == "boot" {
				from = d.GetDisk()
			}
		}
		if from == "" {
			return "", fmt.Errorf("point %s has no boot disk", point)
		}
		d, err := c.disks.Copy(ctx, &diskpb.CopyRequest{Disk: from, Described: &machine.Described{Name: &diskName, Labels: &machine.Labels{Labels: labels}}})
		if err != nil {
			return "", fmt.Errorf("copying the boot disk: %w", err)
		}
		id = d.GetId()
	}
	return id, c.ready(ctx, id)
}

// Get finds this program's machine of that name.
func (c *Client) Get(ctx context.Context, name string) (Machine, error) {
	found, err := c.list(ctx, &machine.Matching{Name: &name, Labels: map[string]string{Owner: c.cluster}})
	if err != nil {
		return Machine{}, err
	}
	for _, m := range found {
		if m.Name == name {
			return m.Machine, nil
		}
	}
	return Machine{}, ErrNotFound
}

// List gives every machine this program made for the cluster.
func (c *Client) List(ctx context.Context) ([]Machine, error) {
	found, err := c.list(ctx, &machine.Matching{Labels: map[string]string{Owner: c.cluster}})
	if err != nil {
		return nil, err
	}
	out := make([]Machine, len(found))
	for i, m := range found {
		out[i] = m.Machine
	}
	return out, nil
}

type listed struct {
	Machine
	id string
	// asleep says the machine is hibernated, or is to be, or is still waking.
	asleep bool
}

func (c *Client) list(ctx context.Context, matching *machine.Matching) ([]listed, error) {
	answer, err := c.machines.List(ctx, &cmachine.ListRequest{Matching: matching})
	if err != nil {
		return nil, fmt.Errorf("listing machines: %w", err)
	}
	var out []listed
	for _, p := range answer.GetMachines() {
		out = append(out, listed{Machine{Name: p.GetName(), Labels: p.GetLabels(), Made: p.GetMade().AsTime()}, p.GetId(), asleep(p)})
	}
	return out, nil
}

// Terminate stops and removes the machine of that name, and its disks. ErrNotFound once nothing is left.
func (c *Client) Terminate(ctx context.Context, name string) error {
	return c.remove(ctx, Owner, name, true, 0)
}

// remove takes away the machine of that name and its boot disk, if they carry this program's label.
func (c *Client) remove(ctx context.Context, owner, name string, force bool, grace time.Duration) error {
	matching := &machine.Matching{Name: &name, Labels: map[string]string{owner: c.cluster}}
	found, err := c.list(ctx, matching)
	if err != nil {
		return err
	}
	removed := false
	for _, m := range found {
		if m.Name != name || c.foreign(m.Labels) {
			continue
		}
		// virtax stops a hibernated machine by throwing its memory away: nothing in it hears of the stop, and what it
		// had not written to a volume is lost. So it is woken first.
		if !force && m.asleep {
			if err := c.rouse(ctx, matching, m.id); err != nil {
				return fmt.Errorf("waking %s to stop it: %w", name, err)
			}
		}
		// Forced, the machine loses what it has not yet written; otherwise it is asked to stop first.
		stop := &cmachine.StopRequest{Machine: m.id, Force: &force}
		if grace > 0 {
			stop.Grace = new(uint64(grace / time.Second))
		}
		if _, err := c.machines.Stop(ctx, stop); err != nil && status.Code(err) != codes.FailedPrecondition {
			return fmt.Errorf("stopping %s: %w", name, err)
		}
		// A machine can be removed only once it has stopped.
		for {
			_, err := c.machines.Remove(ctx, &cmachine.RemoveRequest{Machine: m.id})
			if err == nil || status.Code(err) == codes.NotFound {
				break
			}
			if status.Code(err) != codes.FailedPrecondition {
				return fmt.Errorf("removing %s: %w", name, err)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(c.poll):
			}
		}
		removed = true
	}
	// The disks stay when a machine is removed, also after a removal that was interrupted.
	diskName := name + "-boot"
	list, err := c.disks.List(ctx, &diskpb.ListRequest{Matching: &machine.Matching{Name: &diskName, Labels: map[string]string{owner: c.cluster}}})
	if err != nil {
		return fmt.Errorf("listing disks: %w", err)
	}
	for _, d := range list.GetDisks() {
		if c.foreign(d.GetLabels()) {
			continue
		}
		if _, err := c.disks.Remove(ctx, &diskpb.RemoveRequest{Disk: d.GetId()}); err != nil && status.Code(err) != codes.NotFound {
			return fmt.Errorf("removing disk %s: %w", d.GetId(), err)
		}
		removed = true
	}
	if !removed {
		return ErrNotFound
	}
	return nil
}

// asleep says whether the machine is hibernated, or is to be.
func asleep(p *cluster.Placed) bool {
	return p.GetWanted() == machine.Phase_PHASE_HIBERNATED || (p.GetPhase() == machine.Phase_PHASE_HIBERNATED && p.GetWanted() != machine.Phase_PHASE_STOPPED)
}

// rouse wakes the machine of that id and waits until it runs. It cannot be woken while it is still going to sleep.
// An error leaves it as it is, to be tried again.
func (c *Client) rouse(ctx context.Context, matching *machine.Matching, id string) error {
	ctx, cancel := context.WithTimeout(ctx, c.wakeLongest)
	defer cancel()
	var refused error
	for {
		answer, err := c.machines.List(ctx, &cmachine.ListRequest{Matching: matching})
		if err != nil {
			return errors.Join(fmt.Errorf("listing machines: %w", err), refused)
		}
		var found *cluster.Placed
		for _, p := range answer.GetMachines() {
			if p.GetId() == id {
				found = p
			}
		}
		if found == nil || !asleep(found) {
			return nil
		}
		if found.GetPhase() == machine.Phase_PHASE_HIBERNATED && found.GetWanted() == machine.Phase_PHASE_HIBERNATED {
			_, refused = c.machines.Wake(ctx, &cmachine.WakeRequest{Machine: id})
		}
		if err := c.pause(ctx); err != nil {
			return errors.Join(err, refused)
		}
	}
}

// Deliver writes a file, readable by root alone, into the machine of that name, waiting until it runs.
func (c *Client) Deliver(ctx context.Context, name, path string, content []byte) error {
	found, err := c.list(ctx, &machine.Matching{Name: &name, Labels: map[string]string{Owner: c.cluster}})
	if err != nil {
		return err
	}
	for _, m := range found {
		if m.Name != name {
			continue
		}
		return c.Write(ctx, m.id, path, content)
	}
	return ErrNotFound
}

// pause waits a moment before asking virtax again.
func (c *Client) pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(c.poll):
		return nil
	}
}

func (c *Client) write(ctx context.Context, id, path string, content []byte) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := c.files.Write(ctx)
	if err != nil {
		return err
	}
	mode, size := uint32(0o600), uint64(len(content))
	for _, r := range []*fspb.WriteRequest{
		{Request: &fspb.WriteRequest_Start{Start: &fspb.WriteStart{Machine: id, Path: []byte(path), Mode: &mode, Size: &size}}},
		{Request: &fspb.WriteRequest_Chunk{Chunk: &fspb.Chunk{Bytes: content}}},
	} {
		// A send that fails says only that the stream ended: CloseAndRecv says why.
		if stream.Send(r) != nil {
			break
		}
	}
	_, err = stream.CloseAndRecv()
	return err
}
