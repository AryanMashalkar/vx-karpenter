package virtax

import (
	"context"
	"slices"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	cluster "github.com/AryanMashalkar/vx-karpenter/internal/pb/cluster"
	diskpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/disk"
	cmachine "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/machine"
	pointpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/point"
	machine "github.com/AryanMashalkar/vx-karpenter/internal/pb/machine"
)

type templates struct {
	created  *cmachine.CreateRequest
	captured *cmachine.CaptureRequest
	failed   *string
}

type templateMachines struct {
	cmachine.UnimplementedMachineServer
	*templates
}

func (f templateMachines) Create(_ context.Context, r *cmachine.CreateRequest) (*cluster.Placed, error) {
	f.templates.created = r
	return &cluster.Placed{Id: "mch_1"}, nil
}
func (f templateMachines) Capture(_ context.Context, r *cmachine.CaptureRequest) (*machine.Point, error) {
	f.templates.captured = r
	return &machine.Point{Id: "pnt_1"}, nil
}

type templateDisks struct{ diskpb.UnimplementedDiskServer }

func (templateDisks) List(context.Context, *diskpb.ListRequest) (*diskpb.ListAnswer, error) {
	return &diskpb.ListAnswer{}, nil
}
func (templateDisks) FromImage(context.Context, *diskpb.FromImageRequest) (*machine.Disk, error) {
	return &machine.Disk{Id: "dsk_1"}, nil
}
func (templateDisks) Ready(context.Context, *diskpb.ReadyRequest) (*machine.Disk, error) {
	return &machine.Disk{Id: "dsk_1", Ready: true}, nil
}

type templatePoints struct {
	pointpb.UnimplementedPointServer
	*templates
}

func (f templatePoints) Ready(_ context.Context, r *pointpb.ReadyRequest) (*machine.Point, error) {
	if r.Point != "pnt_1" {
		return nil, status.Error(codes.NotFound, r.Point)
	}
	return &machine.Point{Id: "pnt_1", Ready: f.failed == nil, Failed: f.failed}, nil
}

// The autoscaler removes every machine labelled Owner that has no node claim, so the template must not be.
func TestATemplateIsNotTakenForANodeAndItsPointIsWaitedFor(t *testing.T) {
	f := &templates{}
	c := serve(t, func(s *grpc.Server) {
		cmachine.RegisterMachineServer(s, templateMachines{templates: f})
		diskpb.RegisterDiskServer(s, templateDisks{})
		pointpb.RegisterPointServer(s, templatePoints{templates: f})
	})
	ctx := context.Background()

	id, err := c.Template(ctx, "t1", "docker.io/rancher/k3s:v1", "net_1", Shape{CPUs: 2, Memory: 1 << 30}, []string{"/bin/sh", "-c"}, []string{"echo", "x"})
	if err != nil || id != "mch_1" {
		t.Fatal(id, err)
	}
	labels := f.created.GetDescribed().GetLabels().GetLabels()
	if _, ok := labels[Owner]; ok || labels[PointOwner] != "test" {
		t.Fatalf("labels %v", labels)
	}
	oci := f.created.GetStart().GetOci()
	if oci.GetDisk() != "dsk_1" || oci.GetSize().GetCpus() != 2 || oci.GetSize().GetMemory() != 1<<30 ||
		!slices.Equal(oci.GetInside().GetRun().GetArgs(), []string{"echo", "x"}) ||
		f.created.GetDevices()[0].GetNet().GetNetwork() != "net_1" {
		t.Fatalf("created %v", f.created)
	}

	point, err := c.Capture(ctx, id, "t1")
	if err != nil || point != "pnt_1" {
		t.Fatal(point, err)
	}
	why := "lost"
	f.failed = &why
	if _, err := c.Capture(ctx, id, "t1"); err == nil {
		t.Fatal("a point that failed was given")
	}
}
