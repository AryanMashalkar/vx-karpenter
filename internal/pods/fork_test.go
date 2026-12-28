package pods

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
)

// forks is virtax's points, with the machines of fake.
type forks struct {
	*fake
	points   []virtax.ForkPoint
	restored map[string]string // machine name to point
	dropped  []string
	captured []virtax.Fork
	restore  error
	capture  error
	hold     chan struct{} // a capture waits for it
}

func (f *forks) ForkPoints(context.Context) ([]virtax.ForkPoint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]virtax.ForkPoint(nil), f.points...), nil
}

func (f *forks) MachineFork(_ context.Context, name string) (virtax.Fork, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, copied := f.restored[name]; copied {
		return virtax.Fork{}, false, nil
	}
	for _, w := range f.ran {
		if w.Name == name {
			of, ok := virtax.ForkFrom(w.Labels)
			return of, ok, nil
		}
	}
	return virtax.Fork{}, false, nil
}

func (f *forks) CaptureFork(_ context.Context, _ string, of virtax.Fork) (string, error) {
	if f.hold != nil {
		<-f.hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.capture != nil {
		return "", f.capture
	}
	f.captured = append(f.captured, of)
	id := fmt.Sprintf("pnt_%d", len(f.captured))
	f.points = append(f.points, virtax.ForkPoint{ID: id, Fork: of, Ready: true, Made: time.Now()})
	return id, nil
}

func (f *forks) Restore(_ context.Context, w virtax.Workload, point string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.restore != nil {
		return f.restore
	}
	if f.restored == nil {
		f.restored = map[string]string{}
	}
	f.restored[w.Name] = point
	return nil
}

func (f *forks) DropPoint(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dropped = append(f.dropped, id)
	for i, p := range f.points {
		if p.ID == id {
			f.points = append(f.points[:i], f.points[i+1:]...)
			break
		}
	}
	return nil
}

func (f *forks) count(of func() int) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return of()
}

func replica(name, uid string, change ...func(*corev1.Pod)) *corev1.Pod {
	p := pod()
	p.Name, p.UID = name, types.UID(uid)
	p.Annotations = map[string]string{ForkAnnotation: "true"}
	p.Labels = map[string]string{"app": "web"}
	p.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "web-abc", UID: "rs-1", Controller: new(true)}}
	p.Spec.RestartPolicy = corev1.RestartPolicyAlways
	p.Spec.Containers[0].ReadinessProbe = command("ok")
	for _, c := range change {
		c(p)
	}
	return p
}

// replicaSets is what the API server has: web-abc and web-def, of the pods labelled app=web.
func replicaSets(_ context.Context, namespace, name string) (*appsv1.ReplicaSet, error) {
	uid, ok := map[string]types.UID{"web-abc": "rs-1", "web-def": "rs-2"}[name]
	if !ok {
		return nil, errors.New("no such ReplicaSet")
	}
	return &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: uid},
		Spec: appsv1.ReplicaSetSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}}}, nil
}

type forked struct {
	*Provider
	f      *forks
	events []string
}

// forking is a provider that forks, whose machines are all up and pass their probes.
func forking(t *testing.T) *forked {
	f := &forks{fake: &fake{probe: func([]string) (int, error) { return 0, nil }}}
	p := New(f.fake, "net1", claims{})
	p.Retry, p.second = time.Millisecond, time.Millisecond
	out := &forked{Provider: p, f: f}
	originals := map[string]*corev1.Pod{}
	p.Forking = &Forking{Points: f, Patience: time.Hour,
		ReplicaSet: replicaSets,
		Original: func(_ context.Context, _, name string) (*corev1.Pod, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if o, ok := originals[name]; ok {
				return o, nil
			}
			return nil, errors.New("no such pod")
		},
		Event: func(q *corev1.Pod, _ bool, reason, message string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			out.events = append(out.events, q.Name+" "+reason+" "+message)
		}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			f.mu.Lock()
			f.states = nil
			for _, w := range f.ran {
				f.states = append(f.states, virtax.State{Name: w.Name, Running: true, Address: "10.1.0.5"})
			}
			for name := range f.restored {
				f.states = append(f.states, virtax.State{Name: name, Running: true, Address: "10.1.0.6"})
			}
			f.mu.Unlock()
			p.Sync(ctx)
			time.Sleep(time.Millisecond)
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
	p.original = func(q *corev1.Pod) {
		f.mu.Lock()
		defer f.mu.Unlock()
		originals[q.Name] = q.DeepCopy()
	}
	return out
}

func (p *forked) create(t *testing.T, q *corev1.Pod) {
	t.Helper()
	p.original(q)
	if err := p.CreatePod(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.DeletePod(context.Background(), q) })
}

