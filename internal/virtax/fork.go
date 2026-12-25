package virtax

import (
	"context"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	diskpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/disk"
	cmachine "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/machine"
	pointpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/point"
	machine "github.com/AryanMashalkar/vx-karpenter/internal/pb/machine"
)

// Labels of forking. The first three, on a point and on a machine that may be captured, say whose memory it holds.
const (
	forkNamespace = "fork-namespace"
	forkOwner     = "fork-owner"
	forkHash      = "fork-hash"
	// forkedFrom, on a machine and its boot disk, is the point they were made from.
	forkedFrom = "forked-from"
)

// Fork names one pod template of one controller in one namespace.
type Fork struct{ Namespace, Owner, Hash string }

// Labels says the fork on a machine or a point.
func (f Fork) Labels() map[string]string {
	return map[string]string{forkNamespace: f.Namespace, forkOwner: f.Owner, forkHash: f.Hash}
}

// ForkFrom reads what Labels said.
func ForkFrom(labels map[string]string) (Fork, bool) {
	f := Fork{labels[forkNamespace], labels[forkOwner], labels[forkHash]}
	return f, f.Namespace != "" && f.Owner != "" && f.Hash != ""
}

// ForkPoint is a point captured for forking.
type ForkPoint struct {
	ID string
	Fork
	Ready bool
	// Failed says it can never be restored from, or that what it holds cannot be vouched for.
	Failed bool
	Made   time.Time
}

// errNoClusterUID keeps forking to points that say which cluster made them.
var errNoClusterUID = errors.New("the cluster's UID is not known")

// ForkPoints gives the fork points this cluster made.
func (c *Client) ForkPoints(ctx context.Context) ([]ForkPoint, error) {
	if c.ClusterUID == "" {
		return nil, errNoClusterUID
	}
	answer, err := c.points.List(ctx, &pointpb.ListRequest{Matching: &machine.Matching{Labels: map[string]string{PodOwner: c.cluster, ClusterUID: c.ClusterUID}}})
	if err != nil {
		return nil, fmt.Errorf("listing points: %w", err)
	}
	var out []ForkPoint
	for _, p := range answer.GetPoints() {
		f, ok := ForkFrom(p.GetLabels())
		if !ok || p.GetLabels()[ClusterUID] != c.ClusterUID || p.GetLabels()[PodOwner] != c.cluster {
			continue
		}
		out = append(out, ForkPoint{ID: p.GetId(), Fork: f, Ready: p.GetReady(), Failed: p.Failed != nil || p.Doubtful != nil, Made: p.GetMade().AsTime()})
	}
	return out, nil
}

// MachineFork says what the pod machine of that name may be captured as.
func (c *Client) MachineFork(ctx context.Context, name string) (Fork, bool, error) {
	m, err := c.podListed(ctx, name)
	if err != nil {
		return Fork{}, false, err
	}
	f, ok := ForkFrom(m.Labels)
	return f, ok && m.Labels[forkedFrom] == "" && c.ClusterUID != "" && m.Labels[ClusterUID] == c.ClusterUID, nil
}

// CaptureFork captures the pod machine of that name and waits until the point is ready. The machine stands still
// while its state is taken, and runs on. A point that cannot be made ready is removed.
func (c *Client) CaptureFork(ctx context.Context, name string, f Fork) (string, error) {
	m, err := c.podListed(ctx, name)
	if err != nil {
		return "", err
	}
	labels := f.Labels()
	labels[PodOwner], labels[ClusterUID] = c.cluster, c.ClusterUID
	pointName := "vx-fork-" + name
	point, err := c.machines.Capture(ctx, &cmachine.CaptureRequest{Machine: m.id,
		Described: &machine.Described{Name: &pointName, Labels: &machine.Labels{Labels: labels}}})
	if err != nil {
		return "", fmt.Errorf("capturing %s: %w", name, err)
	}
	ready, err := c.points.Ready(ctx, &pointpb.ReadyRequest{Point: point.GetId()})
	if err == nil && ready.Failed != nil {
		err = errors.New(ready.GetFailed())
	} else if err == nil && !ready.GetReady() {
		err = errors.New("it is not ready")
	}
	if err != nil {
		// Also when ctx is what ended.
		drop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return "", errors.Join(fmt.Errorf("point %s: %w", point.GetId(), err), c.DropPoint(drop, point.GetId()))
	}
	return point.GetId(), nil
}

