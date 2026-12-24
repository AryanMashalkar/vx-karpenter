package virtax

import (
	"context"
	"errors"
	"fmt"
	"io"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	diskpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/disk"
	cmachine "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/machine"
	pointpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/point"
	machine "github.com/AryanMashalkar/vx-karpenter/internal/pb/machine"
)

// PointOwner is the label on a point, and on the machine and disk it was taken of. It differs from Owner, so that the
// autoscaler never takes that machine for a node.
const PointOwner = "vx-karpenter-point"

// Template makes a machine on the network that runs the command from the image's files, and gives its id.
func (c *Client) Template(ctx context.Context, name, image, network string, shape Shape, command, args []string) (string, error) {
	labels := map[string]string{PointOwner: c.cluster}
	diskName := name + "-boot"
	disk, err := c.disks.FromImage(ctx, &diskpb.FromImageRequest{Image: image, Described: &machine.Described{Name: &diskName, Labels: &machine.Labels{Labels: labels}}})
	if err != nil {
		return "", fmt.Errorf("disk from %s: %w", image, err)
	}
	if err := c.ready(ctx, disk.GetId()); err != nil {
		return "", err
	}
	when := machine.WhenItEnds_WHEN_IT_ENDS_STOP
	placed, err := c.machines.Create(ctx, &cmachine.CreateRequest{
		Start: &machine.Start{From: &machine.Start_Oci{Oci: &machine.FromOci{
			Disk:   disk.GetId(),
			Size:   &machine.Size{Cpus: shape.CPUs, Memory: shape.Memory},
			Inside: &machine.Inside{Run: &machine.Run{Command: command, Args: args, WhenItEnds: &when}},
		}}},
		Described: &machine.Described{Name: &name, Labels: &machine.Labels{Labels: labels}},
		Devices:   []*machine.Device{netDevice(network)},
	})
	if err != nil {
		return "", fmt.Errorf("creating machine %s: %w", name, err)
	}
	return placed.GetId(), nil
}

// Write puts a file, readable by root alone, into the machine with that id, waiting until it runs.
func (c *Client) Write(ctx context.Context, id, path string, content []byte) error {
	for {
		err := c.write(ctx, id, path, content)
		if status.Code(err) != codes.FailedPrecondition {
			return err
		}
		if err := c.pause(ctx); err != nil {
			return err
		}
	}
}

// RunIn runs the command in the machine with that id and gives its exit code.
func (c *Client) RunIn(ctx context.Context, id string, args ...string) (int, error) {
	return c.exec(ctx, id, id, Command{Args: args, Stdout: io.Discard, Stderr: io.Discard})
}

// Capture takes a point of the running machine and returns its id once machines can be made from it.
func (c *Client) Capture(ctx context.Context, id, name string) (string, error) {
	taken, err := c.machines.Capture(ctx, &cmachine.CaptureRequest{
		Machine:   id,
		Described: &machine.Described{Name: &name, Labels: &machine.Labels{Labels: map[string]string{PointOwner: c.cluster}}},
	})
	if err != nil {
		return "", fmt.Errorf("capturing: %w", err)
	}
	p, err := c.points.Ready(ctx, &pointpb.ReadyRequest{Point: taken.GetId()})
	if err != nil {
		return "", fmt.Errorf("waiting for point %s: %w", taken.GetId(), err)
	}
	if !p.GetReady() || p.Failed != nil {
		return "", fmt.Errorf("point %s could not be taken: %s", taken.GetId(), p.GetFailed())
	}
	return taken.GetId(), nil
}

// Stop ends the machine with that id at once. It and its disks stay.
func (c *Client) Stop(ctx context.Context, id string) error {
	force := true
	_, err := c.machines.Stop(ctx, &cmachine.StopRequest{Machine: id, Force: &force})
	if status.Code(err) == codes.FailedPrecondition {
		return nil
	}
	return err
}

// DiscardTemplate removes a template's machine and disk, whatever of them there is.
func (c *Client) DiscardTemplate(ctx context.Context, name string) error {
	if err := c.remove(ctx, PointOwner, name, true, 0); !errors.Is(err, ErrNotFound) {
		return err
	}
	return nil
}
