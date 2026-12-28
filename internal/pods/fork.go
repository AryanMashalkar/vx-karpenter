package pods

// Forked pods. A replica annotated ForkAnnotation that becomes Ready has its machine's memory and disks captured as
// a virtax point, and later replicas of the same template are restored from it instead of booting.
//
// Whose memory a pod may be given is said by three things, all of which must be equal: its namespace, the UID of the
// ReplicaSet that controls it, and a hash of everything its machine is made from. They are labels on the point and on
// the machine that was captured, so a restart of this program forgets none of it.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"regexp"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
)

// ForkAnnotation on a pod, set to "true", asks for it to be forked.
const ForkAnnotation = "vx-karpenter.dev/fork"

// AfterForkAnnotation on a pod names a command, run with /bin/sh -c in each copy once its readiness probe passes and
// before it is Ready: a program that keeps random state of its own (a seeded PRNG, OpenSSL's generator) can reseed it
// there. Until the command exits 0 the copy is not Ready; one that is never Ready is made anew from its image. It is
// not run in the pod that was captured.
const AfterForkAnnotation = "vx-karpenter.dev/after-fork"

// A point that is still not ready after this long is taken to be stuck.
const captureLongest = 10 * time.Minute

// A pod is captured only this soon after its machine started: one that has run for longer has done work, and holds
// state, that its copies must not be given.
const captureWithin = 10 * time.Minute

// Points is what forking needs of virtax.
type Points interface {
	// ForkPoints gives every point this cluster has captured for forking.
	ForkPoints(context.Context) ([]virtax.ForkPoint, error)
	// MachineFork says what the pod machine may be captured as. A copy of a point, and a machine that was not made to
	// be captured, may not.
	MachineFork(ctx context.Context, name string) (virtax.Fork, bool, error)
	// CaptureFork captures the machine, and returns once the point is ready.
	CaptureFork(ctx context.Context, name string, of virtax.Fork) (string, error)
	// Restore makes the workload's machine from the point. It leaves nothing behind if it fails.
	Restore(ctx context.Context, w virtax.Workload, point string) error
	DropPoint(ctx context.Context, id string) error
}

// Forking is what a Provider needs to fork pods.
type Forking struct {
	Points Points
	// Original gives the pod as the API server has it: the one virtual-kubelet hands over no longer says where the
	// values of its environment come from.
	Original func(ctx context.Context, namespace, name string) (*corev1.Pod, error)
	// ReplicaSet gives the ReplicaSet a pod says it is of.
	ReplicaSet func(ctx context.Context, namespace, name string) (*appsv1.ReplicaSet, error)
	// Event, if set, records a Kubernetes event on the pod.
	Event func(pod *corev1.Pod, warning bool, reason, message string)
	// Patience is how long a restored machine has to be Ready before it is made anew from its image.
	Patience time.Duration
}

func wantsFork(pod *corev1.Pod) bool { return pod.Annotations[ForkAnnotation] == "true" }

func (p *Provider) event(pod *corev1.Pod, warning bool, reason, format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	log.Printf("pod %s: %s: %s", key(pod.Namespace, pod.Name), reason, message)
	if p.Forking.Event != nil {
		p.Forking.Event(pod, warning, reason, message)
	}
}

func controller(pod *corev1.Pod) *metav1.OwnerReference {
	if o := metav1.GetControllerOf(pod); o != nil && o.Kind == "ReplicaSet" {
		return o
	}
	return nil
}

