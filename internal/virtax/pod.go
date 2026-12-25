package virtax

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	cluster "github.com/AryanMashalkar/vx-karpenter/internal/pb/cluster"
	diskpb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/disk"
	fspb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/fs"
	insidepb "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/inside"
	cmachine "github.com/AryanMashalkar/vx-karpenter/internal/pb/control/machine"
	machine "github.com/AryanMashalkar/vx-karpenter/internal/pb/machine"
)

// PodOwner is the label on the machines and disks that are pods. It differs from Owner, so that the autoscaler
// never takes a pod's machine for a node.
const PodOwner = "vx-kubelet"

// ClusterUID is the label on pod machines and boot disks that holds the UID of the cluster's kube-system namespace.
// PodOwner holds the cluster's name, which two clusters may both have been given.
const ClusterUID = "cluster-uid"

// foreign says that what carries the labels was made by another cluster.
func (c *Client) foreign(labels map[string]string) bool {
	uid := labels[ClusterUID]
	return uid != "" && c.ClusterUID != "" && uid != c.ClusterUID
}

// Restart says what virtax does when a pod's program ends.
type Restart int

const (
	Never Restart = iota
	Always
	OnFailure
)

// Workload is one container to run as a machine of its own.
type Workload struct {
	Name, Image   string
	Command, Args []string
	Workdir       string
	Env           map[string]string
	CPUs          uint32
	Memory        uint64 // bytes
	Restart       Restart
	Network       string
	Labels        map[string]string
	Disks         []Mount
}

// Mount is a disk and where in the machine it is mounted.
type Mount struct{ Disk, At string }

// Wrapped says the workload's command is run by a shell that keeps its exit code: virtax does not report how a
// machine's program ended. It needs the command to be said and the image to have /bin/sh.
func (w Workload) Wrapped() bool { return w.Restart != Always && len(w.Command) > 0 }

const exitFile = "/tmp/.vx-exit"

// wrapper is the shell script that runs a command and keeps its exit code in exitFile. It hands SIGTERM, by which
// a machine is asked to stop, on to the command, and then ends as the command did.
func wrapper(restart Restart, exitFile string) string {
	// The command runs beside the shell, which would otherwise hold the signal back until the command ended. A wait
	// the signal cuts short is waited again.
	script := `mkdir -p /tmp; p=; stop=; trap 'stop=1; [ -n "$p" ] && kill -TERM $p 2>/dev/null' TERM
run() { "$@" & p=$!; [ -n "$stop" ] && kill -TERM $p; while :; do wait $p; c=$?; kill -0 $p 2>/dev/null || break; done; p=; }
`
	if restart == OnFailure {
		script += `while run "$@"; [ -z "$stop" ] && [ $c != 0 ]; do sleep 1; [ -n "$stop" ] && break; done
`
	} else {
		script += `run "$@"
`
	}
	// The machine stays up after the command, until the code has been read.
	return script + `sync; echo $c >` + exitFile + `; [ -n "$stop" ] && exit $c; exec sleep 2147483647`
}

// State is what virtax says of a pod's machine.
type State struct {
	Name   string
	Labels map[string]string
	// Ours is set for a machine labelled with this cluster's UID.
	Ours    bool
	Running bool
	// Asleep says the machine is hibernated, or is to be.
	Asleep bool
	// Ended is set once the program in the machine has ended and the machine has stopped.
	Ended    bool
	ExitCode int32
	Signal   string
	// NoCode says the machine stopped and virtax did not say how its program ended.
	NoCode  bool
	Waiting string
	Address string
}

