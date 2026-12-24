package virtax

import (
	"context"
	"io"
	"net"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	cluster "github.com/AryanMashalkar/vx-karpenter/internal/pb/cluster"
	diskpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/disk"
	fspb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/fs"
	insidepb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/inside"
	cmachine "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/machine"
	machine "github.com/AryanMashalkar/vx-karpenter/internal/pb/machine"
)

type podDisks struct {
	diskpb.UnimplementedDiskServer
	image    string
	owner    string
	uid      string
	created  []*diskpb.CreateRequest
	existing []*machine.Disk
	failed   string // why the disk could not be made, if it could not
	removed  []string
}

func (d *podDisks) List(context.Context, *diskpb.ListRequest) (*diskpb.ListAnswer, error) {
	return &diskpb.ListAnswer{Disks: d.existing}, nil
}
func (d *podDisks) FromImage(_ context.Context, r *diskpb.FromImageRequest) (*machine.Disk, error) {
	d.image, d.owner = r.GetImage(), r.GetDescribed().GetLabels().GetLabels()[PodOwner]
	d.uid = r.GetDescribed().GetLabels().GetLabels()[ClusterUID]
	return &machine.Disk{Id: "dsk_1"}, nil
}
func (d *podDisks) Ready(_ context.Context, r *diskpb.ReadyRequest) (*machine.Disk, error) {
	if d.failed != "" {
		return &machine.Disk{Id: r.GetDisk(), Failed: &d.failed}, nil
	}
	return &machine.Disk{Id: r.GetDisk(), Ready: true}, nil
}
func (d *podDisks) Remove(_ context.Context, r *diskpb.RemoveRequest) (*diskpb.RemoveAnswer, error) {
	d.removed = append(d.removed, r.GetDisk())
	d.existing = nil
	return &diskpb.RemoveAnswer{}, nil
}

type podMachines struct {
	cmachine.UnimplementedMachineServer
	created *cmachine.CreateRequest
	listed  []*cluster.Placed
	forced  []bool
	grace   uint64
}

func (m *podMachines) Create(_ context.Context, r *cmachine.CreateRequest) (*cluster.Placed, error) {
	m.created = r
	return &cluster.Placed{Id: "mch_1", Name: r.GetDescribed().GetName()}, nil
}
func (m *podMachines) List(context.Context, *cmachine.ListRequest) (*cmachine.ListAnswer, error) {
	return &cmachine.ListAnswer{Machines: m.listed}, nil
}

type podInside struct {
	insidepb.UnimplementedInsideServer
}

func (podInside) Logs(_ *insidepb.LogsRequest, s grpc.ServerStreamingServer[insidepb.Line]) error {
	s.Send(&insidepb.Line{Line: "one"})
	return s.Send(&insidepb.Line{Line: "two"})
}

// The exit file is there once the fake holds something for it.
type podFs struct {
	fspb.UnimplementedFsServer
	exit *string
}

func (f podFs) Read(_ *fspb.ReadRequest, s grpc.ServerStreamingServer[fspb.Read]) error {
	if f.exit == nil || *f.exit == "" {
		return status.Error(codes.NotFound, "no such file")
	}
	return s.Send(&fspb.Read{Read: &fspb.Read_Bytes{Bytes: []byte(*f.exit)}})
}

