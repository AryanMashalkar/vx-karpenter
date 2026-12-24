// Package csi is a CSI driver whose volumes are virtax disks. It serves the controller part, which makes and removes
// the disks; the virtual kubelet attaches them to pod machines.
package csi

import (
	"context"
	"errors"
	"net"
	"os"

	spec "github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// DriverName is what a StorageClass names as its provisioner.
const DriverName = "virtax.csi.vx-karpenter.dev"

// Volumes is what the driver needs of virtax.
type Volumes interface {
	CreateVolume(ctx context.Context, name string, size uint64) (string, error)
	DeleteVolume(ctx context.Context, id string) error
}

// Driver serves CSI's identity and controller services.
type Driver struct {
	spec.UnimplementedIdentityServer
	spec.UnimplementedControllerServer
	Volumes Volumes
}

// Serve listens on the unix socket until ctx ends.
func Serve(ctx context.Context, socket string, v Volumes) error {
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	server := grpc.NewServer()
	d := &Driver{Volumes: v}
	spec.RegisterIdentityServer(server, d)
	spec.RegisterControllerServer(server, d)
	go func() {
		<-ctx.Done()
		server.GracefulStop()
	}()
	return server.Serve(listener)
}

// GetPluginInfo says the driver's name.
func (d *Driver) GetPluginInfo(context.Context, *spec.GetPluginInfoRequest) (*spec.GetPluginInfoResponse, error) {
	return &spec.GetPluginInfoResponse{Name: DriverName, VendorVersion: "0.1.0"}, nil
}

// GetPluginCapabilities says there is a controller service.
func (d *Driver) GetPluginCapabilities(context.Context, *spec.GetPluginCapabilitiesRequest) (*spec.GetPluginCapabilitiesResponse, error) {
	return &spec.GetPluginCapabilitiesResponse{Capabilities: []*spec.PluginCapability{{Type: &spec.PluginCapability_Service_{
		Service: &spec.PluginCapability_Service{Type: spec.PluginCapability_Service_CONTROLLER_SERVICE}}}}}, nil
}

// Probe says the driver is up.
func (d *Driver) Probe(context.Context, *spec.ProbeRequest) (*spec.ProbeResponse, error) {
	return &spec.ProbeResponse{}, nil
}

// ControllerGetCapabilities says volumes are made and removed.
func (d *Driver) ControllerGetCapabilities(context.Context, *spec.ControllerGetCapabilitiesRequest) (*spec.ControllerGetCapabilitiesResponse, error) {
	return &spec.ControllerGetCapabilitiesResponse{Capabilities: []*spec.ControllerServiceCapability{{Type: &spec.ControllerServiceCapability_Rpc{
		Rpc: &spec.ControllerServiceCapability_RPC{Type: spec.ControllerServiceCapability_RPC_CREATE_DELETE_VOLUME}}}}}, nil
}

const defaultSize = 1 << 30

// usable says why a volume cannot be as asked, or nothing. A disk is a block of one machine at a time.
func usable(capabilities []*spec.VolumeCapability) string {
	if len(capabilities) == 0 {
		return "no volume capabilities"
	}
	for _, c := range capabilities {
		if c.GetMount() == nil {
			return "only file system volumes are supported"
		}
		switch c.GetAccessMode().GetMode() {
		case spec.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
			spec.VolumeCapability_AccessMode_SINGLE_NODE_SINGLE_WRITER,
			spec.VolumeCapability_AccessMode_SINGLE_NODE_MULTI_WRITER:
		default:
			return "a virtax disk is one machine's at a time: ReadWriteOnce only"
		}
	}
	return ""
}

// CreateVolume makes the disk of a claim.
func (d *Driver) CreateVolume(ctx context.Context, r *spec.CreateVolumeRequest) (*spec.CreateVolumeResponse, error) {
	if r.GetName() == "" {
		return nil, status.Error(codes.InvalidArgument, "no name")
	}
	if why := usable(r.GetVolumeCapabilities()); why != "" {
		return nil, status.Error(codes.InvalidArgument, why)
	}
	size := r.GetCapacityRange().GetRequiredBytes()
	if size <= 0 {
		size = defaultSize
	}
	id, err := d.Volumes.CreateVolume(ctx, r.GetName(), uint64(size))
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &spec.CreateVolumeResponse{Volume: &spec.Volume{VolumeId: id, CapacityBytes: size}}, nil
}

// DeleteVolume removes the disk. It fails while a machine has it, and is asked again.
func (d *Driver) DeleteVolume(ctx context.Context, r *spec.DeleteVolumeRequest) (*spec.DeleteVolumeResponse, error) {
	if r.GetVolumeId() == "" {
		return nil, status.Error(codes.InvalidArgument, "no volume id")
	}
	if err := d.Volumes.DeleteVolume(ctx, r.GetVolumeId()); err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &spec.DeleteVolumeResponse{}, nil
}
