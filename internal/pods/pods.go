// Package pods is a virtual kubelet: every pod given to its node runs as a virtax machine of its own.
package pods

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/virtual-kubelet/virtual-kubelet/errdefs"
	"github.com/virtual-kubelet/virtual-kubelet/node/api"
	"github.com/virtual-kubelet/virtual-kubelet/node/nodeutil"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	utilexec "k8s.io/client-go/util/exec"
	statsv1alpha1 "k8s.io/kubelet/pkg/apis/stats/v1alpha1"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
)

// Machines is what the provider needs of virtax.
type Machines interface {
	Run(context.Context, virtax.Workload) error
	States(context.Context) ([]virtax.State, error)
	Delete(ctx context.Context, name string) error
	// Discard removes the machine without asking it to stop first.
	Discard(ctx context.Context, name string) error
	Exit(ctx context.Context, name string) (code int32, done bool, err error)
	Logs(ctx context.Context, name string, follow bool, tail int) (io.ReadCloser, error)
	Exec(ctx context.Context, name string, command virtax.Command) (int, error)
}

// Labels on a pod's machine, from which the pod is known again after a restart.
const (
	namespaceLabel = "namespace"
	podLabel       = "pod"
	uidLabel       = "uid"
)

const defaultMemory, leastMemory = 256 << 20, 128 << 20

// Claims finds the virtax disk behind a volume claim.
type Claims interface {
	Disk(ctx context.Context, namespace, claim string) (string, error)
}

// Provider runs the pods of one virtual node.
type Provider struct {
	machines Machines
	network  string
	claims   Claims

	// Join, if set, makes the cluster's Services reachable from a pod's machine. It is tried again until it works.
	Join  func(ctx context.Context, machine, namespace string) error
	Retry time.Duration

	mu     sync.Mutex
	pods   map[string]*corev1.Pod // by namespace/name
	logs   map[string]string      // of finished pods, whose machines are gone
	notify func(*corev1.Pod)
}

// New gives a provider whose pod machines join the network.
func New(machines Machines, network string, claims Claims) *Provider {
	return &Provider{Retry: time.Second, machines: machines, network: network, claims: claims, pods: map[string]*corev1.Pod{}, logs: map[string]string{}, notify: func(*corev1.Pod) {}}
}

// MachineName is what the machine of a pod is called.
func MachineName(pod *corev1.Pod) string {
	name := pod.Namespace + "-" + pod.Name
	if len(name) > 40 {
		name = strings.TrimRight(name[:40], "-.")
	}
	uid := string(pod.UID)
	return name + "-" + uid[:min(8, len(uid))]
}

func key(namespace, name string) string { return namespace + "/" + name }

// unsupported says why a pod cannot be a machine, or nothing.
func unsupported(pod *corev1.Pod) string {
	if len(pod.Spec.Containers) != 1 || len(pod.Spec.InitContainers) != 0 {
		return "a pod here is one machine: it has one container and no init containers"
	}
	for _, v := range pod.Spec.Volumes {
		// The service account token every pod is given is left out.
		if v.Projected == nil && v.PersistentVolumeClaim == nil {
			return "volume " + v.Name + ": only volume claims are supported"
		}
	}
	mounted := map[string]bool{}
	for _, m := range pod.Spec.Containers[0].VolumeMounts {
		if claimOf(pod, m.Name) == "" {
			continue
		}
		if m.SubPath != "" || m.SubPathExpr != "" || m.ReadOnly || mounted[m.Name] {
			return "volume " + m.Name + ": a volume is mounted once, whole and writable"
		}
		mounted[m.Name] = true
	}
	return ""
}

func workload(pod *corev1.Pod, network string) virtax.Workload {
	c := pod.Spec.Containers[0]
	amount := func(name corev1.ResourceName) resource.Quantity {
		if q, ok := c.Resources.Limits[name]; ok {
			return q
		}
		return c.Resources.Requests[name]
	}
	cpu, memory := amount(corev1.ResourceCPU), amount(corev1.ResourceMemory)
	bytes := uint64(defaultMemory)
	if !memory.IsZero() {
		bytes = max(uint64(memory.Value()), leastMemory)
	}
	env := map[string]string{}
	for _, e := range c.Env {
		env[e.Name] = e.Value
	}
	restart := virtax.Always
	switch pod.Spec.RestartPolicy {
	case corev1.RestartPolicyNever:
		restart = virtax.Never
	case corev1.RestartPolicyOnFailure:
		restart = virtax.OnFailure
	}
	return virtax.Workload{
		Name: MachineName(pod), Image: c.Image, Command: c.Command, Args: c.Args, Workdir: c.WorkingDir, Env: env,
		CPUs: uint32(max(1, (cpu.MilliValue()+999)/1000)), Memory: bytes, Restart: restart, Network: network,
		Labels: map[string]string{namespaceLabel: pod.Namespace, podLabel: pod.Name, uidLabel: string(pod.UID)},
	}
}

