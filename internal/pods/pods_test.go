package pods

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	utilexec "k8s.io/client-go/util/exec"

	"github.com/virtual-kubelet/virtual-kubelet/node/api"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
)

type fake struct {
	ran       []virtax.Workload
	states    []virtax.State
	deleted   []string
	discarded []string
	graces    []time.Duration // of each delete
	exit      *int32
	logs      string

	mu          sync.Mutex
	owned       map[string]string // machines and boot disks there are, by name, with their pod's uid
	discardFail int               // how many discards fail
	hang        string            // the machine whose exit code is never answered
	deleteFail  int               // how many deletes fail
	listFails   bool              // the API cannot be reached
	logsGone    bool              // the machine whose logs are asked for is not there
	// probe, if set, answers commands run in a machine; listening, connections to its ports.
	probe     func(args []string) (int, error)
	listening func(address string, port uint32) (net.Conn, error)
}

func (f *fake) Dial(_ context.Context, _, address string, port uint32) (net.Conn, error) {
	f.mu.Lock()
	listening := f.listening
	f.mu.Unlock()
	if listening == nil {
		return nil, errors.New("nothing listens there")
	}
	return listening(address, port)
}

func (f *fake) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *fake) deletes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.deleted)
}

func (f *fake) runs() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.ran)
}

func (f *fake) Owned(context.Context) (map[string]string, error) { return f.owned, nil }

func (f *fake) Exit(ctx context.Context, name string) (int32, bool, error) {
	if name == f.hang {
		<-ctx.Done()
		return 0, false, ctx.Err()
	}
	if f.exit == nil {
		return 0, false, nil
	}
	return *f.exit, true, nil
}

func (f *fake) Run(_ context.Context, w virtax.Workload) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ran = append(f.ran, w)
	return nil
}
func (f *fake) States(context.Context) ([]virtax.State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listFails {
		return nil, errors.New("virtax cannot be reached")
	}
	return f.states, nil
}
func (f *fake) Delete(_ context.Context, n string, grace time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteFail > 0 {
		f.deleteFail--
		return errors.New("virtax cannot be reached")
	}
	f.deleted, f.graces = append(f.deleted, n), append(f.graces, grace)
	return nil
}
func (f *fake) Logs(context.Context, string, bool, int) (io.ReadCloser, error) {
	if f.logsGone {
		return nil, virtax.ErrNotFound
	}
	return io.NopCloser(strings.NewReader(f.logs)), nil
}

func pod() *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web", UID: "0b1c2d3e-aaaa"},
		Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever,
			Containers: []corev1.Container{{
				Name: "c", Image: "nginx:1.29", Command: []string{"nginx"}, Args: []string{"-g", "x"},
				Env: []corev1.EnvVar{{Name: "A", Value: "1"}},
				Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{
					corev1.ResourceCPU: resource.MustParse("1500m"), corev1.ResourceMemory: resource.MustParse("512Mi")}},
			}},
		},
	}
}

func setup(t *testing.T) (*Provider, *fake, func() *corev1.Pod) {
	f := &fake{}
	p := New(f, "net1", claims{"default/data": "dsk_7"})
	var last *corev1.Pod
	p.NotifyPods(context.Background(), func(q *corev1.Pod) { last = q })
	return p, f, func() *corev1.Pod { q := last; last = nil; return q }
}

func TestCreatePodRunsItsContainerAsAMachine(t *testing.T) {
	p, f, _ := setup(t)
	if err := p.CreatePod(context.Background(), pod()); err != nil {
		t.Fatal(err)
	}
	w := f.ran[0]
	if w.Name != "default-web-0b1c2d3e" || w.Image != "nginx:1.29" || w.Command[0] != "nginx" || w.Args[1] != "x" ||
		w.Env["A"] != "1" || w.CPUs != 2 || w.Memory != 512<<20 || w.Restart != virtax.Never || w.Network != "net1" ||
		w.Labels["namespace"] != "default" || w.Labels["pod"] != "web" {
		t.Fatalf("%+v", w)
	}
}

