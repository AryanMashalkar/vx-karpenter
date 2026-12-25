package pods

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
)

// sleeper is virtax's hibernation, over fake's machine states.
type sleeper struct {
	*fake
	name    string
	mu      sync.Mutex
	asked   []string
	refuse  int           // how many wakes are refused
	hold    chan struct{} // a hibernation waits for it
	failing error
}

func (s *sleeper) set(running, sleeping bool) {
	s.fake.set(func() {
		s.fake.states = []virtax.State{{Name: s.name, Running: running, Asleep: sleeping, Address: "10.1.0.5"}}
	})
}

func (s *sleeper) said() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.asked...)
}

func (s *sleeper) Hibernate(context.Context, string) error {
	if s.hold != nil {
		<-s.hold
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, "hibernate")
	if s.failing != nil {
		return s.failing
	}
	s.set(false, true)
	return nil
}

func (s *sleeper) Wake(context.Context, string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, "wake")
	if s.refuse > 0 {
		s.refuse--
		return errors.New("it is still going to sleep")
	}
	s.set(true, false)
	return nil
}

type rested struct {
	*Provider
	s     *sleeper
	clock struct {
		sync.Mutex
		now time.Time
	}
	since time.Time
}

func (r *rested) later(d time.Duration) {
	r.clock.Lock()
	defer r.clock.Unlock()
	r.clock.now = r.clock.now.Add(d)
}

// restful is a provider with one Ready pod that sleeps after 30 s.
func restful(t *testing.T, change ...func(*corev1.Pod)) *rested {
	f := &fake{probe: func([]string) (int, error) { return 0, nil }}
	p := New(f, "net1", claims{})
	p.Retry, p.second = time.Millisecond, time.Millisecond
	q := pod()
	q.Annotations = map[string]string{SleepAnnotation: "30s"}
	q.Spec.RestartPolicy = corev1.RestartPolicyAlways
	q.Spec.Containers[0].ReadinessProbe = command("ok")
	for _, c := range change {
		c(q)
	}
	s := &sleeper{fake: f, name: MachineName(q)}
	r := &rested{Provider: p, s: s}
	r.clock.now = time.Now()
	r.since = r.clock.now
	p.now = func() time.Time {
		r.clock.Lock()
		defer r.clock.Unlock()
		return r.clock.now
	}
	p.Sleeping = &Sleeping{Machines: s}
	if err := p.CreatePod(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	s.set(true, false)
	if err := p.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return ready(p) })
	return r
}

func (r *rested) nap(uid ...string) nap {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, n := range r.naps {
		return n
	}
	return 0
}

func (r *rested) sleep(t *testing.T) {
	t.Helper()
	r.Rest(r.since)
	r.later(31 * time.Second)
	r.Rest(r.since)
	eventually(t, func() bool { return r.nap() == asleep })
}

func TestAnIdlePodIsHibernatedAndStaysReadyThoughItsProbeWouldFail(t *testing.T) {
	r := restful(t)
	r.Rest(r.since)
	r.later(29 * time.Second)
	r.Rest(r.since)
	if r.nap() != 0 {
		t.Fatal("asleep too soon")
	}
	r.later(2 * time.Second)
	r.s.fake.set(func() { r.s.fake.probe = func([]string) (int, error) { return 1, nil } })
	r.Rest(r.since)
	eventually(t, func() bool { return r.nap() == asleep })
	r.Sync(context.Background())
	time.Sleep(50 * time.Millisecond) // many probe periods
	if s, c := state(r.Provider); s.Phase != corev1.PodRunning || !c.Ready || !ready(r.Provider) || c.RestartCount != 0 {
		t.Fatalf("%+v %+v", s, c)
	}
	if w := r.Watched(); len(w) != 1 || w[0] != "10.1.0.5" {
		t.Fatal("a sleeping pod is still watched", w)
	}
}

func TestTrafficWakesASleepingPodAndPutsOffSleep(t *testing.T) {
	r := restful(t)
	r.Rest(r.since)
	r.later(20 * time.Second)
	r.Traffic([]string{"10.1.0.5"})
	r.later(20 * time.Second)
	r.Rest(r.since)
	if r.nap() != 0 {
		t.Fatal("asleep 20 s after traffic")
	}
	r.sleep(t)
	r.Traffic([]string{"10.9.9.9"})
	if r.nap() != asleep {
		t.Fatal("woken by another pod's traffic")
	}
	r.s.mu.Lock()
	r.s.refuse = 3
	r.s.mu.Unlock()
	r.Traffic([]string{"10.1.0.5"})
	r.Traffic([]string{"10.1.0.5"})
	eventually(t, func() bool { return r.nap() == 0 })
	if said := r.s.said(); len(said) != 5 { // one hibernate, then wakes until one is taken
		t.Fatal(said)
	}
}

func TestTrafficWhileGoingToSleepWakesItAfterwards(t *testing.T) {
	r := restful(t)
	r.s.hold = make(chan struct{})
	r.Rest(r.since)
	r.later(31 * time.Second)
	r.Rest(r.since)
	r.later(time.Second)
	r.Traffic([]string{"10.1.0.5"})
	close(r.s.hold)
	eventually(t, func() bool { return r.nap() == 0 && len(r.s.said()) == 2 })
}