func (p *forked) said(reason string) string {
	p.f.mu.Lock()
	defer p.f.mu.Unlock()
	for _, e := range p.events {
		if strings.Contains(e, " "+reason+" ") {
			return e
		}
	}
	return ""
}

func (p *forked) captures() int { return p.f.count(func() int { return len(p.f.captured) }) }

func TestAReadyReplicaIsCapturedAndTheNextIsRestoredFromIt(t *testing.T) {
	p := forking(t)
	p.create(t, replica("web-a", "aaaaaaaa-1"))
	eventually(t, func() bool { return p.captures() == 1 && p.said("ForkPointReady") != "" })
	p.create(t, replica("web-b", "bbbbbbbb-2"))
	if p.f.restored["default-web-b-bbbbbbbb"] != "pnt_1" || len(p.f.ran) != 1 {
		t.Fatalf("restored %v, booted %d", p.f.restored, len(p.f.ran))
	}
	if p.said("Forked") == "" {
		t.Fatal("no event")
	}
	eventually(t, func() bool {
		q, _ := p.GetPod(context.Background(), "default", "web-b")
		return q.Status.ContainerStatuses[0].Ready
	})
	time.Sleep(20 * time.Millisecond)
	if n := p.captures(); n != 1 {
		t.Fatalf("a copy was captured: %d", n)
	}
}

func TestMemoryNeverCrossesNamespacesTemplatesOrControllers(t *testing.T) {
	for name, change := range map[string]func(*corev1.Pod){
		"namespace":  func(q *corev1.Pod) { q.Namespace = "other" },
		"controller": func(q *corev1.Pod) { q.OwnerReferences[0].Name, q.OwnerReferences[0].UID = "web-def", "rs-2" },
		"image":      func(q *corev1.Pod) { q.Spec.Containers[0].Image = "nginx:1.30" },
		"env":        func(q *corev1.Pod) { q.Spec.Containers[0].Env[0].Value = "rotated" },
		"memory": func(q *corev1.Pod) {
			q.Spec.Containers[0].Resources = corev1.ResourceRequirements{}
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := forking(t)
			p.create(t, replica("web-a", "aaaaaaaa-1"))
			eventually(t, func() bool { return p.captures() == 1 })
			p.create(t, replica("web-b", "bbbbbbbb-2", change))
			if p.f.count(func() int { return len(p.f.restored) }) != 0 {
				t.Fatalf("restored %v", p.f.restored)
			}
		})
	}
}

func TestServiceLinkVariablesDoNotChangeTheTemplate(t *testing.T) {
	a, b := replica("a", "1"), replica("b", "2")
	b.Spec.Containers[0].Env = append(b.Spec.Containers[0].Env,
		corev1.EnvVar{Name: "DB_SERVICE_HOST", Value: "10.43.0.9"}, corev1.EnvVar{Name: "DB_SERVICE_PORT", Value: "5432"},
		corev1.EnvVar{Name: "DB_PORT", Value: "tcp://10.43.0.9:5432"}, corev1.EnvVar{Name: "DB_PORT_5432_TCP_ADDR", Value: "10.43.0.9"})
	// The API server's pod does not declare them: it is a.
	if forkOf(a, a, "n") != forkOf(a, b, "n") {
		t.Fatal("service links make another template")
	}
	c := replica("c", "3")
	c.Spec.Containers[0].Env = append(c.Spec.Containers[0].Env, corev1.EnvVar{Name: "DB_PORT", Value: "5432"})
	if forkOf(a, a, "n") == forkOf(a, c, "n") {
		t.Fatal("a variable that is no service link was left out")
	}
}