// unforkable says why a copy of this pod's memory would not be right for another replica, or nothing. The pod is as
// the API server has it.
func (p *Provider) unforkable(pod *corev1.Pod) string {
	if controller(pod) == nil {
		return "only replicas of a ReplicaSet (as a Deployment makes) are forked: nothing else says which pods are alike"
	}
	if pod.Spec.RestartPolicy != corev1.RestartPolicyAlways {
		return "restartPolicy must be Always: a job's work would be done twice"
	}
	if len(pod.Spec.Containers) != 1 || len(pod.Spec.InitContainers) != 0 {
		return "a forked pod has one container and no init containers"
	}
	for _, v := range pod.Spec.Volumes {
		if !defaultToken(v) {
			return "volume " + v.Name + ": a volume cannot be copied with the memory that has it open"
		}
	}
	c := pod.Spec.Containers[0]
	if c.ReadinessProbe == nil {
		return "a readinessProbe is needed: it says when the machine is warm enough to be captured"
	}
	for _, e := range c.Env {
		if e.ValueFrom == nil || e.ValueFrom.FieldRef == nil {
			continue
		}
		// What every replica of one template has alike.
		switch path := e.ValueFrom.FieldRef.FieldPath; path {
		case "metadata.namespace", "spec.nodeName", "spec.serviceAccountName":
		default:
			return "env " + e.Name + " (" + path + "): a copy would keep the first pod's value in its memory"
		}
	}
	return ""
}

// notOwned says why the pod, which names a ReplicaSet as its controller, is not taken to be one of its replicas, or
// nothing. Whoever may create pods can write any owner into one, so the ReplicaSet itself is read. This does not stop
// someone who copies its labels and template too.
func (p *Provider) notOwned(ctx context.Context, pod *corev1.Pod) string {
	o := controller(pod)
	if o.APIVersion != "apps/v1" {
		return "its controller is not an apps/v1 ReplicaSet"
	}
	rs, err := p.Forking.ReplicaSet(ctx, pod.Namespace, o.Name)
	if err != nil {
		return "its ReplicaSet cannot be read: " + err.Error()
	}
	if rs.UID != o.UID {
		return "the ReplicaSet of that name has another UID than it names"
	}
	selector, err := metav1.LabelSelectorAsSelector(rs.Spec.Selector)
	if err != nil || selector.Empty() || !selector.Matches(labels.Set(pod.Labels)) {
		return "its labels do not match its ReplicaSet's selector"
	}
	account := func(name string) string { return cmp.Or(name, "default") }
	if account(pod.Spec.ServiceAccountName) != account(rs.Spec.Template.Spec.ServiceAccountName) {
		return "its serviceAccountName is not that of its ReplicaSet's template"
	}
	return ""
}

var serviceLink = regexp.MustCompile(`^_(SERVICE_HOST|SERVICE_PORT(_[A-Z0-9_]+)?|PORT(_[0-9]+_(TCP|UDP|SCTP)(_(PROTO|PORT|ADDR))?)?)$`)

// forkOf says which pods' memory this pod may be given. pod is as handed to the provider, with its environment filled
// in; original as the API server has it.
func forkOf(original, pod *corev1.Pod, network string) virtax.Fork {
	w := workload(pod, network)
	w.Name, w.Labels = "", nil
	// Kubernetes adds variables for the namespace's Services, which change as Services do. A copy keeps the first
	// pod's, as a long-running pod keeps those of when it started.
	if l := original.Spec.EnableServiceLinks; l == nil || *l {
		declared := map[string]bool{}
		for _, e := range original.Spec.Containers[0].Env {
			declared[e.Name] = true
		}
		var services []string
		for name := range w.Env {
			if service, ok := strings.CutSuffix(name, "_SERVICE_HOST"); ok {
				services = append(services, service)
			}
		}
		for name := range w.Env {
			for _, service := range services {
				if rest, ok := strings.CutPrefix(name, service); ok && serviceLink.MatchString(rest) && !declared[name] {
					delete(w.Env, name)
				}
			}
		}
	}
	// Maps are written with their keys in order.
	b, err := json.Marshal(w)
	if err != nil {
		panic(err) // a Workload is strings and numbers
	}
	return virtax.Fork{Namespace: pod.Namespace, Owner: string(controller(original).UID), Hash: fmt.Sprintf("%.16x", sha256.Sum256(b))}
}