func TestNothingSleepsUnwatchedAndSleepersAreWokenWhenTheWatchIsLost(t *testing.T) {
	r := restful(t)
	r.Rest(time.Time{})
	r.later(time.Hour)
	r.Rest(time.Time{})
	if r.nap() != 0 {
		t.Fatal("asleep with no one watching")
	}
	// Watched only just now: what happened before is not known.
	r.Rest(r.clock.now)
	if r.nap() != 0 {
		t.Fatal("asleep at the start of the watch")
	}
	r.sleep(t)
	r.Rest(time.Time{})
	r.later(5 * time.Second)
	r.Rest(time.Time{})
	if r.nap() != asleep {
		t.Fatal("woken by a short gap")
	}
	r.later(6 * time.Second)
	r.Rest(time.Time{})
	eventually(t, func() bool { return r.nap() == 0 })
}

func TestAFailedHibernationLeavesThePodAwake(t *testing.T) {
	r := restful(t)
	r.s.failing = errors.New("no room in the pool")
	r.Rest(r.since)
	r.later(31 * time.Second)
	r.Rest(r.since)
	eventually(t, func() bool { return len(r.s.said()) == 1 && r.nap() == 0 })
}

func TestExecWakesASleepingPod(t *testing.T) {
	r := restful(t)
	r.sleep(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	q, _ := r.GetPod(ctx, "default", "web")
	if err := r.awake(ctx, q); err != nil || r.nap() != 0 {
		t.Fatal(err, r.nap())
	}
}

func TestARestartedProgramKnowsWhoSleeps(t *testing.T) {
	r := restful(t)
	r.sleep(t)
	q, _ := r.GetPod(context.Background(), "default", "web")
	q.Spec.NodeName = "virtax"
	again := New(r.s.fake, "net1", claims{})
	again.Sleeping = &Sleeping{Machines: r.s}
	again.Retry, again.second = time.Millisecond, time.Millisecond
	if err := again.Recover(context.Background(), "virtax", []corev1.Pod{*q}); err != nil {
		t.Fatal(err)
	}
	if !again.napping(q.UID) || !ready(again) {
		t.Fatal("not taken up asleep and Ready")
	}
	again.DeletePod(context.Background(), q)
}

func TestOnlyKeptProgramsWithASensibleTimeSleep(t *testing.T) {
	for annotation, want := range map[string]time.Duration{"30s": 30 * time.Second, "2m": 2 * time.Minute, "1s": 0, "soon": 0, "": 0} {
		q := pod()
		q.Spec.RestartPolicy = corev1.RestartPolicyAlways
		q.Annotations = map[string]string{SleepAnnotation: annotation}
		if got := sleepAfter(q); got != want {
			t.Errorf("%q: %s", annotation, got)
		}
	}
	job := pod()
	job.Annotations = map[string]string{SleepAnnotation: "30s"}
	if sleepAfter(job) != 0 {
		t.Error("a job sleeps")
	}
}

// removeAnnotation is what UpdatePod is given when the annotation is taken off.
func (r *rested) removeAnnotation(t *testing.T) *corev1.Pod {
	t.Helper()
	q, _ := r.GetPod(context.Background(), "default", "web")
	q.Annotations = nil
	if err := r.UpdatePod(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	return q
}

func TestASleepingPodWhoseAnnotationIsRemovedIsWoken(t *testing.T) {
	r := restful(t)
	r.sleep(t)
	r.removeAnnotation(t)
	r.Sync(context.Background())
	if s, _ := state(r.Provider); s.Phase != corev1.PodRunning || !ready(r.Provider) {
		t.Fatalf("%+v", s)
	}
	r.Rest(r.since)
	eventually(t, func() bool { return r.nap() == 0 })
	if said := r.s.said(); said[len(said)-1] != "wake" {
		t.Fatal(said)
	}
}

func TestAnAnnotationRemovedWhileGoingToSleepWakesItAfterwards(t *testing.T) {
	r := restful(t)
	r.s.hold = make(chan struct{})
	r.Rest(r.since)
	r.later(31 * time.Second)
	r.Rest(r.since)
	r.removeAnnotation(t)
	r.Rest(time.Time{})
	close(r.s.hold)
	eventually(t, func() bool { return r.nap() == 0 && len(r.s.said()) == 2 })
}

func TestARestartedProgramWakesASleeperThatLostItsAnnotation(t *testing.T) {
	r := restful(t)
	r.sleep(t)
	q := r.removeAnnotation(t)
	q.Spec.NodeName = "virtax"
	again := New(r.s.fake, "net1", claims{})
	again.Sleeping = &Sleeping{Machines: r.s}
	again.Retry, again.second = time.Millisecond, time.Millisecond
	if err := again.Recover(context.Background(), "virtax", []corev1.Pod{*q}); err != nil {
		t.Fatal(err)
	}
	again.Rest(time.Now())
	eventually(t, func() bool { return !again.napping(q.UID) })
	again.DeletePod(context.Background(), q)
}

// Deleting takes the grace period, during which it must not be put to sleep.
func TestAPodBeingDeletedIsNotPutToSleep(t *testing.T) {
	r := restful(t)
	r.Rest(r.since)
	r.s.fake.set(func() { r.s.fake.deleteFail = 1 })
	q, _ := r.GetPod(context.Background(), "default", "web")
	if err := r.DeletePod(context.Background(), q); err == nil {
		t.Fatal("deleted")
	}
	r.later(time.Hour)
	r.Rest(r.since)
	if r.nap() != 0 {
		t.Fatal("asleep while being deleted")
	}
}
