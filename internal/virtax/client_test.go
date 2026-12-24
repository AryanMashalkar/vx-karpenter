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

	cluster "github.com/AryanMashalkar/vx-karpenter/internal/pb/cluster"
	diskpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/disk"
	cmachine "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/machine"
	machine "github.com/AryanMashalkar/vx-karpenter/internal/pb/machine"
)

// A machine that takes one more poll to stop, and a boot disk that stays after it is removed.
type fake struct {
	machine, disk bool
	refusals      int
}

type fakeDisks struct {
	diskpb.UnimplementedDiskServer
	*fake
}
type fakeMachines struct {
	cmachine.UnimplementedMachineServer
	*fake
}

func (f fakeMachines) List(context.Context, *cmachine.ListRequest) (*cmachine.ListAnswer, error) {
	a := &cmachine.ListAnswer{}
	if f.machine {
		a.Machines = []*cluster.Placed{{Id: "mch_1", Name: "n1"}}
	}
	return a, nil
}
func (f fakeMachines) Stop(context.Context, *cmachine.StopRequest) (*cluster.Wanted, error) {
	return &cluster.Wanted{}, nil
}
func (f fakeMachines) Remove(context.Context, *cmachine.RemoveRequest) (*cmachine.RemoveAnswer, error) {
	if f.refusals > 0 {
		f.fake.refusals--
		return nil, status.Error(codes.FailedPrecondition, "still running")
	}
	f.fake.machine = false
	return &cmachine.RemoveAnswer{}, nil
}
func (f fakeDisks) List(context.Context, *diskpb.ListRequest) (*diskpb.ListAnswer, error) {
	a := &diskpb.ListAnswer{}
	if f.disk {
		a.Disks = []*machine.Disk{{Id: "dsk_1"}}
	}
	return a, nil
}
func (f fakeDisks) Remove(context.Context, *diskpb.RemoveRequest) (*diskpb.RemoveAnswer, error) {
	f.fake.disk = false
	return &diskpb.RemoveAnswer{}, nil
}

func TestTerminateWaitsForTheStopAndRemovesTheDisk(t *testing.T) {
	f := &fake{machine: true, disk: true, refusals: 2}
	lis := bufconn.Listen(1 << 20)
	s := grpc.NewServer()
	cmachine.RegisterMachineServer(s, fakeMachines{fake: f})
	diskpb.RegisterDiskServer(s, fakeDisks{fake: f})
	go s.Serve(lis)
	defer s.Stop()
	conn, err := grpc.NewClient("passthrough:///x", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	c := New(conn, "test")
	c.poll = 1

	if err := c.Terminate(context.Background(), "n1"); err != nil {
		t.Fatal(err)
	}
	if f.machine || f.disk {
		t.Fatalf("left behind: machine %v, disk %v", f.machine, f.disk)
	}
	if err := c.Terminate(context.Background(), "n1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second: %v", err)
	}
}