// boot makes the pod's machine: from a point where the pod may be forked and one is there, and else from its image.
// Whatever goes wrong with forking, the pod is started from its image.
func (p *Provider) boot(ctx context.Context, pod *corev1.Pod, w virtax.Workload) error {
	// A machine made anew after a failed one starts from the image, and is not captured.
	if p.Forking == nil || !wantsFork(pod) || restarts(pod) > 0 {
		return p.machines.Run(ctx, w)
	}
	original, err := p.Forking.Original(ctx, pod.Namespace, pod.Name)
	if err != nil || original.UID != pod.UID {
		log.Printf("pod %s: not forked, as the API server's pod cannot be read: %v", key(pod.Namespace, pod.Name), err)
		return p.machines.Run(ctx, w)
	}
	why := p.unforkable(original)
	if why == "" {
		why = p.notOwned(ctx, original)
	}
	if why != "" {
		p.mu.Lock()
		said := p.refused[pod.UID]
		p.refused[pod.UID] = true
		p.mu.Unlock()
		if !said {
			p.event(pod, true, "ForkRefused", "starting from its image: %s", why)
		}
		return p.machines.Run(ctx, w)
	}
	of := forkOf(original, pod, p.network)
	points, err := p.Forking.Points.ForkPoints(ctx)
	if err != nil {
		p.event(pod, true, "ForkFailed", "starting from its image: %v", err)
		return p.machines.Run(ctx, w)
	}
	p.mu.Lock()
	wait := p.capturing[of]
	p.mu.Unlock()
	for _, point := range points {
		switch {
		case point.Fork != of:
		case point.Ready && !point.Failed:
			if err := p.Forking.Points.Restore(ctx, w, point.ID); err != nil {
				p.event(pod, true, "ForkFailed", "starting from its image: restoring point %s: %v", point.ID, err)
				return p.machines.Run(ctx, w)
			}
			p.mu.Lock()
			p.copies[pod.UID] = point.ID
			p.mu.Unlock()
			p.event(pod, false, "Forked", "restored from point %s", point.ID)
			return nil
		case !point.Failed && p.now().Sub(point.Made) < captureLongest:
			wait = true
		default:
			if err := p.Forking.Points.DropPoint(ctx, point.ID); err != nil {
				log.Print(err)
			}
		}
	}
	if wait {
		return errors.New("waiting for the point of another replica to be ready")
	}
	labels := of.Labels()
	for k, v := range w.Labels {
		labels[k] = v
	}
	w.Labels = labels
	return p.machines.Run(ctx, w)
}

// warm is called each time a pod's readiness probe passes: the first such replica of its template is captured.
func (p *Provider) warm(k string, made uint64) {
	pod := p.current(k, made)
	if p.Forking == nil || pod == nil || !wantsFork(pod) || restarts(pod) > 0 {
		return
	}
	if s := pod.Status.ContainerStatuses; len(s) == 0 || s[0].State.Running == nil || p.now().Sub(s[0].State.Running.StartedAt.Time) > captureWithin {
		return
	}
	p.mu.Lock()
	tried := p.tried[pod.UID]
	p.tried[pod.UID] = true
	p.mu.Unlock()
	if tried {
		return
	}
	// Beside the probing: a capture takes a while.
	go p.capture(pod)
}

func (p *Provider) capture(pod *corev1.Pod) {
	ctx, cancel := context.WithTimeout(context.Background(), captureLongest)
	defer cancel()
	// Not put to sleep while it is captured.
	p.mu.Lock()
	p.busy[pod.UID] = true
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.busy, pod.UID)
		p.mu.Unlock()
	}()
	name := MachineName(pod)
	of, ok, err := p.Forking.Points.MachineFork(ctx, name)
	if err == nil && !ok {
		return
	}
	// One capture of a template at a time: claimed before the points are read, so that none is made twice.
	if err == nil {
		p.mu.Lock()
		busy := p.capturing[of]
		p.capturing[of] = true
		p.mu.Unlock()
		if busy {
			return
		}
		defer func() {
			p.mu.Lock()
			delete(p.capturing, of)
			p.mu.Unlock()
		}()
	}
	var points []virtax.ForkPoint
	if err == nil {
		points, err = p.Forking.Points.ForkPoints(ctx)
	}
	if err != nil {
		// Asked again at the next passing probe.
		log.Printf("pod %s: not captured yet: %v", key(pod.Namespace, pod.Name), err)
		p.mu.Lock()
		delete(p.tried, pod.UID)
		p.mu.Unlock()
		return
	}
	for _, point := range points {
		if point.Fork == of && !point.Failed {
			return
		}
	}
	start := p.now()
	id, err := p.Forking.Points.CaptureFork(ctx, name, of)
	if err != nil {
		p.event(pod, true, "ForkFailed", "not captured, so later replicas start from the image: %v", err)
		return
	}
	p.event(pod, false, "ForkPointReady", "point %s captured in %.1f s: later replicas of this template are restored from it",
		id, p.now().Sub(start).Seconds())
}