func TestStatusFollowsTheMachine(t *testing.T) {
	p, f, told := setup(t)
	ctx := context.Background()
	p.CreatePod(ctx, pod())
	name := "default-web-0b1c2d3e"

	f.states = []virtax.State{{Name: name, Running: true, Address: "10.1.0.5"}}
	p.Sync(ctx)
	got := told()
	if got == nil || got.Status.Phase != corev1.PodRunning || got.Status.PodIP != "10.1.0.5" || !got.Status.ContainerStatuses[0].Ready {
		t.Fatalf("running: %+v", got)
	}
	p.Sync(ctx)
	if told() != nil {
		t.Fatal("told again with nothing changed")
	}
	f.states = []virtax.State{{Name: name, Ended: true, ExitCode: 3}}
	p.Sync(ctx)
	got = told()
	if got == nil || got.Status.Phase != corev1.PodFailed || got.Status.ContainerStatuses[0].State.Terminated.ExitCode != 3 {
		t.Fatalf("ended: %+v", got)
	}
}

func TestPodWithTwoContainersFailsWithTheReason(t *testing.T) {
	p, f, told := setup(t)
	two := pod()
	two.Spec.Containers = append(two.Spec.Containers, corev1.Container{Name: "d", Image: "x"})
	if err := p.CreatePod(context.Background(), two); err != nil {
		t.Fatal(err)
	}
	got := told()
	if len(f.ran) != 0 || got == nil || got.Status.Phase != corev1.PodFailed || got.Status.Reason != "Unsupported" {
		t.Fatalf("ran %d, told %+v", len(f.ran), got)
	}
}

func TestDeletePodRemovesTheMachine(t *testing.T) {
	p, f, told := setup(t)
	ctx := context.Background()
	p.CreatePod(ctx, pod())
	if err := p.DeletePod(ctx, pod()); err != nil {
		t.Fatal(err)
	}
	got := told()
	if f.deleted[0] != "default-web-0b1c2d3e" || got == nil || got.Status.ContainerStatuses[0].State.Terminated == nil {
		t.Fatalf("deleted %v, told %+v", f.deleted, got)
	}
	if all, _ := p.GetPods(ctx); len(all) != 0 {
		t.Fatalf("still has %d", len(all))
	}
}

func TestMachinesLeftByAnEarlierRunAreListed(t *testing.T) {
	p, f, _ := setup(t)
	f.states = []virtax.State{{Name: "default-old-1", Running: true, Ours: true, Labels: map[string]string{"namespace": "default", "pod": "old", "uid": "1"}}}
	all, err := p.GetPods(context.Background())
	if err != nil || len(all) != 1 || all[0].Name != "old" || all[0].Namespace != "default" || all[0].UID != "1" {
		t.Fatalf("%v %v", all, err)
	}
}

func TestAFinishedJobReportsItsCodeKeepsItsLogsAndFreesItsMachine(t *testing.T) {
	p, f, told := setup(t)
	ctx := context.Background()
	p.CreatePod(ctx, pod())
	told()
	f.states = []virtax.State{{Name: "default-web-0b1c2d3e", Running: true}}
	f.exit, f.logs = new(int32(3)), "hello\n"
	p.Sync(ctx)
	got := told()
	if got == nil || got.Status.Phase != corev1.PodFailed || got.Status.ContainerStatuses[0].State.Terminated.ExitCode != 3 {
		t.Fatalf("%+v", got)
	}
	// Its program is over and synced: no reason to wait while it is asked to stop.
	if len(f.discarded) != 1 {
		t.Fatalf("machine not freed: %v %v", f.discarded, f.deleted)
	}
	f.logs = ""
	r, err := p.GetContainerLogs(ctx, "default", "web", "c", api.ContainerLogOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if all, _ := io.ReadAll(r); string(all) != "hello\n" {
		t.Fatalf("logs %q", all)
	}
	p.Sync(ctx)
	if told() != nil {
		t.Fatal("told again after it finished")
	}
}

func TestAMachineThatStoppedWithoutACodeIsNotCalledASuccess(t *testing.T) {
	p, f, told := setup(t)
	ctx := context.Background()
	p.CreatePod(ctx, pod())
	told()
	f.states = []virtax.State{{Name: "default-web-0b1c2d3e", Ended: true, NoCode: true}}
	p.Sync(ctx)
	got := told()
	if got == nil || got.Status.Phase != corev1.PodFailed || got.Status.ContainerStatuses[0].State.Terminated.Reason != "ExitCodeUnknown" {
		t.Fatalf("%+v", got)
	}
}

type claims map[string]string

func (c claims) Disk(_ context.Context, namespace, claim string) (string, error) {
	if d, ok := c[namespace+"/"+claim]; ok {
		return d, nil
	}
	return "", errors.New("claim is not bound yet")
}

func withClaim(claim string) *corev1.Pod {
	p := pod()
	p.Spec.Volumes = []corev1.Volume{{Name: "d", VolumeSource: corev1.VolumeSource{
		PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}}}}
	p.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "d", MountPath: "/data"}}
	return p
}