// Run makes a machine that runs the workload from its image. It may be called again with the same name.
func (c *Client) Run(ctx context.Context, w Workload) error {
	if _, err := c.pod(ctx, w.Name); !errors.Is(err, ErrNotFound) {
		return err
	}
	labels := map[string]string{PodOwner: c.cluster}
	for k, v := range w.Labels {
		labels[k] = v
	}
	if c.ClusterUID != "" {
		labels[ClusterUID] = c.ClusterUID
	}
	disk, err := c.imageDisk(ctx, w, labels)
	if err != nil {
		return err
	}
	when := map[Restart]machine.WhenItEnds{
		Never:     machine.WhenItEnds_WHEN_IT_ENDS_STOP,
		Always:    machine.WhenItEnds_WHEN_IT_ENDS_RESTART,
		OnFailure: machine.WhenItEnds_WHEN_IT_ENDS_RESTART_ON_FAILURE,
	}[w.Restart]
	run := &machine.Run{Command: w.Command, Args: w.Args, WhenItEnds: &when}
	if w.Wrapped() {
		run.Command, run.Args = []string{"/bin/sh", "-c", wrapper(w.Restart, exitFile), "vx"}, append(slices.Clone(w.Command), w.Args...)
		when = machine.WhenItEnds_WHEN_IT_ENDS_STOP
	}
	if w.Workdir != "" {
		run.Workdir = &w.Workdir
	}
	env := map[string]*machine.EnvValue{}
	for k, v := range w.Env {
		env[k] = &machine.EnvValue{EnvValue: &machine.EnvValue_Value{Value: v}}
	}
	devices := []*machine.Device{netDevice(w.Network)}
	for i, m := range w.Disks {
		devices = append(devices, &machine.Device{Kind: &machine.Device_Block{Block: &machine.BlockDevice{
			Name: fmt.Sprintf("vol%d", i), Disk: m.Disk, MountAt: &m.At,
		}}})
	}
	_, err = c.machines.Create(ctx, &cmachine.CreateRequest{
		Start: &machine.Start{From: &machine.Start_Oci{Oci: &machine.FromOci{
			Disk:   disk,
			Size:   &machine.Size{Cpus: w.CPUs, Memory: w.Memory},
			Inside: &machine.Inside{Run: run, Environment: &machine.Environment{Env: env}},
		}}},
		Described: &machine.Described{Name: &w.Name, Labels: &machine.Labels{Labels: labels}},
		Devices:   devices,
	})
	if err != nil {
		return fmt.Errorf("creating machine %s: %w", w.Name, err)
	}
	return nil
}

// imageDisk returns a ready disk made of the workload's image.
func (c *Client) imageDisk(ctx context.Context, w Workload, labels map[string]string) (string, error) {
	name := w.Name + "-boot"
	list, err := c.disks.List(ctx, &diskpb.ListRequest{Matching: &machine.Matching{Name: &name, Labels: map[string]string{PodOwner: c.cluster}}})
	if err != nil {
		return "", fmt.Errorf("listing disks: %w", err)
	}
	var id string
	for _, d := range list.GetDisks() {
		switch {
		case c.foreign(d.GetLabels()):
			continue
		case d.GetLabels()[forkedFrom] != "":
			// Left by a restore that was cut short: it is not the image.
			if err := c.DeleteVolume(ctx, d.GetId()); err != nil {
				return "", err
			}
			continue
		}
		id = d.GetId()
		break
	}
	if id == "" {
		d, err := c.disks.FromImage(ctx, &diskpb.FromImageRequest{Image: w.Image, Described: &machine.Described{Name: &name, Labels: &machine.Labels{Labels: labels}}})
		if err != nil {
			return "", fmt.Errorf("disk from %s: %w", w.Image, err)
		}
		id = d.GetId()
	}
	return id, c.ready(ctx, id)
}

// ready waits for the disk. virtax answers also for one it could not make: that one is removed, so that the next
// try makes it anew.
func (c *Client) ready(ctx context.Context, id string) error {
	d, err := c.disks.Ready(ctx, &diskpb.ReadyRequest{Disk: id})
	if err != nil {
		return fmt.Errorf("waiting for disk %s: %w", id, err)
	}
	if d.Failed != nil {
		if err := c.DeleteVolume(ctx, id); err != nil {
			return fmt.Errorf("disk %s failed (%s): %w", id, d.GetFailed(), err)
		}
		return fmt.Errorf("disk %s could not be made: %s", id, d.GetFailed())
	}
	if !d.GetReady() {
		return fmt.Errorf("disk %s is not ready", id)
	}
	return nil
}

