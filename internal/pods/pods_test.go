package pods

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilexec "k8s.io/client-go/util/exec"

	"github.com/virtual-kubelet/virtual-kubelet/node/api"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
)

type fake struct {
	ran       []virtax.Workload
	states    []virtax.State
	deleted   []string
	discarded []string
	exit      *int32
	logs      string
}

func (f *fake) Exit(context.Context, string) (int32, bool, error) {
	if f.exit == nil {
		return 0, false, nil
	}
	return *f.exit, true, nil
}

func (f *fake) Run(_ context.Context, w virtax.Workload) error { f.ran = append(f.ran, w); return nil }
func (f *fake) States(context.Context) ([]virtax.State, error) { return f.states, nil }
func (f *fake) Delete(_ context.Context, n string) error {
	f.deleted = append(f.deleted, n)
	return nil
}
func (f *fake) Logs(context.Context, string, bool, int) (io.ReadCloser, error) {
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
	f.states = []virtax.State{{Name: "default-old-1", Running: true, Labels: map[string]string{"namespace": "default", "pod": "old", "uid": "1"}}}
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

func TestAPodWaitsForItsClaimToBeBound(t *testing.T) {
	p, f, told := setup(t)
	if err := p.CreatePod(context.Background(), withClaim("other")); err == nil || len(f.ran) != 0 || told() != nil {
		t.Fatalf("err %v, ran %d", err, len(f.ran))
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
	f.discarded = append(f.discarded, n)
	return nil
}

func (f *fake) Exec(_ context.Context, name string, c virtax.Command) (int, error) {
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