func TestWhatCannotBeCopiedIsNotForkedAndSaysWhy(t *testing.T) {
	field := func(path string) func(*corev1.Pod) {
		return func(q *corev1.Pod) {
			q.Spec.Containers[0].Env = append(q.Spec.Containers[0].Env, corev1.EnvVar{Name: "F",
				ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: path}}})
		}
	}
	for why, change := range map[string]func(*corev1.Pod){
		"volume":         func(q *corev1.Pod) { *q = *withFork(withClaim("data"), q) },
		"readinessProbe": func(q *corev1.Pod) { q.Spec.Containers[0].ReadinessProbe = nil },
		"restartPolicy":  func(q *corev1.Pod) { q.Spec.RestartPolicy = corev1.RestartPolicyNever },
		"ReplicaSet":     func(q *corev1.Pod) { q.OwnerReferences = nil },
		"metadata.name":  field("metadata.name"),
		"status.podIP":   field("status.podIP"),
		"metadata.uid":   field("metadata.uid"),
	} {
		t.Run(why, func(t *testing.T) {
			p := forking(t)
			q := replica("web-a", "aaaaaaaa-1", change)
			p.original(q)
			got := p.unforkable(q)
			if !strings.Contains(got, why) {
				t.Fatalf("%q", got)
			}
		})
	}
	if got := forking(t).unforkable(replica("a", "1", field("metadata.namespace"))); got != "" {
		t.Fatal(got)
	}
}

// withFork gives q what of from makes it a claimed volume.
func withFork(from, q *corev1.Pod) *corev1.Pod {
	q.Spec.Volumes = from.Spec.Volumes
	q.Spec.Containers[0].VolumeMounts = from.Spec.Containers[0].VolumeMounts
	return q
}

func TestARefusedPodStillStartsColdAndSaysSoOnce(t *testing.T) {
	p := forking(t)
	p.create(t, replica("web-a", "aaaaaaaa-1", func(q *corev1.Pod) { q.OwnerReferences = nil }))
	if p.f.runs() != 1 || !strings.Contains(p.said("ForkRefused"), "ReplicaSet") {
		t.Fatalf("ran %d, %v", p.f.runs(), p.events)
	}
	time.Sleep(20 * time.Millisecond)
	if p.captures() != 0 {
		t.Fatal("captured")
	}
}

func TestAPodWithoutTheAnnotationIsLeftAlone(t *testing.T) {
	p := forking(t)
	p.create(t, replica("web-a", "aaaaaaaa-1", func(q *corev1.Pod) { q.Annotations = nil }))
	time.Sleep(20 * time.Millisecond)
	if p.f.runs() != 1 || p.captures() != 0 || len(p.events) != 0 {
		t.Fatalf("ran %d, %v", p.f.runs(), p.events)
	}
}

func TestAFailedRestoreStartsCold(t *testing.T) {
	p := forking(t)
	p.f.restore = errors.New("no room")
	p.create(t, replica("web-a", "aaaaaaaa-1"))
	eventually(t, func() bool { return p.captures() == 1 })
	p.create(t, replica("web-b", "bbbbbbbb-2"))
	if p.f.runs() != 2 || !strings.Contains(p.said("ForkFailed"), "no room") {
		t.Fatalf("ran %d, %v", p.f.runs(), p.events)
	}
}

func TestAFailedCaptureIsSaidAndLaterReplicasStartCold(t *testing.T) {
	p := forking(t)
	p.f.capture = errors.New("cannot save")
	p.create(t, replica("web-a", "aaaaaaaa-1"))
	eventually(t, func() bool { return p.said("ForkFailed") != "" })
	p.create(t, replica("web-b", "bbbbbbbb-2"))
	if p.f.runs() != 2 {
		t.Fatalf("ran %d", p.f.runs())
	}
}

func TestAReplicaMadeDuringACaptureWaitsForThePoint(t *testing.T) {
	p := forking(t)
	p.f.hold = make(chan struct{})
	p.create(t, replica("web-a", "aaaaaaaa-1"))
	eventually(t, func() bool { p.mu.Lock(); defer p.mu.Unlock(); return len(p.capturing) == 1 })
	p.create(t, replica("web-b", "bbbbbbbb-2"))
	if p.f.runs() != 1 {
		t.Fatal("started cold during a capture")
	}
	close(p.f.hold)
	eventually(t, func() bool { return p.f.count(func() int { return len(p.f.restored) }) == 1 })
}

func TestACopyThatIsNeverReadyIsMadeAnewFromItsImage(t *testing.T) {
	p := forking(t)
	p.create(t, replica("web-a", "aaaaaaaa-1"))
	eventually(t, func() bool { return p.captures() == 1 })
	p.f.set(func() {
		p.f.probe = func([]string) (int, error) { return 1, nil }
	})
	p.Forking.Patience = 20 * time.Millisecond
	p.create(t, replica("web-b", "bbbbbbbb-2"))
	eventually(t, func() bool { return p.f.runs() == 2 })
	if p.f.count(func() int { return len(p.f.dropped) }) != 1 {
		t.Fatalf("dropped %v", p.f.dropped)
	}
}

