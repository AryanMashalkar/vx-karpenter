package pods

// Sleeping pods. A pod annotated SleepAnnotation that has had no network traffic for that long has its machine
// hibernated by virtax: its memory is saved and its processors and memory are given back. virtax itself wakes a
// hibernated machine only when asked (or for a public host name of its ingress), and traffic inside the cluster's
// network does not do that. So something on the cluster's real nodes, where Service traffic passes, says which pods
// were sent to (see cmd/vx-mesh "watch"), and this program wakes them. The first packet is lost and sent again by
// the sender's TCP, so a caller sees a slower answer, not an error.
//
// While it sleeps a pod stays Running and Ready, so it stays among its Service's endpoints, and it is not probed. A
// pod with a connection open to it is not idle: the watcher counts it as sent to.

import (
	"context"
	"errors"
	"log"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
)

// SleepAnnotation on a pod, as "30s", asks for it to be hibernated once it has been idle that long.
const SleepAnnotation = "vx-karpenter.dev/sleep-after"

const (
	leastIdle = 5 * time.Second
	// Without anyone watching for traffic a sleeping pod could not be woken: after this long they all are.
	longestUnwatched = 10 * time.Second
	wakingLongest    = 2 * time.Minute
)

// Sleeper is what sleeping needs of virtax.
type Sleeper interface {
	Hibernate(ctx context.Context, name string) error
	// Wake is refused while the machine is not hibernated, as while it is still going to sleep.
	Wake(ctx context.Context, name string) error
}

// Sleeping is what a Provider needs to put pods to sleep.
type Sleeping struct {
	Machines Sleeper
	// Event, if set, records a Kubernetes event on the pod.
	Event func(pod *corev1.Pod, warning bool, reason, message string)
}

// A pod not in Provider.naps is awake.
type nap int

const (
	dozing nap = iota + 1 // being hibernated
	roused                // being hibernated, and sent something meanwhile
	asleep
	waking
)

// sleepAfter gives how long the pod may be idle before it is hibernated, or 0 for never.
func sleepAfter(pod *corev1.Pod) time.Duration {
	d, err := time.ParseDuration(pod.Annotations[SleepAnnotation])
	// Only a program that is kept running: a job would be taken to be idle while it works.
	if err != nil || d < leastIdle || pod.Spec.RestartPolicy != corev1.RestartPolicyAlways {
		return 0
	}
	return d
}

func (p *Provider) sleepEvent(pod *corev1.Pod, warning bool, reason, message string) {
	log.Printf("pod %s: %s: %s", key(pod.Namespace, pod.Name), reason, message)
	if p.Sleeping.Event != nil {
		p.Sleeping.Event(pod, warning, reason, message)
	}
}

// napping says whether the pod's machine is, or may be, hibernated: it then answers nothing.
func (p *Provider) napping(uid types.UID) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.naps[uid] != 0
}

// sleepers gives the pods that may sleep and are running. The lock is held.
func (p *Provider) sleepers() map[string]*corev1.Pod {
	out := map[string]*corev1.Pod{}
	for k, pod := range p.pods {
		if _, starting := p.starting[k]; !starting && !finished(pod) && sleepAfter(pod) > 0 && len(pod.Status.ContainerStatuses) > 0 &&
			pod.Status.ContainerStatuses[0].State.Running != nil {
			out[k] = pod
		}
	}
	return out
}

// Watched gives the addresses of the pods that traffic is to be watched for.
func (p *Provider) Watched() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, pod := range p.sleepers() {
		if pod.Status.PodIP != "" {
			out = append(out, pod.Status.PodIP)
		}
	}
	return out
}

