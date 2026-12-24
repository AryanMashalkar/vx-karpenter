package virtax

import (
	"context"
	"maps"
	"net"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	cluster "github.com/AryanMashalkar/vx-karpenter/internal/pb/cluster"
	portpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/port"
)

type portServer struct {
	portpb.UnimplementedPortServer
	ports     []*cluster.PublicPort
	allocated map[string]string
	updated   map[string]string
}

func (s *portServer) List(context.Context, *portpb.ListRequest) (*portpb.ListAnswer, error) {
	return &portpb.ListAnswer{Ports: s.ports}, nil
}
func (s *portServer) Allocate(_ context.Context, r *portpb.AllocateRequest) (*cluster.PublicPort, error) {
	s.allocated = r.GetDescribed().GetLabels().GetLabels()
	return &cluster.PublicPort{Id: "prt_new"}, nil
}
func (s *portServer) Update(_ context.Context, r *portpb.UpdateRequest) (*cluster.PublicPort, error) {
	s.updated = r.GetDescribed().GetLabels().GetLabels()
	return &cluster.PublicPort{Id: r.GetPort()}, nil
}

// Two clusters may be given one CLUSTER_NAME: neither sees the other's ports.
func TestPublicPortsAreToldApartByTheClustersUID(t *testing.T) {
	ctx := context.Background()
	held := func(id string, labels map[string]string) *cluster.PublicPort {
		return &cluster.PublicPort{Id: id, Labels: labels}
	}
	server := &portServer{ports: []*cluster.PublicPort{
		held("prt_ours", map[string]string{PortOwner: "test", ClusterUID: "uid-a"}),
		held("prt_theirs", map[string]string{PortOwner: "test", ClusterUID: "uid-b"}),
		held("prt_before", map[string]string{PortOwner: "test"}),
	}}
	lis := bufconn.Listen(1 << 20)
	s := grpc.NewServer()
	portpb.RegisterPortServer(s, server)
	go s.Serve(lis)
	t.Cleanup(s.Stop)
	conn, err := grpc.NewClient("passthrough:///x", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	c := New(conn, "test")
	c.ClusterUID = "uid-a"
	ports, err := c.Ports(ctx)
	if err != nil || len(ports) != 2 || ports[0].ID != "prt_ours" || !ports[0].Ours || ports[1].ID != "prt_before" || ports[1].Ours {
		t.Fatal(ports, err)
	}
	want := map[string]string{PortOwner: "test", ClusterUID: "uid-a", "service": "u1-80"}
	if _, err := c.Allocate(ctx, "ports", "u1-80", 80, Target{Machine: "mch_1", Port: 31000}, nil); err != nil || !maps.Equal(server.allocated, want) {
		t.Fatal(server.allocated, err)
	}
	if err := c.Claim(ctx, "prt_before", "u1-80"); err != nil || !maps.Equal(server.updated, want) {
		t.Fatal(server.updated, err)
	}
}