func TestAClaimedVolumeIsMountedInThePodsMachine(t *testing.T) {
	p, f, _ := setup(t)
	if err := p.CreatePod(context.Background(), withClaim("data")); err != nil {
		t.Fatal(err)
	}
	if len(f.ran) != 1 || len(f.ran[0].Disks) != 1 || f.ran[0].Disks[0] != (virtax.Mount{Disk: "dsk_7", At: "/data"}) {
		t.Fatalf("%+v", f.ran)
	}
}

// Claims that are bound only later.
type later struct {
	mu    sync.Mutex
	disks claims
}

func (l *later) Disk(ctx context.Context, namespace, claim string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.disks.Disk(ctx, namespace, claim)
}

func TestAPodWaitsForItsClaimToBeBound(t *testing.T) {
	f, bound := &fake{}, &later{disks: claims{}}
	p := New(f, "net1", bound)
	p.Retry = time.Millisecond
	told := make(chan *corev1.Pod, 1000)
	p.NotifyPods(context.Background(), func(q *corev1.Pod) { told <- q })
	// A job that never restarts would be Failed for good if this were an error.
	if err := p.CreatePod(context.Background(), withClaim("data")); err != nil {
		t.Fatal(err)
	}
	got := <-told
	if got.Status.Phase != corev1.PodPending || !strings.Contains(got.Status.ContainerStatuses[0].State.Waiting.Message, "not bound") || f.runs() != 0 {
		t.Fatalf("%+v, ran %d", got.Status, f.runs())
	}
	if q, err := p.GetPod(context.Background(), "default", "web"); err != nil || q.Status.Phase != corev1.PodPending {
		t.Fatal(q, err)
	}
	bound.mu.Lock()
	bound.disks["default/data"] = "dsk_7"
	bound.mu.Unlock()
	eventually(t, func() bool { return f.runs() == 1 })
}

func TestAPodDeletedWhileItWaitsIsNeverRun(t *testing.T) {
	f, bound := &fake{}, &later{disks: claims{}}
	p := New(f, "net1", bound)
	p.Retry = time.Millisecond
	p.CreatePod(context.Background(), withClaim("data"))
	if err := p.DeletePod(context.Background(), withClaim("data")); err != nil {
		t.Fatal(err)
	}
	bound.mu.Lock()
	bound.disks["default/data"] = "dsk_7"
	bound.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	if f.runs() != 0 {
		t.Fatal("ran after it was deleted")
	}
}

func TestAPartOfAVolumeIsNotSupported(t *testing.T) {
	p, f, told := setup(t)
	pod := withClaim("data")
	pod.Spec.Containers[0].VolumeMounts[0].SubPath = "a"
	p.CreatePod(context.Background(), pod)
	if got := told(); len(f.ran) != 0 || got == nil || got.Status.Reason != "Unsupported" {
		t.Fatalf("%+v", got)
	}
}

func (f *fake) Discard(_ context.Context, n string) error {
	if f.discardFail > 0 {
		f.discardFail--
		return errors.New("the disk is still held")
	}
	f.discarded = append(f.discarded, n)
	return nil
}

func (f *fake) Exec(_ context.Context, name string, c virtax.Command) (int, error) {
	f.mu.Lock()
	probe := f.probe
	f.mu.Unlock()
	if probe != nil {
		return probe(c.Args)
	}
	f.ran = append(f.ran, virtax.Workload{Name: name, Command: c.Args})
	io.WriteString(c.Stdout, "out")
	return len(c.Args) - 1, nil
}

type attach struct{ out bytes.Buffer }

func (a *attach) Stdin() io.Reader            { return nil }
func (a *attach) Stdout() io.WriteCloser      { return nopCloser{&a.out} }
func (a *attach) Stderr() io.WriteCloser      { return nil }
func (a *attach) TTY() bool                   { return true }
func (a *attach) Resize() <-chan api.TermSize { return nil }

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