// DropPoint removes the point. A point that is not there is removed.
func (c *Client) DropPoint(ctx context.Context, id string) error {
	if _, err := c.points.Remove(ctx, &pointpb.RemoveRequest{Point: id}); err != nil && status.Code(err) != codes.NotFound {
		return fmt.Errorf("removing point %s: %w", id, err)
	}
	return nil
}

// Restore makes the workload's machine from the point: its memory and a copy of its boot disk. The machine gets its
// own name, address and labels; what its program holds in memory, its environment included, is the point's. It may
// be called again with the same name. If it fails it leaves nothing that a start from the image would take up.
func (c *Client) Restore(ctx context.Context, w Workload, point string) error {
	if _, err := c.pod(ctx, w.Name); !errors.Is(err, ErrNotFound) {
		return err
	}
	labels := map[string]string{PodOwner: c.cluster, forkedFrom: point}
	for k, v := range w.Labels {
		labels[k] = v
	}
	if c.ClusterUID != "" {
		labels[ClusterUID] = c.ClusterUID
	}
	err := c.restore(ctx, w, point, labels)
	if err != nil {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if left := c.remove(clean, PodOwner, w.Name, true, 0); left != nil && !errors.Is(left, ErrNotFound) {
			err = errors.Join(err, left)
		}
	}
	return err
}

func (c *Client) restore(ctx context.Context, w Workload, point string, labels map[string]string) error {
	name := w.Name + "-boot"
	list, err := c.disks.List(ctx, &diskpb.ListRequest{Matching: &machine.Matching{Name: &name, Labels: map[string]string{PodOwner: c.cluster}}})
	if err != nil {
		return fmt.Errorf("listing disks: %w", err)
	}
	var id string
	for _, d := range list.GetDisks() {
		switch {
		case c.foreign(d.GetLabels()):
		case d.GetLabels()[forkedFrom] == point:
			id = d.GetId()
		default:
			// A disk of another start of this pod, whose contents the point's memory does not know.
			if err := c.DeleteVolume(ctx, d.GetId()); err != nil {
				return err
			}
		}
	}
	if id == "" {
		p, err := c.points.Get(ctx, &pointpb.GetRequest{Point: point})
		if err != nil {
			return fmt.Errorf("point %s: %w", point, err)
		}
		var from string
		for _, d := range p.GetDisks() {
			if d.GetName() == "boot" {
				from = d.GetDisk()
			}
		}
		if from == "" {
			return fmt.Errorf("point %s has no boot disk", point)
		}
		d, err := c.disks.Copy(ctx, &diskpb.CopyRequest{Disk: from, Described: &machine.Described{Name: &name, Labels: &machine.Labels{Labels: labels}}})
		if err != nil {
			return fmt.Errorf("copying the boot disk: %w", err)
		}
		id = d.GetId()
	}
	if err := c.ready(ctx, id); err != nil {
		return err
	}
	_, err = c.machines.Create(ctx, &cmachine.CreateRequest{
		Start:     &machine.Start{From: &machine.Start_Point{Point: &machine.FromPoint{Point: point, Disk: id}}},
		Described: &machine.Described{Name: &w.Name, Labels: &machine.Labels{Labels: labels}},
		Devices:   []*machine.Device{netDevice(w.Network)},
	})
	if err != nil {
		return fmt.Errorf("creating machine %s from point %s: %w", w.Name, point, err)
	}
	return nil
}
