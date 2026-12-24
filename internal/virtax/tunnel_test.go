package virtax

import (
	"context"
	"io"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	cluster "github.com/AryanMashalkar/vx-karpenter/internal/pb/cluster"
	insidepb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/inside"
	cmachine "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/machine"
)

// A machine that listens on port 80 alone and says back what it is sent.
type echo struct {
	insidepb.UnimplementedInsideServer
}

func (echo) Tunnel(s grpc.BidiStreamingServer[insidepb.TunnelRequest, insidepb.Chunk]) error {
	first, err := s.Recv()
	if err != nil {
		return err
	}
	start := first.GetStart()
	if start.GetMachine() != "mch_1" || start.GetPort().GetAddress() != "10.1.0.5" {
		return status.Errorf(codes.InvalidArgument, "%v", start)
	}
	if start.GetPort().GetPort() != 80 {
		return status.Error(codes.NotFound, "nothing listens there")
	}
	if err := s.SendHeader(nil); err != nil {
		return err
	}
	for {
		r, err := s.Recv()
		if err != nil {
			return nil
		}
		if err := s.Send(&insidepb.Chunk{Bytes: r.GetChunk().GetBytes()}); err != nil {
			return err
		}
	}
}

func TestDialReachesAPortInThePodsMachine(t *testing.T) {
	c := serve(t, func(s *grpc.Server) {
		cmachine.RegisterMachineServer(s, &podMachines{listed: []*cluster.Placed{{Id: "mch_1", Name: "p"}}})
		insidepb.RegisterInsideServer(s, echo{})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if conn, err := c.Dial(ctx, "p", "10.1.0.5", 81); err == nil {
		conn.Close()
		t.Fatal("connected where nothing listens")
	}
	conn, err := c.Dial(ctx, "p", "10.1.0.5", 80)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(time.Second))
	if _, err := io.WriteString(conn, "hello"); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 5)
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != "hello" {
		t.Fatal(string(got), err)
	}
}
