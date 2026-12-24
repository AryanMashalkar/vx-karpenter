package csi

import (
	"context"
	"net"
	"path/filepath"
	"testing"
	"time"

	spec "github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

type disks struct {
	sizes   map[string]uint64
	deleted []string
}

func (d *disks) CreateVolume(_ context.Context, name string, size uint64) (string, error) {
	d.sizes[name] = size
	return "dsk_" + name, nil
}
func (d *disks) DeleteVolume(_ context.Context, id string) error {
	d.deleted = append(d.deleted, id)
	return nil
}

// dial serves the driver on a socket, as the provisioner reaches it.
func dial(t *testing.T, v Volumes) *grpc.ClientConn {
	socket := filepath.Join(t.TempDir(), "csi.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, socket, v) }()
	t.Cleanup(func() { cancel(); <-done })
	for range 200 {
		if c, err := net.Dial("unix", socket); err == nil {
			c.Close()
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	conn, err := grpc.NewClient("unix://"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func request(name string, size int64, mode spec.VolumeCapability_AccessMode_Mode) *spec.CreateVolumeRequest {
	return &spec.CreateVolumeRequest{Name: name, CapacityRange: &spec.CapacityRange{RequiredBytes: size},
		VolumeCapabilities: []*spec.VolumeCapability{{
			AccessType: &spec.VolumeCapability_Mount{Mount: &spec.VolumeCapability_MountVolume{}},
			AccessMode: &spec.VolumeCapability_AccessMode{Mode: mode},
		}}}
}

func TestAClaimBecomesADiskOfItsSizeAndGoesWithIt(t *testing.T) {
	d := &disks{sizes: map[string]uint64{}}
	c := spec.NewControllerClient(dial(t, d))
	ctx := context.Background()
	made, err := c.CreateVolume(ctx, request("pvc-1", 2<<30, spec.VolumeCapability_AccessMode_SINGLE_NODE_WRITER))
	if err != nil || made.GetVolume().GetVolumeId() != "dsk_pvc-1" || made.GetVolume().GetCapacityBytes() != 2<<30 || d.sizes["pvc-1"] != 2<<30 {
		t.Fatalf("%v %v %v", made, err, d.sizes)
	}
	if _, err := c.DeleteVolume(ctx, &spec.DeleteVolumeRequest{VolumeId: "dsk_pvc-1"}); err != nil || d.deleted[0] != "dsk_pvc-1" {
		t.Fatal(err, d.deleted)
	}
}

func TestAVolumeManyMachinesWouldShareIsRefused(t *testing.T) {
	d := &disks{sizes: map[string]uint64{}}
	c := spec.NewControllerClient(dial(t, d))
	_, err := c.CreateVolume(context.Background(), request("p", 1, spec.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER))
	if status.Code(err) != codes.InvalidArgument || len(d.sizes) != 0 {
		t.Fatal(err, d.sizes)
	}
}

func TestTheDriverSaysItsNameAndThatItMakesVolumes(t *testing.T) {
	conn := dial(t, &disks{})
	ctx := context.Background()
	info, err := spec.NewIdentityClient(conn).GetPluginInfo(ctx, &spec.GetPluginInfoRequest{})
	if err != nil || info.GetName() != DriverName {
		t.Fatal(info, err)
	}
	caps, err := spec.NewControllerClient(conn).ControllerGetCapabilities(ctx, &spec.ControllerGetCapabilitiesRequest{})
	if err != nil || len(caps.GetCapabilities()) != 1 || caps.GetCapabilities()[0].GetRpc().GetType() != spec.ControllerServiceCapability_RPC_CREATE_DELETE_VOLUME {
		t.Fatal(caps, err)
	}
}

func TestTheDiskOfABoundClaimIsItsVolumesHandle(t *testing.T) {
	claim := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "data"},
		Spec: corev1.PersistentVolumeClaimSpec{VolumeName: "pv1"}}
	volume := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv1"}, Spec: corev1.PersistentVolumeSpec{
		PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: DriverName, VolumeHandle: "dsk_7"}}}}
	pending := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "new"}}
	c := Claims{Client: fake.NewClientset(claim, volume, pending)}
	if id, err := c.Disk(context.Background(), "default", "data"); err != nil || id != "dsk_7" {
		t.Fatal(id, err)
	}
	if _, err := c.Disk(context.Background(), "default", "new"); err == nil {
		t.Fatal("an unbound claim has no disk")
	}
}