// pod finds the machine of the pod of that name.
func (c *Client) pod(ctx context.Context, name string) (string, error) {
	m, err := c.podListed(ctx, name)
	return m.id, err
}

func (c *Client) podListed(ctx context.Context, name string) (listed, error) {
	found, err := c.list(ctx, &machine.Matching{Name: &name, Labels: map[string]string{PodOwner: c.cluster}})
	if err != nil {
		return listed{}, err
	}
	for _, m := range found {
		if m.Name == name && !c.foreign(m.Labels) {
			return m, nil
		}
	}
	return listed{}, ErrNotFound
}

// States gives every pod machine of the cluster.
func (c *Client) States(ctx context.Context) ([]State, error) {
	answer, err := c.machines.List(ctx, &cmachine.ListRequest{Matching: &machine.Matching{Labels: map[string]string{PodOwner: c.cluster}}})
	if err != nil {
		return nil, fmt.Errorf("listing machines: %w", err)
	}
	var out []State
	for _, p := range answer.GetMachines() {
		if c.foreign(p.GetLabels()) {
			continue
		}
		s := State{Name: p.GetName(), Labels: p.GetLabels(), Ours: p.GetLabels()[ClusterUID] == c.ClusterUID, Waiting: p.GetWaiting(), Running: p.GetPhase() == machine.Phase_PHASE_RUNNING,
			Asleep: p.GetWanted() == machine.Phase_PHASE_HIBERNATED || (p.GetPhase() == machine.Phase_PHASE_HIBERNATED && p.GetWanted() != machine.Phase_PHASE_STOPPED)}
		if !s.Running {
			switch e := p.GetEnded().(type) {
			case *cluster.Placed_Code:
				s.Ended, s.ExitCode = true, e.Code
			case *cluster.Placed_Signal:
				s.Ended, s.Signal = true, e.Signal
			default:
				if p.GetWanted() == machine.Phase_PHASE_STOPPED {
					s.Ended, s.NoCode = true, true
				}
			}
		}
		for _, d := range p.GetShape().GetDevices() {
			if a := d.GetNet().GetAddress(); a != "" {
				s.Address, _, _ = strings.Cut(a, "/")
			}
		}
		out = append(out, s)
	}
	return out, nil
}

// Owned gives every pod machine and boot disk of the cluster by the machine's name, with the uid of its pod. Only
// what is labelled with this cluster's UID: what is not, another cluster of the same name may have made.
func (c *Client) Owned(ctx context.Context) (map[string]string, error) {
	labels := map[string]string{PodOwner: c.cluster}
	machines, err := c.list(ctx, &machine.Matching{Labels: labels})
	if err != nil {
		return nil, err
	}
	disks, err := c.disks.List(ctx, &diskpb.ListRequest{Matching: &machine.Matching{Labels: labels}})
	if err != nil {
		return nil, fmt.Errorf("listing disks: %w", err)
	}
	out := map[string]string{}
	for _, d := range disks.GetDisks() {
		if name, boot := strings.CutSuffix(d.GetName(), "-boot"); boot && d.GetLabels()[ClusterUID] == c.ClusterUID {
			out[name] = d.GetLabels()["uid"]
		}
	}
	for _, m := range machines {
		if m.Labels[ClusterUID] == c.ClusterUID {
			out[m.Name] = m.Labels["uid"]
		}
	}
	return out, nil
}

// Delete removes a pod's machine and disk, asking the machine to stop first and giving it grace to do so, or
// virtax's 10 seconds when that is 0. ErrNotFound once nothing is left.
func (c *Client) Delete(ctx context.Context, name string, grace time.Duration) error {
	return c.remove(ctx, PodOwner, name, false, grace)
}

