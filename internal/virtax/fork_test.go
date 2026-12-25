package virtax

import (
	"context"
	"net"
	"slices"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	cluster "github.com/AryanMashalkar/vx-karpenter/internal/pb/cluster"
	diskpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/disk"
	cmachine "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/machine"
	pointpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/point"
	machine "github.com/AryanMashalkar/vx-karpenter/internal/pb/machine"
)

type forkPoints struct {
	pointpb.UnimplementedPointServer
	listed  []*machine.Point
	ready   *machine.Point
	removed []string
}

func (p *forkPoints) List(context.Context, *pointpb.ListRequest) (*pointpb.ListAnswer, error) {
	return &pointpb.ListAnswer{Points: p.listed}, nil
}
func (p *forkPoints) Get(context.Context, *pointpb.GetRequest) (*machine.Point, error) {
	return &machine.Point{Id: "pnt_1", Ready: true, Disks: []*machine.PointDisk{{Name: "boot", Disk: "dsk_point"}}}, nil
}
func (p *forkPoints) Ready(context.Context, *pointpb.ReadyRequest) (*machine.Point, error) {
	return p.ready, nil
}
func (p *forkPoints) Remove(_ context.Context, r *pointpb.RemoveRequest) (*pointpb.RemoveAnswer, error) {
	p.removed = append(p.removed, r.GetPoint())
	return &pointpb.RemoveAnswer{}, nil
}

type forkDisks struct {
	podDisks
	copied *diskpb.CopyRequest
}

func (d *forkDisks) Copy(_ context.Context, r *diskpb.CopyRequest) (*machine.Disk, error) {
	d.copied = r
	d.existing = []*machine.Disk{{Id: "dsk_copy", Labels: r.GetDescribed().GetLabels().GetLabels()}}
	return d.existing[0], nil
}

type forkMachines struct {
	podMachines
	refuse   bool
	captured *cmachine.CaptureRequest
}

func (m *forkMachines) Create(ctx context.Context, r *cmachine.CreateRequest) (*cluster.Placed, error) {
	if m.refuse {
		return nil, status.Error(codes.ResourceExhausted, "no room")
	}
	return m.podMachines.Create(ctx, r)
}
func (m *forkMachines) Capture(_ context.Context, r *cmachine.CaptureRequest) (*machine.Point, error) {
	m.captured = r
	return &machine.Point{Id: "pnt_1"}, nil
}