// claimOf gives the volume claim behind the pod's volume of that name, or nothing.
func claimOf(pod *corev1.Pod, volume string) string {
	for _, v := range pod.Spec.Volumes {
		if v.Name == volume && v.PersistentVolumeClaim != nil {
			return v.PersistentVolumeClaim.ClaimName
		}
	}
	return ""
}

// CreatePod runs the pod's container as a machine.
func (p *Provider) CreatePod(ctx context.Context, pod *corev1.Pod) error {
	pod = pod.DeepCopy()
	if why := unsupported(pod); why != "" {
		pod.Status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Unsupported", Message: why}
		p.tell(pod)
		return nil
	}
	w := workload(pod, p.network)
	for _, m := range pod.Spec.Containers[0].VolumeMounts {
		claim := claimOf(pod, m.Name)
		if claim == "" {
			continue
		}
		disk, err := p.claims.Disk(ctx, pod.Namespace, claim)
		if err != nil {
			return err
		}
		w.Disks = append(w.Disks, virtax.Mount{Disk: disk, At: m.MountPath})
	}
	if err := p.machines.Run(ctx, w); err != nil {
		return err
	}
	pod.Status = status(pod, virtax.State{})
	p.mu.Lock()
	p.pods[key(pod.Namespace, pod.Name)] = pod
	p.mu.Unlock()
	p.tell(pod)
	if p.Join != nil {
		go p.join(key(pod.Namespace, pod.Name), MachineName(pod), pod.Namespace)
	}
	return nil
}

// join keeps trying for as long as the pod is there, up to two minutes: its machine takes a moment to come up.
func (p *Provider) join(k, machine, namespace string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for {
		p.mu.Lock()
		pod, there := p.pods[k]
		wanted := there && MachineName(pod) == machine && !finished(pod)
		p.mu.Unlock()
		if !wanted {
			return
		}
		err := p.Join(ctx, machine, namespace)
		if err == nil {
			return
		}
		select {
		case <-ctx.Done():
			log.Printf("pod %s has no way to the cluster's Services: %v", k, err)
			return
		case <-time.After(p.Retry):
		}
	}
}

// UpdatePod does nothing: a pod's machine is not changed once it is made.
func (p *Provider) UpdatePod(context.Context, *corev1.Pod) error { return nil }

// DeletePod removes the pod's machine.
func (p *Provider) DeletePod(ctx context.Context, pod *corev1.Pod) error {
	if err := p.machines.Delete(ctx, MachineName(pod)); err != nil && !errors.Is(err, virtax.ErrNotFound) {
		return err
	}
	p.mu.Lock()
	k := key(pod.Namespace, pod.Name)
	if known, ok := p.pods[k]; ok {
		pod = known
	}
	delete(p.pods, k)
	delete(p.logs, k)
	p.mu.Unlock()
	pod = pod.DeepCopy()
	if !finished(pod) {
		pod.Status.Phase = corev1.PodFailed
		pod.Status.ContainerStatuses = nil
		for _, c := range pod.Spec.Containers {
			pod.Status.ContainerStatuses = append(pod.Status.ContainerStatuses, corev1.ContainerStatus{Name: c.Name, Image: c.Image,
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Deleted"}}})
		}
	}
	p.tell(pod)
	return nil
}

func finished(pod *corev1.Pod) bool {
	return pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
}

func (p *Provider) tell(pod *corev1.Pod) {
	p.mu.Lock()
	notify := p.notify
	p.mu.Unlock()
	notify(pod.DeepCopy())
}

// NotifyPods keeps the function that is told of status changes.
func (p *Provider) NotifyPods(_ context.Context, f func(*corev1.Pod)) {
	p.mu.Lock()
	p.notify = f
	p.mu.Unlock()
}

// GetPod gives the pod of that name.
func (p *Provider) GetPod(_ context.Context, namespace, name string) (*corev1.Pod, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if pod, ok := p.pods[key(namespace, name)]; ok {
		return pod.DeepCopy(), nil
	}
	return nil, errdefs.NotFoundf("no pod %s/%s", namespace, name)
}

// GetPodStatus gives the status of the pod of that name.
func (p *Provider) GetPodStatus(ctx context.Context, namespace, name string) (*corev1.PodStatus, error) {
	pod, err := p.GetPod(ctx, namespace, name)
	if err != nil {
		return nil, err
	}
	return &pod.Status, nil
}

// GetPods gives the known pods, and those of machines that an earlier run made.
func (p *Provider) GetPods(ctx context.Context) ([]*corev1.Pod, error) {
	states, err := p.machines.States(ctx)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []*corev1.Pod
	for _, pod := range p.pods {
		out = append(out, pod.DeepCopy())
	}
	for _, s := range states {
		namespace, name := s.Labels[namespaceLabel], s.Labels[podLabel]
		if _, known := p.pods[key(namespace, name)]; known || name == "" {
			continue
		}
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: types.UID(s.Labels[uidLabel])}}
		pod.Status = status(pod, s)
		out = append(out, pod)
	}
	return out, nil
}