// Logs reads what the machine's program has written.
func (c *Client) Logs(ctx context.Context, name string, follow bool, tail int) (io.ReadCloser, error) {
	id, err := c.pod(ctx, name)
	if err != nil {
		return nil, err
	}
	request := &insidepb.LogsRequest{Machine: id}
	if follow {
		request.Follow = &follow
	}
	if tail > 0 {
		n := uint32(tail)
		request.Tail = &n
	}
	ctx, cancel := context.WithCancel(ctx)
	lines, err := c.inside.Logs(ctx, request)
	if err != nil {
		cancel()
		return nil, err
	}
	r, w := io.Pipe()
	go func() {
		defer cancel()
		for {
			line, err := lines.Recv()
			if err != nil {
				w.CloseWithError(err) // io.EOF ends the reader cleanly
				return
			}
			if _, err := io.WriteString(w, line.GetLine()+"\n"); err != nil {
				return
			}
		}
	}()
	return r, nil
}

// Exit reads the exit code a wrapped command has left, once it has one.
func (c *Client) Exit(ctx context.Context, name string) (int32, bool, error) {
	id, err := c.pod(ctx, name)
	if err != nil {
		return 0, false, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := c.files.Read(ctx, &fspb.ReadRequest{Machine: id, Path: []byte(exitFile)})
	if err != nil {
		return 0, false, err
	}
	var content []byte
	for {
		r, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if code := status.Code(err); code == codes.NotFound || code == codes.FailedPrecondition {
			return 0, false, nil
		}
		if err != nil {
			return 0, false, fmt.Errorf("reading the exit code of %s: %w", name, err)
		}
		content = append(content, r.GetBytes()...)
	}
	// The newline says the whole number is there.
	text, whole := strings.CutSuffix(string(content), "\n")
	if !whole {
		return 0, false, nil
	}
	code, err := strconv.ParseInt(text, 10, 32)
	if err != nil {
		return 0, false, fmt.Errorf("exit code of %s: %w", name, err)
	}
	return int32(code), true, nil
}

// VolumeOwner is the label on the disks that are volumes.
const VolumeOwner = "vx-csi"

// CreateVolume makes an empty disk of that name and size, or finds the one already made. virtax gives an empty
// disk an ext4 file system.
func (c *Client) CreateVolume(ctx context.Context, name string, size uint64) (string, error) {
	labels := map[string]string{VolumeOwner: c.cluster}
	list, err := c.disks.List(ctx, &diskpb.ListRequest{Matching: &machine.Matching{Name: &name, Labels: labels}})
	if err != nil {
		return "", fmt.Errorf("listing disks: %w", err)
	}
	var id string
	if len(list.GetDisks()) > 0 {
		id = list.GetDisks()[0].GetId()
	} else {
		d, err := c.disks.Create(ctx, &diskpb.CreateRequest{Size: size, Described: &machine.Described{Name: &name, Labels: &machine.Labels{Labels: labels}}})
		if err != nil {
			return "", fmt.Errorf("creating disk %s: %w", name, err)
		}
		id = d.GetId()
	}
	if err := c.ready(ctx, id); err != nil {
		return "", err
	}
	return id, nil
}

// DeleteVolume removes the disk. A disk that is not there is removed.
func (c *Client) DeleteVolume(ctx context.Context, id string) error {
	if _, err := c.disks.Remove(ctx, &diskpb.RemoveRequest{Disk: id}); err != nil && status.Code(err) != codes.NotFound {
		return fmt.Errorf("removing disk %s: %w", id, err)
	}
	return nil
}

// Discard removes a pod's machine and disk at once, for a program that has ended and synced.
func (c *Client) Discard(ctx context.Context, name string) error {
	return c.remove(ctx, PodOwner, name, true, 0)
}
