// Package pods is a virtual kubelet: every pod given to its node runs as a virtax machine of its own.
package pods

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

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
	// Delete asks the machine to stop, giving it grace to do so, and removes it; no grace leaves that to virtax.
	Delete(ctx context.Context, name string, grace time.Duration) error
	// Owned gives every machine and boot disk there is for pods, by machine name, with the pod's uid.
	Owned(context.Context) (map[string]string, error)
	// Discard removes the machine without asking it to stop first.
	Discard(ctx context.Context, name string) error
	Exit(ctx context.Context, name string) (code int32, done bool, err error)
	Logs(ctx context.Context, name string, follow bool, tail int) (io.ReadCloser, error)
	Exec(ctx context.Context, name string, command virtax.Command) (int, error)
	// Dial connects to a TCP port of the machine at its address.
	Dial(ctx context.Context, name, address string, port uint32) (net.Conn, error)
}

// Labels on a pod's machine, from which the pod is known again after a restart.
const (
	namespaceLabel = "namespace"
	podLabel       = "pod"
	uidLabel       = "uid"
)

const defaultMemory, leastMemory = 256 << 20, 128 << 20

// A machine that has not been seen for this long is gone.
const lostAfter = time.Minute

// Claims finds the virtax disk behind a volume claim.
type Claims interface {
	Disk(ctx context.Context, namespace, claim string) (string, error)
}

// Provider runs the pods of one virtual node.
type Provider struct {
	machines Machines
	network  string
	claims   Claims

	// Join, if set, makes the cluster's Services reachable from a pod's machine. It is tried until it works, and
	// again from time to time, so it must do no harm where it has worked already.
	Join    func(ctx context.Context, machine, namespace string) error
	Retry   time.Duration // the first wait before a failed step is tried again
	Recheck time.Duration // how often a joined machine is looked at again
	Timeout time.Duration // of each call to virtax that Sync makes
	// Forking, if set, forks the pods that ask for it.
	Forking *Forking
	// Sleeping, if set, hibernates the idle pods that ask for it; see sleep.go.
	Sleeping *Sleeping
	// LostAfter is how long a pod's machine must be missing before the pod is failed.
	LostAfter time.Duration

	now    func() time.Time
	second time.Duration // the unit of probes' times

	telling  sync.Mutex // held while virtual-kubelet is told, before mu
	mu       sync.Mutex
	pods     map[string]*corev1.Pod  // by namespace/name
	starting map[string]*start       // of pods whose machine is not made yet, by namespace/name
	logs     map[string]string       // of finished pods, whose machines are gone
	discard  map[string]bool         // machines of finished pods, by name, still to be removed
	missing  map[types.UID]time.Time // since when a pod's machine has not been found
	made     map[string]uint64       // which machine a pod has, by namespace/name: a new one, a new number
	makes    uint64
	leftover map[string]bool // machines of finished pods, by name, for Collect to remove
	notify   func(*corev1.Pod)

	// Of forking; see fork.go.
	original  func(*corev1.Pod)    // for tests: what the API server has
	capturing map[virtax.Fork]bool // templates being captured
	tried     map[types.UID]bool   // pods whose capture was seen to
	refused   map[types.UID]bool   // pods told why they are not forked
	copies    map[types.UID]string // pods whose machine was restored, with the point
	busy      map[types.UID]bool   // pods whose machine is being captured
	copyReady map[uint64]bool      // restored machines, by number: whether each has been Ready
	afterFork map[uint64]string    // restored machines, by number, whose after-fork command has not passed yet
	hookSaid  map[uint64]bool      // restored machines told that their after-fork command failed

	ticks map[types.UID]uint64 // each pod's CPU counter when it was first read; see stats.go

	// Of sleeping.
	naps      map[types.UID]nap
	seen      map[types.UID]time.Time // when a pod was last busy
	execs     map[types.UID]int       // commands running in a pod
	deleting  map[types.UID]bool      // pods being deleted, which are not put to sleep
	unwatched time.Time               // since when traffic is not all watched
}

// start is the trying, again and again, to make one pod's machine.
type start struct {
	uid  types.UID
	stop context.CancelFunc
	done chan struct{}
}