// Sync reads the machines and tells of every pod whose status changed.
func (p *Provider) Sync(ctx context.Context) error {
	states, err := p.machines.States(ctx)
	if err != nil {
		return err
	}
	by := map[string]virtax.State{}
	for _, s := range states {
		by[s.Name] = s
	}
	var live []*corev1.Pod
	p.mu.Lock()
	for _, pod := range p.pods {
		if !finished(pod) {
			live = append(live, pod.DeepCopy())
		}
	}
	p.mu.Unlock()
	var failures []error
	for _, pod := range live {
		s, ok := by[MachineName(pod)]
		if !ok {
			continue
		}
		if err := p.update(ctx, pod, s); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// update gives the pod the status of its machine. A job that is done also has its logs kept and its machine freed.
func (p *Provider) update(ctx context.Context, pod *corev1.Pod, s virtax.State) error {
	name, k := MachineName(pod), key(pod.Namespace, pod.Name)
	var log []byte
	done := false
	if s.Running && workload(pod, p.network).Wrapped() {
		code, exited, err := p.machines.Exit(ctx, name)
		if err != nil {
			return err
		}
		if exited {
			r, err := p.machines.Logs(ctx, name, false, 0)
			if err != nil {
				return err
			}
			log, err = io.ReadAll(r)
			r.Close()
			if err != nil {
				return err
			}
			if err := p.machines.Discard(ctx, name); err != nil && !errors.Is(err, virtax.ErrNotFound) {
				return err
			}
			s, done = virtax.State{Ended: true, ExitCode: code, Address: s.Address}, true
		}
	}
	now := status(pod, s)
	if equality.Semantic.DeepEqual(now, pod.Status) {
		return nil
	}
	pod.Status = now
	p.mu.Lock()
	if _, still := p.pods[k]; !still { // deleted meanwhile
		p.mu.Unlock()
		return nil
	}
	p.pods[k] = pod.DeepCopy()
	if done {
		p.logs[k] = string(log)
	}
	p.mu.Unlock()
	p.tell(pod)
	return nil
}

// status is the pod's status with its machine as s. Times already set are kept.
func status(pod *corev1.Pod, s virtax.State) corev1.PodStatus {
	out := corev1.PodStatus{Phase: corev1.PodPending, PodIP: s.Address, StartTime: pod.Status.StartTime}
	if out.StartTime == nil {
		out.StartTime = new(metav1.Now())
	}
	if s.Address != "" {
		out.PodIPs = []corev1.PodIP{{IP: s.Address}}
	}
	container := corev1.ContainerStatus{}
	if len(pod.Spec.Containers) > 0 {
		container.Name, container.Image = pod.Spec.Containers[0].Name, pod.Spec.Containers[0].Image
	}
	var before corev1.ContainerState
	if len(pod.Status.ContainerStatuses) > 0 {
		before = pod.Status.ContainerStatuses[0].State
	}
	switch {
	case s.Running:
		out.Phase, container.Ready, container.Started = corev1.PodRunning, true, new(true)
		if container.State.Running = before.Running; container.State.Running == nil {
			container.State.Running = &corev1.ContainerStateRunning{StartedAt: metav1.Now()}
		}
	case s.Ended:
		out.Phase = corev1.PodSucceeded
		reason := "Completed"
		if s.ExitCode != 0 || s.Signal != "" {
			out.Phase, reason = corev1.PodFailed, "Error"
		}
		if s.NoCode {
			out.Phase, reason = corev1.PodFailed, "ExitCodeUnknown"
			s.ExitCode, s.Signal = 255, "virtax does not report how a machine's program ended"
		}
		if container.State.Terminated = before.Terminated; container.State.Terminated == nil {
			container.State.Terminated = &corev1.ContainerStateTerminated{ExitCode: s.ExitCode, Reason: reason, Message: s.Signal, FinishedAt: metav1.Now()}
		}
	default:
		container.State.Waiting = &corev1.ContainerStateWaiting{Reason: "ContainerCreating", Message: s.Waiting}
	}
	out.ContainerStatuses = []corev1.ContainerStatus{container}
	ready := corev1.ConditionFalse
	if container.Ready {
		ready = corev1.ConditionTrue
	}
	for _, t := range []corev1.PodConditionType{corev1.PodScheduled, corev1.PodInitialized, corev1.ContainersReady, corev1.PodReady} {
		c := corev1.PodCondition{Type: t, Status: ready}
		if t == corev1.PodScheduled || t == corev1.PodInitialized {
			c.Status = corev1.ConditionTrue
		}
		out.Conditions = append(out.Conditions, c)
	}
	return out
}

// GetContainerLogs reads what the pod's program has written.
func (p *Provider) GetContainerLogs(ctx context.Context, namespace, name, _ string, opts api.ContainerLogOpts) (io.ReadCloser, error) {
	pod, err := p.GetPod(ctx, namespace, name)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	kept, ok := p.logs[key(namespace, name)]
	p.mu.Unlock()
	if ok {
		return io.NopCloser(strings.NewReader(kept)), nil
	}
	return p.machines.Logs(ctx, MachineName(pod), opts.Follow, opts.Tail)
}

var errNotBuilt = errdefs.InvalidInput("not supported for pods that are virtax machines yet")

// RunInContainer runs a command in the pod's machine, as kubectl exec asks.
func (p *Provider) RunInContainer(ctx context.Context, namespace, name, _ string, args []string, attach api.AttachIO) error {
	pod, err := p.GetPod(ctx, namespace, name)
	if err != nil {
		return err
	}
	command := virtax.Command{Args: args, TTY: attach.TTY(), Stdin: attach.Stdin(), Stdout: io.Discard, Stderr: io.Discard}
	if out := attach.Stdout(); out != nil {
		command.Stdout = out
		defer out.Close()
	}
	if errs := attach.Stderr(); errs != nil {
		command.Stderr = errs
		defer errs.Close()
	}
	if sizes := attach.Resize(); sizes != nil {
		resize := make(chan virtax.Size)
		done := make(chan struct{})
		defer close(done)
		go func() {
			for {
				select {
				case <-done:
					return
				case s, ok := <-sizes:
					if !ok {
						return
					}
					select {
					case resize <- virtax.Size{Columns: uint32(s.Width), Rows: uint32(s.Height)}:
					case <-done:
						return
					}
				}
			}
		}()
		command.Resize = resize
	}
	code, err := p.machines.Exec(ctx, MachineName(pod), command)
	if err != nil {
		return err
	}
	if code != 0 {
		return utilexec.CodeExitError{Err: fmt.Errorf("command terminated with exit code %d", code), Code: code}
	}
	return nil
}

// AttachToContainer is not built yet.
func (p *Provider) AttachToContainer(context.Context, string, string, string, api.AttachIO) error {
	return errNotBuilt
}

// GetStatsSummary is not built yet.
func (p *Provider) GetStatsSummary(context.Context) (*statsv1alpha1.Summary, error) {
	return nil, errNotBuilt
}

// GetMetricsResource is not built yet.
func (p *Provider) GetMetricsResource(context.Context) ([]*dto.MetricFamily, error) {
	return nil, errNotBuilt
}

// PortForward is not built yet.
func (p *Provider) PortForward(context.Context, string, string, int32, io.ReadWriteCloser) error {
	return errNotBuilt
}

var _ nodeutil.Provider = (*Provider)(nil)