// watchCopy makes a restored machine that has not been Ready after patience anew from the image, and drops its point.
// One that has been Ready once is left to its probes.
func (p *Provider) watchCopy(k string, made uint64, point string, patience time.Duration) {
	time.Sleep(patience)
	p.mu.Lock()
	wasReady := p.copyReady[made]
	delete(p.copyReady, made)
	p.mu.Unlock()
	pod := p.current(k, made)
	// A copy that is not Ready yet keeps waiting for its after-fork command, also when virtax cannot be reached.
	forget := func() {
		p.mu.Lock()
		delete(p.afterFork, made)
		delete(p.hookSaid, made)
		p.mu.Unlock()
	}
	if pod == nil || wasReady {
		forget()
		return
	}
	// A virtax that cannot be reached says nothing of the point.
	if !p.reachable() {
		return
	}
	forget()
	why := fmt.Sprintf("restored from point %s, not Ready after %s", point, patience)
	p.event(pod, true, "ForkFailed", "%s: making it anew from its image", why)
	ctx, cancel := context.WithTimeout(context.Background(), p.Timeout)
	defer cancel()
	if err := p.Forking.Points.DropPoint(ctx, point); err != nil {
		log.Print(err)
	}
	p.unhealthy(k, made, why)
}

// dropPoints removes the points of templates that have no pod left, and those that can never be used. points were
// listed before pods, so each had its pod by then.
func (p *Provider) dropPoints(ctx context.Context, points []virtax.ForkPoint, pods []corev1.Pod) []error {
	there := map[string]bool{}
	for i := range pods {
		if o := controller(&pods[i]); o != nil {
			there[key(pods[i].Namespace, string(o.UID))] = true
		}
	}
	var failures []error
	for _, point := range points {
		if there[key(point.Namespace, point.Owner)] && !point.Failed {
			continue
		}
		if err := p.Forking.Points.DropPoint(ctx, point.ID); err != nil {
			failures = append(failures, err)
		}
	}
	return failures
}

// afterForked runs a copy's after-fork command, if it has one that has not passed yet, and says whether the copy may
// be Ready. A failure is said once, and the command is run again at the next passing probe.
func (p *Provider) afterForked(made uint64, pod *corev1.Pod) bool {
	p.mu.Lock()
	command, waiting := p.afterFork[made]
	p.mu.Unlock()
	if !waiting {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), p.Timeout)
	defer cancel()
	var stderr bytes.Buffer
	code, err := p.machines.Exec(ctx, MachineName(pod), virtax.Command{Args: []string{"/bin/sh", "-c", command},
		Stdout: io.Discard, Stderr: &stderr})
	if err == nil && code == 0 {
		p.mu.Lock()
		delete(p.afterFork, made)
		p.mu.Unlock()
		p.event(pod, false, "AfterForkRan", "%s", command)
		return true
	}
	why := fmt.Sprintf("exit code %d", code)
	if err != nil {
		why = err.Error()
	}
	if s := strings.TrimSpace(stderr.String()); s != "" {
		why += ": " + s[:min(len(s), 200)]
	}
	p.mu.Lock()
	said := p.hookSaid[made]
	p.hookSaid[made] = true
	p.mu.Unlock()
	if !said {
		p.event(pod, true, "AfterForkFailed", "not Ready until it passes: %s", why)
	}
	return false
}