func TestExecRunsInThePodsMachineAndSaysHowItEnded(t *testing.T) {
	p, f, _ := setup(t)
	ctx := context.Background()
	p.CreatePod(ctx, pod())
	io1 := &attach{}
	if err := p.RunInContainer(ctx, "default", "web", "c", []string{"true"}, io1); err != nil || io1.out.String() != "out" {
		t.Fatal(err, io1.out.String())
	}
	err := p.RunInContainer(ctx, "default", "web", "c", []string{"a", "b", "c"}, &attach{})
	var exit utilexec.CodeExitError
	if !errors.As(err, &exit) || exit.Code != 2 || f.ran[len(f.ran)-1].Name != "default-web-0b1c2d3e" {
		t.Fatal(err, f.ran)
	}
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	for range 2000 {
		if ok() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("never happened")
}

func TestAFinishedJobIsReportedEvenWhenItsMachineCannotBeRemovedYet(t *testing.T) {
	p, f, told := setup(t)
	ctx := context.Background()
	p.CreatePod(ctx, pod())
	told()
	f.states = []virtax.State{{Name: "default-web-0b1c2d3e", Running: true}}
	f.exit, f.logs, f.discardFail = new(int32(0)), "hello\n", 1
	p.Sync(ctx)
	if got := told(); got == nil || got.Status.Phase != corev1.PodSucceeded {
		t.Fatalf("%+v", got)
	}
	// The machine went, its disk did not.
	f.states, f.logs = nil, ""
	if err := p.Sync(ctx); err != nil || len(f.discarded) != 1 {
		t.Fatal(err, f.discarded)
	}
	r, _ := p.GetContainerLogs(ctx, "default", "web", "c", api.ContainerLogOpts{})
	if all, _ := io.ReadAll(r); string(all) != "hello\n" {
		t.Fatalf("logs %q", all)
	}
	p.Sync(ctx)
	if told() != nil || len(f.discarded) != 1 {
		t.Fatal("done twice", f.discarded)
	}
}

// A machine can be missing from a list for a moment, as while its worker restarts. Only one that stays away is lost,
// and even then it is not torn down: it may yet come back with what it holds.
func TestAPodWhoseMachineStaysAwayFailsAndItsMachineIsNotForced(t *testing.T) {
	p, f, told := setup(t)
	if p.LostAfter != time.Minute {
		t.Fatal("lost after", p.LostAfter)
	}
	now := time.Now()
	p.now = func() time.Time { return now }
	ctx := context.Background()
	p.CreatePod(ctx, pod())
	told()
	up := []virtax.State{{Name: "default-web-0b1c2d3e", Running: true}}
	f.states = up
	p.Sync(ctx)
	told()
	// Many looks in a few seconds are nothing, and nor are two misses with a sighting between.
	f.states = nil
	for range 100 {
		p.Sync(ctx)
		now = now.Add(100 * time.Millisecond)
	}
	f.states = up
	p.Sync(ctx)
	f.states = nil
	p.Sync(ctx)
	now = now.Add(59 * time.Second)
	p.Sync(ctx)
	// Nor is the time virtax could not be asked.
	f.listFails = true
	p.Sync(ctx)
	f.listFails = false
	now = now.Add(time.Hour)
	p.Sync(ctx)
	if got := told(); got != nil {
		t.Fatalf("too soon: %+v", got.Status)
	}
	now = now.Add(time.Minute)
	p.Sync(ctx)
	if got := told(); got == nil || got.Status.Phase != corev1.PodFailed || got.Status.Reason != "MachineLost" {
		t.Fatalf("%+v", got)
	}
	p.Sync(ctx)
	if len(f.discarded) != 0 || len(f.deleted) != 0 {
		t.Fatal("torn down", f.discarded, f.deleted)
	}
}

// virtual-kubelet calls a pod that is never restarted Failed for good when told of an error.
func TestAnEarlierPodThatCannotBeRemovedYetDoesNotFailTheNewOne(t *testing.T) {
	p, f, _ := setup(t)
	p.Retry = time.Millisecond
	ctx := context.Background()
	p.CreatePod(ctx, pod())
	f.set(func() { f.deleteFail = 3 })
	next := pod()
	next.UID = "22222222-cccc"
	if err := p.UpdatePod(ctx, next); err != nil {
		t.Fatal(err)
	}
	if q, err := p.GetPod(ctx, "default", "web"); err != nil || q.UID != next.UID || q.Status.Phase != corev1.PodPending {
		t.Fatal(q, err)
	}
	eventually(t, func() bool { return f.runs() == 2 })
	if got := f.deletes(); !slices.Equal(got, []string{"default-web-0b1c2d3e"}) {
		t.Fatal(got)
	}
}

func TestOneHungCallDoesNotFreezeTheOtherPods(t *testing.T) {
	p, f, _ := setup(t)
	p.Timeout = 10 * time.Millisecond
	ctx := context.Background()
	p.CreatePod(ctx, pod())
	other := pod()
	other.Name, other.UID = "other", "99999999-bbbb"
	p.CreatePod(ctx, other)
	f.hang = "default-web-0b1c2d3e"
	f.states = []virtax.State{{Name: f.hang, Running: true}, {Name: "default-other-99999999", Running: true}}
	done := make(chan error)
	go func() { done <- p.Sync(ctx) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the hung call was not reported")
		}
	case <-time.After(time.Second):
		t.Fatal("still waiting")
	}
	if q, _ := p.GetPod(ctx, "default", "other"); q.Status.Phase != corev1.PodRunning {
		t.Fatal(q.Status.Phase)
	}
}