// New gives a provider whose pod machines join the network.
func New(machines Machines, network string, claims Claims) *Provider {
	return &Provider{Retry: time.Second, Recheck: 30 * time.Second, Timeout: 30 * time.Second,
		machines: machines, network: network, claims: claims, notify: func(*corev1.Pod) {},
		pods: map[string]*corev1.Pod{}, starting: map[string]*start{}, logs: map[string]string{},
		discard: map[string]bool{}, missing: map[types.UID]time.Time{}, made: map[string]uint64{}, leftover: map[string]bool{},
		capturing: map[virtax.Fork]bool{}, tried: map[types.UID]bool{}, refused: map[types.UID]bool{}, copies: map[types.UID]string{},
		busy: map[types.UID]bool{}, naps: map[types.UID]nap{}, seen: map[types.UID]time.Time{}, execs: map[types.UID]int{},
		deleting: map[types.UID]bool{}, ticks: map[types.UID]uint64{}, copyReady: map[uint64]bool{},
		afterFork: map[uint64]string{}, hookSaid: map[uint64]bool{},
		LostAfter: lostAfter, now: time.Now, second: time.Second}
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
		if v.PersistentVolumeClaim == nil && !defaultToken(v) {
			return "volume " + v.Name + ": only volume claims are supported"
		}
	}
	if why := badProbe(pod.Spec.Containers[0]); why != "" {
		return why
	}
	if why := badSecurity(pod); why != "" {
		return why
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
	env, vars := map[string]string{}, map[string]string{}
	for _, e := range c.Env {
		env[e.Name] = e.Value
		// virtual-kubelet fills in what is taken from elsewhere before the pod gets here.
		if e.ValueFrom == nil {
			vars[e.Name] = e.Value
		}
	}
	restart := virtax.Always
	switch pod.Spec.RestartPolicy {
	case corev1.RestartPolicyNever:
		restart = virtax.Never
	case corev1.RestartPolicyOnFailure:
		restart = virtax.OnFailure
	}
	return virtax.Workload{
		Name: MachineName(pod), Image: c.Image, Command: expandAll(c.Command, vars), Args: expandAll(c.Args, vars), Workdir: c.WorkingDir, Env: env,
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

// CreatePod runs the pod's container as a machine. What goes wrong leaves the pod Pending and is tried again here:
// given an error, virtual-kubelet would call a pod that is never restarted Failed for good.
func (p *Provider) CreatePod(ctx context.Context, pod *corev1.Pod) error {
	pod = pod.DeepCopy()
	if why := unsupported(pod); why != "" {
		pod.Status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Unsupported", Message: why}
		p.tell(pod)
		return nil
	}
	k := key(pod.Namespace, pod.Name)
	err := p.run(ctx, pod)
	var waiting virtax.State
	if err != nil {
		log.Printf("pod %s: %v", k, err)
		waiting.Waiting = err.Error()
	}
	pod.Status = status(pod, waiting)
	p.mu.Lock()
	p.pods[k] = pod.DeepCopy()
	var s *start
	var again context.Context
	if err != nil {
		s, again = p.newStart(k, pod.UID)
	}
	p.mu.Unlock()
	p.tell(pod)
	if s != nil {
		go p.retry(again, s, k, pod, nil, 0)
	} else {
		p.started(k, pod)
	}
	return nil
}

// newStart notes that the pod's machine is being tried for. The lock is held.
func (p *Provider) newStart(k string, uid types.UID) (*start, context.Context) {
	s := &start{uid: uid, done: make(chan struct{})}
	ctx, stop := context.WithCancel(context.Background())
	s.stop = stop
	p.starting[k] = s
	return s, ctx
}

// run makes the pod's machine.
func (p *Provider) run(ctx context.Context, pod *corev1.Pod) error {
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
	return p.boot(ctx, pod, w)
}

// retry runs the pod until its machine is made or ctx says the pod is being deleted. before, if given, removes the
// machine that was there, and must have worked first. Nothing is tried for delay.
func (p *Provider) retry(ctx context.Context, s *start, k string, pod *corev1.Pod, before func(context.Context) error, delay time.Duration) {
	defer close(s.done)
	select {
	case <-ctx.Done():
		return
	case <-time.After(delay):
	}
	for wait := p.Retry; ; wait = min(2*wait, time.Minute) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		var err error
		if before != nil {
			one, cancel := context.WithTimeout(ctx, 2*time.Minute)
			if err = before(one); err == nil {
				before = nil
			}
			cancel()
		}
		if err == nil {
			err = p.run(ctx, pod)
		}
		if ctx.Err() != nil {
			return
		}
		var waiting virtax.State
		if err != nil {
			waiting.Waiting = err.Error()
		}
		now := status(pod, waiting)
		changed := !equality.Semantic.DeepEqual(now, pod.Status)
		pod.Status = now
		p.mu.Lock()
		p.pods[k] = pod.DeepCopy()
		if err == nil {
			delete(p.starting, k)
		}
		p.mu.Unlock()
		if changed {
			p.tell(pod)
		}
		if err == nil {
			p.started(k, pod)
			return
		}
	}
}

// halt ends the trying to start the pod of that key and uid, and waits until it has ended.
func (p *Provider) halt(k string, uid types.UID) {
	p.mu.Lock()
	s := p.starting[k]
	if s == nil || s.uid != uid {
		p.mu.Unlock()
		return
	}
	delete(p.starting, k)
	p.mu.Unlock()
	s.stop()
	<-s.done
}

// started looks after a pod's machine that is there: it is joined to the Services and probed.
func (p *Provider) started(k string, pod *corev1.Pod) {
	p.mu.Lock()
	p.makes++
	made := p.makes
	p.made[k] = made
	point, copied := p.copies[pod.UID]
	delete(p.copies, pod.UID)
	if copied {
		p.copyReady[made] = false
		if command := pod.Annotations[AfterForkAnnotation]; command != "" {
			p.afterFork[made] = command
		}
	}
	p.mu.Unlock()
	if copied {
		patience := p.Forking.Patience
		if probe := pod.Spec.Containers[0].ReadinessProbe; probe != nil {
			patience += time.Duration(probe.InitialDelaySeconds) * p.second
		}
		go p.watchCopy(k, made, point, patience)
	}
	if p.Join != nil {
		go p.join(k, made, MachineName(pod), pod.Namespace, copied)
	}
	if probe := pod.Spec.Containers[0].ReadinessProbe; probe != nil {
		go p.probe(k, made, probe, false)
	}
	if probe := pod.Spec.Containers[0].LivenessProbe; probe != nil {
		go p.probe(k, made, probe, true)
	}
}

// join keeps the pod's machine joined for as long as the pod is there: a machine takes a moment to come up, loses
// the agent when it is restarted, and the relay may move.
// A restored machine is looked at again soon: coming up, it writes /etc/resolv.conf over what the agent had written.
func (p *Provider) join(k string, made uint64, machine, namespace string, copied bool) {
	wait, said := p.Retry, ""
	for {
		p.mu.Lock()
		pod, there := p.pods[k]
		wanted := there && p.made[k] == made && MachineName(pod) == machine && !finished(pod)
		sleeping := there && p.naps[pod.UID] != 0
		p.mu.Unlock()
		if !wanted {
			return
		}
		// Nothing can be run in a hibernated machine; the agent sleeps with it.
		if sleeping {
			time.Sleep(p.Retry)
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		err := p.Join(ctx, machine, namespace)
		cancel()
		next := p.Recheck
		if err == nil {
			wait, said = p.Retry, ""
			if copied {
				next, copied = min(3*p.Retry, p.Recheck), false
			}
		} else {
			next, wait = wait, min(2*wait, p.Recheck)
			if err.Error() != said {
				said = err.Error()
				log.Printf("pod %s has no way to the cluster's Services yet: %v", k, err)
			}
		}
		time.Sleep(next)
	}
}

// UpdatePod does not change a pod's machine once it is made. It is also what is called for a pod made again under
// the name of one still known here, which needs a machine of its own.
func (p *Provider) UpdatePod(ctx context.Context, pod *corev1.Pod) error {
	k := key(pod.Namespace, pod.Name)
	p.mu.Lock()
	known, ok := p.pods[k]
	if ok && known.UID == pod.UID {
		// virtual-kubelet has filled in what the environment is taken from, which a restart needs.
		updated := pod.DeepCopy()
		updated.Status = known.Status
		p.pods[k] = updated
	}
	p.mu.Unlock()
	if !ok || known.UID == pod.UID {
		return nil
	}
	p.halt(k, known.UID)
	remove := p.remove(known)
	// Nothing is told of the earlier pod: virtual-kubelet knows it by the name, which is now this one's.
	err := remove(ctx)
	p.forget(known)
	if err == nil || unsupported(pod) != "" {
		// Collect removes what is left of an earlier pod that no one waits for.
		return p.CreatePod(ctx, pod)
	}
	// Given an error, virtual-kubelet would call a pod that is never restarted Failed for good.
	log.Printf("pod %s: removing the earlier pod of this name: %v", k, err)
	pod = pod.DeepCopy()
	pod.Status = status(pod, virtax.State{Waiting: err.Error()})
	p.mu.Lock()
	p.pods[k] = pod.DeepCopy()
	s, again := p.newStart(k, pod.UID)
	p.mu.Unlock()
	p.tell(pod)
	go p.retry(again, s, k, pod, remove, 0)
	return nil
}

// forget drops what is kept of the pod, unless its name is another pod's by now.
func (p *Provider) forget(pod *corev1.Pod) {
	k := key(pod.Namespace, pod.Name)
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.discard, MachineName(pod))
	delete(p.leftover, MachineName(pod))
	delete(p.missing, pod.UID)
	delete(p.tried, pod.UID)
	delete(p.refused, pod.UID)
	delete(p.copies, pod.UID)
	delete(p.busy, pod.UID)
	delete(p.naps, pod.UID)
	delete(p.seen, pod.UID)
	delete(p.execs, pod.UID)
	delete(p.deleting, pod.UID)
	if known, ok := p.pods[k]; ok && known.UID == pod.UID {
		delete(p.pods, k)
		delete(p.logs, k)
		delete(p.made, k)
	}
}

// DeletePod removes the pod's machine.
func (p *Provider) DeletePod(ctx context.Context, pod *corev1.Pod) error {
	k := key(pod.Namespace, pod.Name)
	// The pod as it is being deleted says how long it has; the one known here may not.
	grace := graceOf(pod)
	p.mu.Lock()
	if known, ok := p.pods[k]; ok && known.UID == pod.UID {
		pod = known
	}
	p.deleting[pod.UID] = true
	p.mu.Unlock()
	p.halt(k, pod.UID)
	if err := p.machines.Delete(ctx, MachineName(pod), grace); err != nil && !errors.Is(err, virtax.ErrNotFound) {
		return err
	}
	p.forget(pod)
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

// Collect removes the machines and boot disks that no pod accounts for: of pods deleted while this program was not
// running, replaced under the same name, or finished before it started. api gives the API server's pods, of every
// node; node is this one.
func (p *Provider) Collect(ctx context.Context, node string, api func(context.Context) ([]corev1.Pod, error)) error {
	// What there is comes first: whatever was made for a pod was made after the pod, so the later list has it.
	owned, err := p.machines.Owned(ctx)
	if err != nil {
		return err
	}
	var points []virtax.ForkPoint
	var failures []error
	if p.Forking != nil {
		// Should points not be listed, machines are still collected.
		if points, err = p.Forking.Points.ForkPoints(ctx); err != nil {
			failures = append(failures, err)
		}
	}
	if len(owned) == 0 && len(points) == 0 {
		return errors.Join(failures...)
	}
	pods, err := api(ctx)
	if err != nil {
		return fmt.Errorf("listing pods: %w", err)
	}
	there := map[string]*corev1.Pod{}
	for i := range pods {
		there[string(pods[i].UID)] = &pods[i]
	}
	known := map[string]*corev1.Pod{}
	p.mu.Lock()
	for _, pod := range p.pods {
		known[string(pod.UID)] = pod.DeepCopy()
	}
	leftover := maps.Clone(p.leftover)
	p.mu.Unlock()
	if p.Forking != nil {
		failures = append(failures, p.dropPoints(ctx, points, pods)...)
	}
	for name, uid := range owned {
		pod, mine := there[uid], known[uid]
		switch {
		case uid == "":
			continue
		case pod == nil && mine != nil:
			err = p.DeletePod(ctx, mine)
		// A finished pod that is known here has its own removal, or keeps its machine for its logs.
		case pod == nil, mine == nil && finished(pod) && pod.Spec.NodeName == node,
			leftover[name] && mine != nil && finished(mine):
			// Asked to stop first: its volumes may hold what is not yet written.
			var grace time.Duration
			if last := cmp.Or(mine, pod); last != nil {
				grace = graceOf(last)
			}
			if err = p.machines.Delete(ctx, name, grace); err == nil || errors.Is(err, virtax.ErrNotFound) {
				p.mu.Lock()
				delete(p.leftover, name)
				p.mu.Unlock()
			}
		default:
			continue
		}
		if err != nil && !errors.Is(err, virtax.ErrNotFound) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func finished(pod *corev1.Pod) bool {
	return pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
}

// tell gives virtual-kubelet the pod as it is now: of two that change a pod at once, neither's word may come last
// with what the other has changed since.
func (p *Provider) tell(pod *corev1.Pod) {
	p.telling.Lock()
	defer p.telling.Unlock()
	p.mu.Lock()
	notify := p.notify
	if known, ok := p.pods[key(pod.Namespace, pod.Name)]; ok && known.UID == pod.UID {
		pod = known
	}
	pod = pod.DeepCopy()
	p.mu.Unlock()
	notify(pod)
}

// NotifyPods keeps the function that is told of status changes.
func (p *Provider) NotifyPods(_ context.Context, f func(*corev1.Pod)) {
	p.mu.Lock()
	p.notify = f
	known := slices.Collect(maps.Values(p.pods))
	p.mu.Unlock()
	// Those taken up after a restart may have changed already, with no one to tell. Not at once: virtual-kubelet can
	// take word of a pod only once this has returned.
	go func() {
		for _, pod := range known {
			p.tell(pod)
		}
	}()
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
		if _, known := p.pods[key(namespace, name)]; known || name == "" || !s.Ours {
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
	// The pods come first: the machine of each was made before the list that should have it is asked for.
	var live []*corev1.Pod
	p.mu.Lock()
	for k, pod := range p.pods {
		if _, starting := p.starting[k]; !starting && !finished(pod) {
			live = append(live, pod.DeepCopy())
		}
	}
	p.mu.Unlock()
	listing, cancel := context.WithTimeout(ctx, p.Timeout)
	states, err := p.machines.States(listing)
	cancel()
	if err != nil {
		// What could not be looked for has not been missing.
		p.mu.Lock()
		clear(p.missing)
		p.mu.Unlock()
		return err
	}
	by := map[string]virtax.State{}
	for _, s := range states {
		by[s.Name] = s
	}
	var failures []error
	for _, pod := range live {
		s, ok := by[MachineName(pod)]
		p.mu.Lock()
		since, missed := p.missing[pod.UID]
		if ok {
			delete(p.missing, pod.UID)
		} else if !missed {
			p.missing[pod.UID] = p.now()
		}
		lost := !ok && missed && p.now().Sub(since) >= p.LostAfter
		p.mu.Unlock()
		if lost {
			p.lose(pod)
			continue
		}
		if !ok {
			continue
		}
		// A hibernated machine that is meant to be: its pod runs on, asleep.
		if s.Asleep && p.Sleeping != nil {
			p.mu.Lock()
			if p.naps[pod.UID] == 0 && sleepAfter(pod) > 0 {
				p.naps[pod.UID] = asleep
			}
			// One that was put to sleep and has lost its annotation since is being woken.
			s.Running = s.Running || p.naps[pod.UID] != 0
			p.mu.Unlock()
		}
		one, cancel := context.WithTimeout(ctx, p.Timeout)
		err := p.update(one, pod, s)
		cancel()
		if err != nil {
			failures = append(failures, err)
		}
	}
	p.mu.Lock()
	discard := slices.Collect(maps.Keys(p.discard))
	p.mu.Unlock()
	for _, name := range discard {
		one, cancel := context.WithTimeout(ctx, p.Timeout)
		err := p.machines.Discard(one, name)
		cancel()
		if err != nil && !errors.Is(err, virtax.ErrNotFound) {
			failures = append(failures, err)
			continue
		}
		p.mu.Lock()
		delete(p.discard, name)
		p.mu.Unlock()
	}
	return errors.Join(failures...)
}

// update gives the pod the status of its machine. A job that is done has its logs kept, and its machine is left to
// be removed: whether that works has no bearing on how the job ended.
func (p *Provider) update(ctx context.Context, pod *corev1.Pod, s virtax.State) error {
	name := MachineName(pod)
	var logs []byte
	done := false
	if s.Running && !s.Asleep && workload(pod, p.network).Wrapped() {
		code, exited, err := p.machines.Exit(ctx, name)
		if err != nil {
			return err
		}
		if exited {
			r, err := p.machines.Logs(ctx, name, false, 0)
			if err != nil {
				return err
			}
			logs, err = io.ReadAll(r)
			r.Close()
			if err != nil {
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
	if !p.keep(pod, func(k string) {
		if done {
			p.logs[k], p.discard[name] = string(logs), true
		}
	}) {
		return nil
	}
	p.tell(pod)
	return nil
}

// keep stores the pod, and calls also while the lock is held, unless it was deleted or replaced meanwhile.
func (p *Provider) keep(pod *corev1.Pod, also func(k string)) bool {
	k := key(pod.Namespace, pod.Name)
	p.mu.Lock()
	defer p.mu.Unlock()
	known, ok := p.pods[k]
	// What was read of a machine that is being replaced, or of a pod that has ended since, is dropped.
	if _, starting := p.starting[k]; !ok || known.UID != pod.UID || starting || restarts(known) != restarts(pod) || finished(known) {
		return false
	}
	// Whether it is ready is the readiness probe's to say, which may have spoken since pod was copied.
	if pod.Spec.Containers[0].ReadinessProbe != nil && !finished(pod) && len(known.Status.ContainerStatuses) > 0 &&
		len(pod.Status.ContainerStatuses) > 0 && pod.Status.ContainerStatuses[0].State.Running != nil &&
		known.Status.ContainerStatuses[0].State.Running != nil {
		setReady(&pod.Status, known.Status.ContainerStatuses[0].Ready)
	}
	p.pods[k] = pod.DeepCopy()
	also(k)
	return true
}

func restarts(pod *corev1.Pod) int32 {
	if len(pod.Status.ContainerStatuses) == 0 {
		return 0
	}
	return pod.Status.ContainerStatuses[0].RestartCount
}

// lose fails a pod whose machine is no more, so that what made the pod can make another.
func (p *Provider) lose(pod *corev1.Pod) {
	pod.Status = status(pod, virtax.State{Ended: true, ExitCode: 255})
	pod.Status.Reason, pod.Status.Message = "MachineLost", "the pod's machine is gone"
	// Nothing is removed: a machine that was only out of sight keeps what it holds until its pod is deleted.
	if p.keep(pod, func(string) { delete(p.missing, pod.UID) }) {
		p.tell(pod)
	}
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
	var previous corev1.ContainerStatus
	if len(pod.Status.ContainerStatuses) > 0 {
		previous = pod.Status.ContainerStatuses[0]
	}
	before := previous.State
	container.RestartCount, container.LastTerminationState = previous.RestartCount, previous.LastTerminationState
	switch {
	case s.Running:
		out.Phase, container.Ready, container.Started = corev1.PodRunning, true, new(true)
		if len(pod.Spec.Containers) > 0 && pod.Spec.Containers[0].ReadinessProbe != nil {
			// Not until the probe has passed, and then as it last said.
			container.Ready = before.Running != nil && previous.Ready
		}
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
		if container.RestartCount > 0 {
			out.Phase, container.State.Waiting.Reason = corev1.PodRunning, restartingReason
		}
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
	logs, err := p.machines.Logs(ctx, MachineName(pod), opts.Follow, opts.Tail)
	if errors.Is(err, virtax.ErrNotFound) && finished(pod) {
		return nil, errdefs.NotFound("the logs of this finished pod are gone, and so is its machine: vx-kubelet keeps them in memory only, and has been restarted since, or could not read them")
	}
	return logs, err
}

var errNotBuilt = errdefs.InvalidInput("not supported for pods that are virtax machines yet")

// RunInContainer runs a command in the pod's machine, as kubectl exec asks.
func (p *Provider) RunInContainer(ctx context.Context, namespace, name, _ string, args []string, attach api.AttachIO) error {
	pod, err := p.GetPod(ctx, namespace, name)
	if err != nil {
		return err
	}
	if p.Sleeping != nil {
		p.mu.Lock()
		p.execs[pod.UID]++
		p.mu.Unlock()
		defer func() {
			p.mu.Lock()
			p.execs[pod.UID]--
			p.seen[pod.UID] = p.now()
			p.mu.Unlock()
		}()
		if err := p.awake(ctx, pod); err != nil {
			return fmt.Errorf("waking the pod: %w", err)
		}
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

// PortForward is not built yet.
func (p *Provider) PortForward(context.Context, string, string, int32, io.ReadWriteCloser) error {
	return errNotBuilt
}

var _ nodeutil.Provider = (*Provider)(nil)
