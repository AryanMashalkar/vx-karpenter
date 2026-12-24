package virtax

import (
	"context"
	"errors"
	"net"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	networkpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/network"
	pointpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/point"
	machine "github.com/AryanMashalkar/vx-karpenter/internal/pb/machine"
)

// serve runs the services on a connection in memory.
func serve(t *testing.T, register func(*grpc.Server)) *Client {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	s := grpc.NewServer()
	register(s)
	go s.Serve(lis)
	t.Cleanup(s.Stop)
	conn, err := grpc.NewClient("passthrough:///x", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	c := New(conn, "test")
	c.poll = 1
	return c
}

type somePoints struct {
	pointpb.UnimplementedPointServer
}

func (somePoints) Get(_ context.Context, r *pointpb.GetRequest) (*machine.Point, error) {
	why := "the disk was lost"
	boot := []*machine.PointDisk{{Name: "boot", Disk: "dsk_1"}}
	switch r.Point {
	case "good":
		return &machine.Point{Ready: true, Disks: boot}, nil
	case "taking":
		return &machine.Point{Disks: boot}, nil
	case "failed":
		return &machine.Point{Failed: &why, Disks: boot}, nil
	case "bare":
		return &machine.Point{Ready: true}, nil
	case "down":
		return nil, status.Error(codes.Unavailable, "no leader")
	}
	return nil, status.Error(codes.NotFound, "no such point")
}

type someNetworks struct {
	networkpb.UnimplementedNetworkServer
}

func (someNetworks) Get(_ context.Context, r *networkpb.GetRequest) (*machine.Network, error) {
	switch r.Network {
	case "good":
		return &machine.Network{}, nil
	case "down":
		return nil, status.Error(codes.Unavailable, "no leader")
	}
	return nil, status.Error(codes.NotFound, "no such network")
}

func TestAPointAndANetworkAreCheckedForWhatIsWrong(t *testing.T) {
	c := serve(t, func(s *grpc.Server) {
		pointpb.RegisterPointServer(s, somePoints{})
		networkpb.RegisterNetworkServer(s, someNetworks{})
	})
	ctx := context.Background()
	check := func(err error, what, want string) {
		t.Helper()
		var wrong *Unusable
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", what, err)
		case want == "unknown" && (err == nil || errors.As(err, &wrong)):
			t.Errorf("%s: %v, wanted an error that says nothing about it", what, err)
		case want != "" && want != "unknown" && (!errors.As(err, &wrong) || wrong.Reason != want):
			t.Errorf("%s: %v, wanted %s", what, err, want)
		}
	}
	for point, want := range map[string]string{"good": "", "taking": "PointNotReady", "failed": "PointFailed", "bare": "PointHasNoBootDisk", "gone": "PointNotFound", "down": "unknown"} {
		check(c.CheckPoint(ctx, point), "point "+point, want)
	}
	for network, want := range map[string]string{"good": "", "gone": "NetworkNotFound", "down": "unknown"} {
		check(c.CheckNetwork(ctx, network), "network "+network, want)
	}
}