func TestAStatusReadForAnEarlierPodOfTheNameIsDropped(t *testing.T) {
	p, _, told := setup(t)
	ctx := context.Background()
	p.CreatePod(ctx, pod())
	old, _ := p.GetPod(ctx, "default", "web")
	next := pod()
	next.UID = "22222222-cccc"
	p.DeletePod(ctx, pod())
	p.CreatePod(ctx, next)
	told()
	if err := p.update(ctx, old, virtax.State{Running: true}); err != nil {
		t.Fatal(err)
	}
	q, _ := p.GetPod(ctx, "default", "web")
	if q.UID != next.UID || told() != nil {
		t.Fatalf("the earlier pod came back: %s", q.UID)
	}
}

func TestAPodMadeAgainUnderTheSameNameGetsItsOwnMachine(t *testing.T) {
	p, f, _ := setup(t)
	ctx := context.Background()
	p.CreatePod(ctx, pod())
	next := pod()
	next.UID = "22222222-cccc"
	// virtual-kubelet finds a pod of the name, so it calls this and not CreatePod.
	if err := p.UpdatePod(ctx, next); err != nil {
		t.Fatal(err)
	}
	q, _ := p.GetPod(ctx, "default", "web")
	if q.UID != next.UID || !slices.Equal(f.deleted, []string{"default-web-0b1c2d3e"}) || f.ran[1].Name != "default-web-22222222" {
		t.Fatal(q.UID, f.deleted, f.ran)
	}
}

func TestMachinesAndDisksNoPodHasAreRemoved(t *testing.T) {
	p, f, _ := setup(t)
	ctx := context.Background()
	p.CreatePod(ctx, pod())
	api := func(name, uid, node string, phase corev1.PodPhase) corev1.Pod {
		q := pod()
		q.Name, q.UID, q.Spec.NodeName, q.Status.Phase = name, types.UID(uid), node, phase
		return *q
	}
	f.owned = map[string]string{
		"default-web-0b1c2d3e": "0b1c2d3e-aaaa", // known and wanted
		"default-gone-1":       "1",             // its pod is no more
		"default-made-2":       "2",             // being made: the pod is there
		"default-done-3":       "3",             // finished before a restart
		"default-done-4":       "4",             // finished on another node
		"unlabelled":           "",
	}
	listed := []corev1.Pod{
		api("web", "0b1c2d3e-aaaa", "virtax", corev1.PodRunning),
		api("made", "2", "virtax", corev1.PodPending),
		api("done", "3", "virtax", corev1.PodSucceeded),
		api("done", "4", "other", corev1.PodSucceeded),
	}
	if err := p.Collect(ctx, "virtax", func(context.Context) ([]corev1.Pod, error) { return listed, nil }); err != nil {
		t.Fatal(err)
	}
	slices.Sort(f.deleted)
	if !slices.Equal(f.deleted, []string{"default-done-3", "default-gone-1"}) {
		t.Fatal(f.deleted)
	}
	f.deleted = nil
	if err := p.Collect(ctx, "virtax", func(context.Context) ([]corev1.Pod, error) { return nil, errors.New("no API server") }); err == nil || len(f.deleted) != 0 {
		t.Fatal(err, f.deleted)
	}
}

func TestDeletingAnEarlierPodDoesNotStopTheNewOneStarting(t *testing.T) {
	f, bound := &fake{}, &later{disks: claims{}}
	p := New(f, "net1", bound)
	p.Retry = time.Millisecond
	ctx := context.Background()
	p.CreatePod(ctx, withClaim("data"))
	earlier := pod()
	earlier.UID = "11111111-zzzz"
	if err := p.DeletePod(ctx, earlier); err != nil {
		t.Fatal(err)
	}
	bound.mu.Lock()
	bound.disks["default/data"] = "dsk_7"
	bound.mu.Unlock()
	eventually(t, func() bool { return f.runs() == 1 })
}