func dialFork(t *testing.T, p *forkPoints, d *forkDisks, m *forkMachines) *Client {
	lis := bufconn.Listen(1 << 20)
	s := grpc.NewServer()
	pointpb.RegisterPointServer(s, p)
	diskpb.RegisterDiskServer(s, d)
	cmachine.RegisterMachineServer(s, m)
	go s.Serve(lis)
	t.Cleanup(s.Stop)
	conn, err := grpc.NewClient("passthrough:///x", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	c := New(conn, "test")
	c.ClusterUID = "uid-1"
	return c
}

var aFork = Fork{Namespace: "default", Owner: "rs-1", Hash: "abc"}

func TestRestoreMakesAMachineFromThePointAndACopyOfItsDisk(t *testing.T) {
	p, d, m := &forkPoints{}, &forkDisks{}, &forkMachines{}
	c := dialFork(t, p, d, m)
	if err := c.Restore(context.Background(), Workload{Name: "p1", Network: "net1", Labels: map[string]string{"pod": "web"}}, "pnt_1"); err != nil {
		t.Fatal(err)
	}
	from := m.created.GetStart().GetPoint()
	labels := m.created.GetDescribed().GetLabels().GetLabels()
	if d.copied.GetDisk() != "dsk_point" || from.GetPoint() != "pnt_1" || from.GetDisk() != "dsk_copy" ||
		labels[forkedFrom] != "pnt_1" || labels[ClusterUID] != "uid-1" || labels["pod"] != "web" || m.created.GetDevices()[0].GetNet().GetNetwork() != "net1" {
		t.Fatalf("%v %v %v", d.copied, from, labels)
	}
}

func TestAFailedRestoreLeavesNoDisk(t *testing.T) {
	d, m := &forkDisks{}, &forkMachines{refuse: true}
	c := dialFork(t, &forkPoints{}, d, m)
	if err := c.Restore(context.Background(), Workload{Name: "p1", Network: "net1"}, "pnt_1"); err == nil {
		t.Fatal("no error")
	}
	if !slices.Contains(d.removed, "dsk_copy") {
		t.Fatalf("removed %v", d.removed)
	}
}

func TestADiskLeftByARestoreIsNotTakenForTheImage(t *testing.T) {
	d := &forkDisks{}
	d.existing = []*machine.Disk{{Id: "dsk_left", Labels: map[string]string{forkedFrom: "pnt_1"}}}
	c := dialFork(t, &forkPoints{}, d, &forkMachines{})
	id, err := c.imageDisk(context.Background(), Workload{Name: "p1", Image: "x"}, map[string]string{})
	if err != nil || id != "dsk_1" || !slices.Contains(d.removed, "dsk_left") {
		t.Fatal(id, err, d.removed)
	}
}

func TestForkPointsAreThisClustersOnly(t *testing.T) {
	mine := aFork.Labels()
	mine[PodOwner], mine[ClusterUID] = "test", "uid-1"
	theirs := aFork.Labels()
	theirs[PodOwner], theirs[ClusterUID] = "test", "uid-2"
	why := "cannot"
	p := &forkPoints{listed: []*machine.Point{{Id: "a", Ready: true, Labels: mine}, {Id: "b", Labels: theirs},
		{Id: "c", Labels: map[string]string{PodOwner: "test", ClusterUID: "uid-1"}}, {Id: "d", Failed: &why, Labels: mine}}}
	got, err := dialFork(t, p, &forkDisks{}, &forkMachines{}).ForkPoints(context.Background())
	if err != nil || len(got) != 2 || got[0].ID != "a" || got[0].Fork != aFork || !got[0].Ready || got[1].ID != "d" || !got[1].Failed {
		t.Fatal(got, err)
	}
}

func TestACaptureThatCannotBeKeptIsRemoved(t *testing.T) {
	why := "no space"
	p, m := &forkPoints{ready: &machine.Point{Id: "pnt_1", Failed: &why}}, &forkMachines{}
	m.listed = []*cluster.Placed{{Id: "mch_1", Name: "p1", Labels: map[string]string{ClusterUID: "uid-1"}}}
	c := dialFork(t, p, &forkDisks{}, m)
	if _, err := c.CaptureFork(context.Background(), "p1", aFork); err == nil {
		t.Fatal("no error")
	}
	if !slices.Equal(p.removed, []string{"pnt_1"}) {
		t.Fatalf("removed %v", p.removed)
	}
	labels := m.captured.GetDescribed().GetLabels().GetLabels()
	if m.captured.GetMachine() != "mch_1" || labels[forkOwner] != "rs-1" || labels[PodOwner] != "test" || labels[ClusterUID] != "uid-1" {
		t.Fatal(labels)
	}
}

func TestACopyMayNotBeCaptured(t *testing.T) {
	m := &forkMachines{}
	labels := aFork.Labels()
	labels[ClusterUID] = "uid-1"
	m.listed = []*cluster.Placed{{Id: "mch_1", Name: "p1", Labels: labels}}
	c := dialFork(t, &forkPoints{}, &forkDisks{}, m)
	if f, ok, err := c.MachineFork(context.Background(), "p1"); err != nil || !ok || f != aFork {
		t.Fatal(f, ok, err)
	}
	labels[forkedFrom] = "pnt_1"
	if _, ok, err := c.MachineFork(context.Background(), "p1"); err != nil || ok {
		t.Fatal(ok, err)
	}
}