func TestPointsOfTemplatesWithNoPodsAreDropped(t *testing.T) {
	p := forking(t)
	p.f.points = []virtax.ForkPoint{
		{ID: "kept", Fork: virtax.Fork{Namespace: "default", Owner: "rs-1"}, Ready: true},
		{ID: "gone", Fork: virtax.Fork{Namespace: "default", Owner: "rs-9"}, Ready: true},
		{ID: "elsewhere", Fork: virtax.Fork{Namespace: "other", Owner: "rs-1"}, Ready: true},
		{ID: "failed", Fork: virtax.Fork{Namespace: "default", Owner: "rs-1"}, Failed: true},
	}
	err := p.Collect(context.Background(), "virtax", func(context.Context) ([]corev1.Pod, error) {
		return []corev1.Pod{*replica("web-a", "aaaaaaaa-1")}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(p.f.dropped, " "); got != "gone elsewhere failed" {
		t.Fatal(got)
	}
}

// Anyone who may create pods can write any owner into one.
func TestAPodThatOnlyClaimsAReplicaSetIsNotForked(t *testing.T) {
	for why, change := range map[string]func(*corev1.Pod){
		"apps/v1":            func(q *corev1.Pod) { q.OwnerReferences[0].APIVersion = "example.com/v1" },
		"no such ReplicaSet": func(q *corev1.Pod) { q.OwnerReferences[0].Name = "web-xyz" },
		"UID":                func(q *corev1.Pod) { q.OwnerReferences[0].UID = "rs-2" },
		"selector":           func(q *corev1.Pod) { q.Labels = map[string]string{"app": "other"} },
		"serviceAccountName": func(q *corev1.Pod) { q.Spec.ServiceAccountName = "admin" },
	} {
		t.Run(why, func(t *testing.T) {
			p := forking(t)
			p.create(t, replica("web-a", "aaaaaaaa-1"))
			eventually(t, func() bool { return p.captures() == 1 })
			p.create(t, replica("web-b", "bbbbbbbb-2", change))
			if p.f.count(func() int { return len(p.f.restored) }) != 0 || p.f.runs() != 2 {
				t.Fatalf("restored %v", p.f.restored)
			}
			if said := p.said("ForkRefused"); !strings.Contains(said, why) {
				t.Fatalf("%q", said)
			}
		})
	}
	// Unnamed, a service account is "default".
	p := forking(t)
	if why := p.notOwned(context.Background(), replica("a", "1", func(q *corev1.Pod) { q.Spec.ServiceAccountName = "default" })); why != "" {
		t.Fatal(why)
	}
}

func TestACopyThatHasBeenReadyIsNotMadeAnewForFailingLater(t *testing.T) {
	p := forking(t)
	p.create(t, replica("web-a", "aaaaaaaa-1"))
	eventually(t, func() bool { return p.captures() == 1 })
	p.Forking.Patience = 200 * time.Millisecond
	p.create(t, replica("web-b", "bbbbbbbb-2"))
	isReady := func() bool {
		q, _ := p.GetPod(context.Background(), "default", "web-b")
		return q.Status.ContainerStatuses[0].Ready
	}
	eventually(t, isReady)
	p.f.set(func() { p.f.probe = func([]string) (int, error) { return 1, nil } })
	eventually(t, func() bool { return !isReady() })
	time.Sleep(300 * time.Millisecond)
	if p.f.runs() != 1 || p.f.count(func() int { return len(p.f.dropped) }) != 0 {
		t.Fatalf("ran %d, dropped %v", p.f.runs(), p.f.dropped)
	}
}

func TestAPodThatStartedLongAgoIsNotCaptured(t *testing.T) {
	p := forking(t)
	p.now = func() time.Time { return time.Now().Add(captureWithin + time.Minute) }
	p.create(t, replica("web-a", "aaaaaaaa-1"))
	eventually(t, func() bool {
		q, _ := p.GetPod(context.Background(), "default", "web-a")
		return q.Status.ContainerStatuses[0].Ready
	})
	time.Sleep(30 * time.Millisecond)
	if p.captures() != 0 {
		t.Fatal("captured")
	}
}

// What it has served and kept since it was Ready would be given to every copy.
func TestAPodThatWasReadyBeforeARestartIsNotCaptured(t *testing.T) {
	p := forking(t)
	q := replica("web-a", "aaaaaaaa-1")
	q.Spec.NodeName = "virtax"
	q.Status = status(q, virtax.State{Running: true, Address: "10.1.0.5"})
	setReady(&q.Status, true)
	p.original(q)
	labels := forkOf(q, q, "net1").Labels()
	p.f.set(func() { p.f.ran = []virtax.Workload{{Name: MachineName(q), Labels: labels}} })
	eventually(t, func() bool { s, _ := p.f.States(context.Background()); return len(s) == 1 })
	if err := p.Recover(context.Background(), "virtax", []corev1.Pod{*q}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.DeletePod(context.Background(), q) })
	time.Sleep(50 * time.Millisecond)
	if p.captures() != 0 {
		t.Fatal("captured")
	}
}

func withAfterFork(command string) func(*corev1.Pod) {
	return func(q *corev1.Pod) { q.Annotations[AfterForkAnnotation] = command }
}

// hooks counts the after-fork commands run, and answers them with code.
func hooks(p *forked, code int) *atomic.Int32 {
	n := new(atomic.Int32)
	p.f.set(func() {
		p.f.probe = func(args []string) (int, error) {
			if len(args) == 3 && args[0] == "/bin/sh" && args[1] == "-c" {
				n.Add(1)
				return code, nil
			}
			return 0, nil
		}
	})
	return n
}

func TestACopyRunsItsAfterForkCommandBeforeItIsReady(t *testing.T) {
	p := forking(t)
	ran := hooks(p, 0)
	p.create(t, replica("web-a", "aaaaaaaa-1", withAfterFork("kill -USR1 1")))
	eventually(t, func() bool { return p.captures() == 1 })
	if n := int(ran.Load()); n != 0 {
		t.Fatalf("run in the pod that was captured: %d", n)
	}
	p.create(t, replica("web-b", "bbbbbbbb-2", withAfterFork("kill -USR1 1")))
	eventually(t, func() bool {
		q, _ := p.GetPod(context.Background(), "default", "web-b")
		return q.Status.ContainerStatuses[0].Ready
	})
	if n := int(ran.Load()); n != 1 {
		t.Fatalf("run %d times", n)
	}
	if said := p.said("AfterForkRan"); !strings.Contains(said, "web-b") {
		t.Fatalf("%q", said)
	}
	// Once Ready, it is not run again.
	time.Sleep(20 * time.Millisecond)
	if n := int(ran.Load()); n != 1 {
		t.Fatalf("run %d times", n)
	}
}

func TestACopyWhoseAfterForkCommandFailsIsNotReadyAndIsMadeAnew(t *testing.T) {
	p := forking(t)
	p.create(t, replica("web-a", "aaaaaaaa-1", withAfterFork("false")))
	eventually(t, func() bool { return p.captures() == 1 })
	ran := hooks(p, 1)
	p.Forking.Patience = 100 * time.Millisecond
	p.create(t, replica("web-b", "bbbbbbbb-2", withAfterFork("false")))
	isReady := func() bool {
		q, _ := p.GetPod(context.Background(), "default", "web-b")
		return q.Status.ContainerStatuses[0].Ready
	}
	eventually(t, func() bool { return int(ran.Load()) >= 2 })
	if isReady() {
		t.Fatal("Ready although its after-fork command failed")
	}
	if p.f.count(func() int { return strings.Count(strings.Join(p.events, "\n"), "AfterForkFailed") }) != 1 {
		t.Fatalf("said %v", p.events)
	}
	// Never Ready, it is made anew from its image and its point is dropped.
	eventually(t, func() bool { return p.f.runs() == 2 })
	if p.f.count(func() int { return len(p.f.dropped) }) != 1 {
		t.Fatalf("dropped %v", p.f.dropped)
	}
}

func TestACopyWithoutAnAfterForkCommandIsReadyAsBefore(t *testing.T) {
	p := forking(t)
	ran := hooks(p, 1)
	p.create(t, replica("web-a", "aaaaaaaa-1"))
	eventually(t, func() bool { return p.captures() == 1 })
	p.create(t, replica("web-b", "bbbbbbbb-2"))
	eventually(t, func() bool {
		q, _ := p.GetPod(context.Background(), "default", "web-b")
		return q.Status.ContainerStatuses[0].Ready
	})
	if n := int(ran.Load()); n != 0 {
		t.Fatalf("run %d times", n)
	}
}
