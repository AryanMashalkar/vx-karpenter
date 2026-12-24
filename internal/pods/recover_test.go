package pods

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/virtual-kubelet/virtual-kubelet/node/api"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
)

// published is a pod as the API server has it, with the status an earlier run gave it.
func published(name, uid string, state corev1.ContainerState, phase corev1.PodPhase, ready bool) corev1.Pod {
	q := pod()
	q.Name, q.UID, q.Spec.NodeName = name, types.UID(uid), "virtax"
	q.Spec.RestartPolicy = corev1.RestartPolicyAlways
	q.Status = corev1.PodStatus{Phase: phase, PodIP: "10.1.0.5", StartTime: &metav1.Time{Time: time.Unix(1000, 0)},
		ContainerStatuses: []corev1.ContainerStatus{{Name: "c", Ready: ready, State: state, RestartCount: 2}}}
	return *q
}

var up = corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Unix(1000, 0)}}

func TestAfterARestartRunningPodsStayRunningAndReady(t *testing.T) {
	p, f, told := setup(t)
	ctx := context.Background()
	joined := make(chan string, 10)
	p.Join = func(_ context.Context, machine, _ string) error { joined <- machine; return nil }
	f.states = []virtax.State{{Name: "default-web-11111111", Running: true, Address: "10.1.0.5", Ours: true,
		Labels: map[string]string{"namespace": "default", "pod": "web", "uid": "11111111"}}}
	elsewhere := published("other", "33333333", up, corev1.PodRunning, true)
	elsewhere.Spec.NodeName = "node-1"
	if err := p.Recover(ctx, "virtax", []corev1.Pod{published("web", "11111111", up, corev1.PodRunning, true), elsewhere}); err != nil {
		t.Fatal(err)
	}
	// virtual-kubelet finds it, so it is not created again.
	got, err := p.GetPod(ctx, "default", "web")
	if err != nil || got.Status.Phase != corev1.PodRunning || !got.Status.ContainerStatuses[0].Ready {
		t.Fatal(got, err)
	}
	if _, err := p.GetPod(ctx, "default", "other"); err == nil {
		t.Fatal("another node's pod")
	}
	if all, _ := p.GetPods(ctx); len(all) != 1 {
		t.Fatal(all)
	}
	p.Sync(ctx)
	if q := told(); q != nil {
		c := q.Status.ContainerStatuses[0]
		if q.Status.Phase != corev1.PodRunning || !c.Ready || c.RestartCount != 2 || c.State.Running.StartedAt.Unix() != 1000 || q.Status.StartTime.Unix() != 1000 {
			t.Fatalf("%+v", q.Status)
		}
	}
	select {
	case m := <-joined:
		if m != "default-web-11111111" {
			t.Fatal(m)
		}
	case <-time.After(time.Second):
		t.Fatal("not joined to the Services again")
	}
	if f.runs() != 0 {
		t.Fatal("made again")
	}
}

func TestAfterARestartAJobIsNotRunAgainAndFinishedMachinesAreRemoved(t *testing.T) {
	p, f, _ := setup(t)
	ctx := context.Background()
	done := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}
	waiting := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}
	restarting := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: restartingReason}}
	listed := []corev1.Pod{
		published("done", "1", done, corev1.PodSucceeded, false),      // its machine went
		published("left", "2", done, corev1.PodFailed, false),         // its machine did not
		published("ran", "3", up, corev1.PodRunning, true),            // running, its machine is not listed
		published("new", "4", waiting, corev1.PodPending, false),      // never made
		published("again", "5", restarting, corev1.PodRunning, false), // between two machines
	}
	f.states = []virtax.State{{Name: "default-left-2", Ours: true, Labels: map[string]string{"namespace": "default", "pod": "left", "uid": "2"}}}
	f.owned = map[string]string{"default-left-2": "2"}
	if err := p.Recover(ctx, "virtax", listed); err != nil {
		t.Fatal(err)
	}
	for name, known := range map[string]bool{"done": true, "left": true, "ran": true, "new": false, "again": false} {
		if _, err := p.GetPod(ctx, "default", name); (err == nil) != known {
			t.Errorf("%s: known %v", name, err == nil)
		}
	}
	f.logsGone = true
	_, err := p.GetContainerLogs(ctx, "default", "done", "c", api.ContainerLogOpts{})
	if err == nil || !strings.Contains(err.Error(), "restarted") {
		t.Error(err)
	}
	if err := p.Collect(ctx, "virtax", func(context.Context) ([]corev1.Pod, error) { return listed, nil }); err != nil {
		t.Fatal(err)
	}
	if got := f.deletes(); len(got) != 1 || got[0] != "default-left-2" {
		t.Fatal(got)
	}
}

// virtual-kubelet says where to tell of changes only once it runs: what was seen to change before must still reach it.
func TestWhatChangedBeforeVirtualKubeletListenedIsToldToIt(t *testing.T) {
	f := &fake{}
	p := New(f, "net1", claims{})
	ctx := context.Background()
	f.states = []virtax.State{{Name: "default-web-11111111", Ended: true, ExitCode: 3, Ours: true}}
	if err := p.Recover(ctx, "virtax", []corev1.Pod{published("web", "11111111", up, corev1.PodRunning, true)}); err != nil {
		t.Fatal(err)
	}
	p.Sync(ctx)
	told := make(chan *corev1.Pod, 10)
	p.NotifyPods(ctx, func(q *corev1.Pod) { told <- q })
	select {
	case q := <-told:
		if q.Status.Phase != corev1.PodFailed {
			t.Fatal(q.Status.Phase)
		}
	case <-time.After(time.Second):
		t.Fatal("never told")
	}
}