// Traffic says that something was sent to these addresses: their pods are not idle, and those asleep are woken.
func (p *Provider) Traffic(addresses []string) {
	if p.Sleeping == nil || len(addresses) == 0 {
		return
	}
	sent := map[string]bool{}
	for _, a := range addresses {
		sent[a] = true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, pod := range p.sleepers() {
		if !sent[pod.Status.PodIP] {
			continue
		}
		p.seen[pod.UID] = p.now()
		switch p.naps[pod.UID] {
		case asleep:
			p.rouse(pod.DeepCopy())
		case dozing:
			p.naps[pod.UID] = roused
		}
	}
}

// Rest hibernates the pods that have been idle long enough, and is called again and again. watched is since when
// every place that traffic passes has been watched without a gap, or zero when one is not: then nothing is put to
// sleep, and after a while what sleeps is woken.
func (p *Provider) Rest(watched time.Time) {
	if p.Sleeping == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if !watched.IsZero() {
		p.unwatched = time.Time{}
	} else if p.unwatched.IsZero() {
		p.unwatched = now
	}
	// A pod that may no longer sleep is not watched, and nothing sent to it would wake it.
	for _, pod := range p.pods {
		if sleepAfter(pod) > 0 || finished(pod) {
			continue
		}
		switch p.naps[pod.UID] {
		case asleep:
			p.rouse(pod.DeepCopy())
		case dozing:
			p.naps[pod.UID] = roused
		}
	}
	for _, pod := range p.sleepers() {
		uid := pod.UID
		if watched.IsZero() {
			if p.naps[uid] == asleep && now.Sub(p.unwatched) >= longestUnwatched {
				p.rouse(pod.DeepCopy())
			}
			continue
		}
		if p.naps[uid] != 0 || p.deleting[uid] {
			continue
		}
		since, known := p.seen[uid]
		// Idle only counts while the pod is Ready, nothing is run in it, and no point is being taken of it.
		if !known || !pod.Status.ContainerStatuses[0].Ready || p.execs[uid] > 0 || p.busy[uid] {
			p.seen[uid] = now
			continue
		}
		if watched.After(since) {
			since = watched
		}
		if now.Sub(since) >= sleepAfter(pod) {
			p.naps[uid] = dozing
			go p.hibernate(pod.DeepCopy())
		}
	}
}

func (p *Provider) hibernate(pod *corev1.Pod) {
	ctx, cancel := context.WithTimeout(context.Background(), p.Timeout)
	defer cancel()
	err := p.Sleeping.Machines.Hibernate(ctx, MachineName(pod))
	p.mu.Lock()
	// A pod that was sent something meanwhile is woken at once.
	sent := p.naps[pod.UID] == roused
	switch {
	case p.naps[pod.UID] != dozing && !sent: // forgotten, or given a new machine
		p.mu.Unlock()
		return
	case err != nil:
		delete(p.naps, pod.UID)
		p.seen[pod.UID] = p.now()
	default:
		p.naps[pod.UID] = asleep
		if sent {
			p.rouse(pod)
		}
	}
	p.mu.Unlock()
	if err != nil {
		p.sleepEvent(pod, true, "HibernateFailed", err.Error())
		return
	}
	p.sleepEvent(pod, false, "Hibernated", "idle for "+sleepAfter(pod).String())
}

// rouse wakes a pod that is asleep. The lock is held.
func (p *Provider) rouse(pod *corev1.Pod) {
	p.naps[pod.UID] = waking
	go p.wake(pod)
}

// wake asks until the machine runs again: it cannot be woken while it is still going to sleep.
func (p *Provider) wake(pod *corev1.Pod) {
	ctx, cancel := context.WithTimeout(context.Background(), wakingLongest)
	defer cancel()
	start, name := p.now(), MachineName(pod)
	var failed error
	for {
		p.mu.Lock()
		still := p.naps[pod.UID] == waking
		p.mu.Unlock()
		if !still {
			return
		}
		failed = p.Sleeping.Machines.Wake(ctx, name)
		if running, err := p.runs(ctx, name); err == nil && running {
			break
		} else if err != nil {
			failed = errors.Join(failed, err)
		}
		select {
		case <-ctx.Done():
			p.mu.Lock()
			// The next traffic tries again.
			if p.naps[pod.UID] == waking {
				p.naps[pod.UID] = asleep
			}
			p.mu.Unlock()
			p.sleepEvent(pod, true, "WakeFailed", errors.Join(ctx.Err(), failed).Error())
			return
		case <-time.After(p.second / 10):
		}
	}
	p.mu.Lock()
	delete(p.naps, pod.UID)
	p.seen[pod.UID] = p.now()
	p.mu.Unlock()
	p.sleepEvent(pod, false, "Woken", "running "+p.now().Sub(start).Round(time.Millisecond).String()+" after it was asked for")
}

func (p *Provider) runs(ctx context.Context, name string) (bool, error) {
	states, err := p.machines.States(ctx)
	if err != nil {
		return false, err
	}
	for _, s := range states {
		if s.Name == name {
			return s.Running && !s.Asleep, nil
		}
	}
	return false, virtax.ErrNotFound
}

// awake wakes the pod's machine, if it sleeps, and waits until it runs.
func (p *Provider) awake(ctx context.Context, pod *corev1.Pod) error {
	for {
		p.mu.Lock()
		state := p.naps[pod.UID]
		if state == asleep {
			p.rouse(pod.DeepCopy())
		}
		p.mu.Unlock()
		if state == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(p.second / 10):
		}
	}
}
