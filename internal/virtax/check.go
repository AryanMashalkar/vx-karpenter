package virtax

import (
	"context"
	"fmt"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	networkpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/network"
	pointpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/point"
)

// Unusable says why nodes cannot be made from what was named. Any other error from a check says nothing of it either
// way, as when virtax cannot be reached.
type Unusable struct{ Reason, Message string }

func (u *Unusable) Error() string { return u.Message }

func unusable(reason, format string, args ...any) error {
	return &Unusable{Reason: reason, Message: fmt.Sprintf(format, args...)}
}

// missing says virtax knows nothing of that id, also one that is not an id at all.
func missing(err error) bool {
	code := status.Code(err)
	return code == codes.NotFound || code == codes.InvalidArgument
}

// CheckPoint says whether nodes can be restored from the point.
func (c *Client) CheckPoint(ctx context.Context, point string) error {
	p, err := c.points.Get(ctx, &pointpb.GetRequest{Point: point})
	switch {
	case missing(err):
		return unusable("PointNotFound", "no point %q on virtax", point)
	case err != nil:
		return fmt.Errorf("point %s: %w", point, err)
	case p.Failed != nil:
		return unusable("PointFailed", "point %s can never be ready: %s", point, p.GetFailed())
	case !p.GetReady():
		return unusable("PointNotReady", "point %s is not ready yet", point)
	}
	for _, d := range p.GetDisks() {
		if d.GetName() == "boot" {
			return nil
		}
	}
	return unusable("PointHasNoBootDisk", "point %s has no disk named boot", point)
}

// CheckNetwork says whether the network is there.
func (c *Client) CheckNetwork(ctx context.Context, network string) error {
	_, err := c.networks.Get(ctx, &networkpb.GetRequest{Network: network})
	switch {
	case missing(err):
		return unusable("NetworkNotFound", "no network %q on virtax", network)
	case err != nil:
		return fmt.Errorf("network %s: %w", network, err)
	}
	return nil
}