func dialPods(t *testing.T, d *podDisks, m *podMachines, exit ...*string) *Client {
	lis := bufconn.Listen(1 << 20)
	s := grpc.NewServer()
	diskpb.RegisterDiskServer(s, d)
	cmachine.RegisterMachineServer(s, m)
	insidepb.RegisterInsideServer(s, podInside{})
	files := podFs{}
	if len(exit) > 0 {
		files.exit = exit[0]
	}
	fspb.RegisterFsServer(s, files)
	go s.Serve(lis)
	t.Cleanup(s.Stop)
	conn, err := grpc.NewClient("passthrough:///x", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	return New(conn, "test")
}

func TestRunMakesAMachineFromTheImage(t *testing.T) {
	d, m := &podDisks{}, &podMachines{}
	c := dialPods(t, d, m)
	err := c.Run(context.Background(), Workload{Name: "p1", Image: "docker.io/library/nginx:1.29", Args: []string{"-v"},
		Env: map[string]string{"A": "1"}, CPUs: 2, Memory: 512 << 20, Restart: OnFailure, Network: "net1"})
	if err != nil {
		t.Fatal(err)
	}
	oci := m.created.GetStart().GetOci()
	if d.image != "docker.io/library/nginx:1.29" || d.owner != "test" || oci.GetDisk() != "dsk_1" {
		t.Fatalf("disk: image %q owner %q, machine from %q", d.image, d.owner, oci.GetDisk())
	}
	run := oci.GetInside().GetRun()
	if oci.GetSize().GetCpus() != 2 || oci.GetSize().GetMemory() != 512<<20 || run.GetArgs()[0] != "-v" ||
		run.GetWhenItEnds() != machine.WhenItEnds_WHEN_IT_ENDS_RESTART_ON_FAILURE ||
		oci.GetInside().GetEnvironment().GetEnv()["A"].GetValue() != "1" {
		t.Fatalf("machine: %v", oci)
	}
	if n := m.created.GetDevices()[0].GetNet(); n.GetNetwork() != "net1" {
		t.Fatalf("net: %v", n)
	}
	if l := m.created.GetDescribed().GetLabels().GetLabels(); l[PodOwner] != "test" || l[Owner] != "" {
		t.Fatalf("labels: %v", l)
	}
}

func TestStatesTellRunningFromEnded(t *testing.T) {
	net := &machine.Shape{Devices: []*machine.Device{{Kind: &machine.Device_Net{Net: &machine.NetDevice{Name: "eth0", Address: new("10.1.0.5")}}}}}
	m := &podMachines{listed: []*cluster.Placed{
		{Name: "up", Phase: machine.Phase_PHASE_RUNNING, Wanted: machine.Phase_PHASE_RUNNING, Shape: net},
		{Name: "new", Phase: machine.Phase_PHASE_STOPPED, Wanted: machine.Phase_PHASE_RUNNING},
		{Name: "done", Phase: machine.Phase_PHASE_STOPPED, Wanted: machine.Phase_PHASE_RUNNING, Ended: &cluster.Placed_Code{Code: 3}},
	}}
	got, err := dialPods(t, &podDisks{}, m).States(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !got[0].Running || got[0].Address != "10.1.0.5" || got[0].Ended || got[1].Running || got[1].Ended || !got[2].Ended || got[2].ExitCode != 3 {
		t.Fatalf("%+v", got)
	}
}

func TestLogsJoinsTheLines(t *testing.T) {
	m := &podMachines{listed: []*cluster.Placed{{Id: "mch_1", Name: "p1"}}}
	r, err := dialPods(t, &podDisks{}, m).Logs(context.Background(), "p1", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	all, _ := io.ReadAll(r)
	if string(all) != "one\ntwo\n" {
		t.Fatalf("%q", all)
	}
}

func TestAJobsCommandIsWrappedToKeepItsExitCode(t *testing.T) {
	m := &podMachines{}
	err := dialPods(t, &podDisks{}, m).Run(context.Background(), Workload{Name: "j", Image: "busybox",
		Command: []string{"sh", "-c"}, Args: []string{"exit 3"}, CPUs: 1, Memory: 256 << 20, Restart: Never, Network: "n"})
	if err != nil {
		t.Fatal(err)
	}
	run := m.created.GetStart().GetOci().GetInside().GetRun()
	got := append(run.GetCommand(), run.GetArgs()...)
	if got[0] != "/bin/sh" || !slices.Equal(got[len(got)-3:], []string{"sh", "-c", "exit 3"}) {
		t.Fatalf("%q", got)
	}
}

func TestExitReadsTheCodeOnceItIsWritten(t *testing.T) {
	file := ""
	c := dialPods(t, &podDisks{}, &podMachines{listed: []*cluster.Placed{{Id: "mch_1", Name: "j"}}}, &file)
	if _, done, err := c.Exit(context.Background(), "j"); done || err != nil {
		t.Fatalf("before: done %v, %v", done, err)
	}
	file = "3\n"
	if code, done, err := c.Exit(context.Background(), "j"); code != 3 || !done || err != nil {
		t.Fatalf("after: %d %v %v", code, done, err)
	}
}

func TestAStoppedMachineNobodyWantsRunningHasEndedWithoutACode(t *testing.T) {
	m := &podMachines{listed: []*cluster.Placed{{Name: "gone", Phase: machine.Phase_PHASE_STOPPED, Wanted: machine.Phase_PHASE_STOPPED}}}
	got, err := dialPods(t, &podDisks{}, m).States(context.Background())
	if err != nil || !got[0].Ended || !got[0].NoCode {
		t.Fatalf("%+v %v", got, err)
	}
}

func (d *podDisks) Create(_ context.Context, r *diskpb.CreateRequest) (*machine.Disk, error) {
	d.created = append(d.created, r)
	return &machine.Disk{Id: "dsk_9"}, nil
}

func TestAWorkloadsVolumesAreBlocksMountedWhereItSays(t *testing.T) {
	m := &podMachines{}
	err := dialPods(t, &podDisks{}, m).Run(context.Background(), Workload{Name: "p", Image: "x", CPUs: 1, Memory: 256 << 20,
		Restart: Always, Network: "n", Disks: []Mount{{Disk: "dsk_7", At: "/data"}}})
	if err != nil {
		t.Fatal(err)
	}
	b := m.created.GetDevices()[1].GetBlock()
	if b.GetDisk() != "dsk_7" || b.GetMountAt() != "/data" || b.GetName() != "vol0" {
		t.Fatalf("%v", m.created.GetDevices())
	}
}

func TestAVolumeIsAnEmptyDiskMadeOnce(t *testing.T) {
	d := &podDisks{}
	c := dialPods(t, d, &podMachines{})
	id, err := c.CreateVolume(context.Background(), "pvc-1", 1<<30)
	if err != nil || id != "dsk_9" || d.created[0].GetSize() != 1<<30 || d.created[0].GetDescribed().GetName() != "pvc-1" ||
		d.created[0].GetDescribed().GetLabels().GetLabels()[VolumeOwner] != "test" {
		t.Fatalf("%q %v %v", id, err, d.created)
	}
	d.existing = []*machine.Disk{{Id: "dsk_9"}}
	if id, err = c.CreateVolume(context.Background(), "pvc-1", 1<<30); err != nil || id != "dsk_9" || len(d.created) != 1 {
		t.Fatalf("again: %q %v, made %d", id, err, len(d.created))
	}
}

func (m *podMachines) Stop(_ context.Context, r *cmachine.StopRequest) (*cluster.Wanted, error) {
	m.forced, m.grace = append(m.forced, r.GetForce()), r.GetGrace()
	return &cluster.Wanted{}, nil
}
func (m *podMachines) Remove(context.Context, *cmachine.RemoveRequest) (*cmachine.RemoveAnswer, error) {
	m.listed = nil
	return &cmachine.RemoveAnswer{}, nil
}

func TestAPodIsAskedToStopSoThatItsDataIsWritten(t *testing.T) {
	m := &podMachines{listed: []*cluster.Placed{{Id: "mch_1", Name: "p"}}}
	if err := dialPods(t, &podDisks{}, m).Delete(context.Background(), "p", 45*time.Second); err != nil {
		t.Fatal(err)
	}
	if len(m.forced) != 1 || m.forced[0] || m.grace != 45 {
		t.Fatalf("stops: %v, grace %d", m.forced, m.grace)
	}
}

func machines(name string) []*cluster.Placed { return []*cluster.Placed{{Id: "mch_1", Name: name}} }

func TestAFailedDiskIsRemovedAndNeverUsed(t *testing.T) {
	ctx := context.Background()
	d, m := &podDisks{failed: "no such image"}, &podMachines{}
	c := dialPods(t, d, m)
	work := Workload{Name: "p", Image: "x", CPUs: 1, Memory: 256 << 20, Restart: Always, Network: "n"}
	// Made now, and found from an earlier try.
	for _, existing := range [][]*machine.Disk{nil, {{Id: "dsk_old"}}} {
		d.existing, d.removed = existing, nil
		if err := c.Run(ctx, work); err == nil || m.created != nil || len(d.removed) != 1 {
			t.Fatalf("err %v, machine %v, removed %v", err, m.created, d.removed)
		}
		d.existing, d.removed = existing, nil
		if id, err := c.CreateVolume(ctx, "pvc-1", 1<<30); err == nil || len(d.removed) != 1 {
			t.Fatalf("volume %q, removed %v", id, d.removed)
		}
	}
}

func TestOwnedGivesThePodOfEveryMachineAndBootDisk(t *testing.T) {
	d := &podDisks{existing: []*machine.Disk{{Id: "dsk_1", Name: "a-boot", Labels: map[string]string{"uid": "1"}}, {Id: "dsk_2", Name: "b-boot", Labels: map[string]string{"uid": "2"}}}}
	m := &podMachines{listed: []*cluster.Placed{{Id: "mch_1", Name: "a", Labels: map[string]string{"uid": "1"}}}}
	got, err := dialPods(t, d, m).Owned(context.Background())
	if err != nil || len(got) != 2 || got["a"] != "1" || got["b"] != "2" {
		t.Fatal(got, err)
	}
}
