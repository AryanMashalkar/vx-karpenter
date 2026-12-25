package console

import (
	"context"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// A kind that could not be listed yet has not had its first read: what is found later is not new.
func TestFailedFirstReadIsNotARead(t *testing.T) {
	o := options()
	o.Started = t0
	a := NewAssembler(o)
	a.Assemble(Input{Unread: map[string]bool{"pods": true}}, t0.Add(time.Second))
	old := pod("vx-demo", "old", "n1", corev1.PodRunning, true, nil)
	old.CreationTimestamp = at(-3600)
	old.Status.ContainerStatuses[0].RestartCount = 0
	old.Status.ContainerStatuses[0].State.Running = nil
	old.Status.Conditions = nil
	m := a.Assemble(Input{Pods: []corev1.Pod{old}}, t0.Add(2*time.Second)).Pods[0].Marks
	if r, ok := m["running"]; ok {
		t.Errorf("an old pod was timed from the console's clock: %+v", r)
	}
}

// After a restart, Running is the latest start: no time from creation can be told.
func TestNoRunningTimeAfterARestart(t *testing.T) {
	in := Input{Pods: []corev1.Pod{pod("vx-demo", "a", "n1", corev1.PodRunning, true, nil)}} // two restarts
	p := NewAssembler(options()).Assemble(in, t0.Add(time.Minute)).Pods[0]
	if _, ok := p.Marks["running"]; ok {
		t.Errorf("running: %+v", p.Marks)
	}
	if _, ok := p.Marks["ready"]; ok {
		t.Errorf("ready: %+v", p.Marks)
	}
}

func TestStateTellsHowOftenItIsRead(t *testing.T) {
	o := options()
	o.Every = 2 * time.Second
	if got := NewAssembler(o).Assemble(Input{}, t0).Cluster.PollMillis; got != 2000 {
		t.Errorf("pollMs %d", got)
	}
}

func TestNewestEvents(t *testing.T) {
	// Three pages, oldest first as etcd gives them by name.
	n := 0
	got, err := newestEvents(context.Background(), func(_ context.Context, o metav1.ListOptions) (*corev1.EventList, error) {
		page := 0
		if o.Continue != "" {
			page, _ = strconv.Atoi(o.Continue)
		}
		l := &corev1.EventList{}
		for i := range 400 {
			n++
			l.Items = append(l.Items, corev1.Event{ObjectMeta: metav1.ObjectMeta{UID: types.UID(strconv.Itoa(page*400 + i))},
				InvolvedObject: corev1.ObjectReference{Kind: "Pod"}, LastTimestamp: at(float64(page*400 + i))})
		}
		l.Items = append(l.Items, corev1.Event{InvolvedObject: corev1.ObjectReference{Kind: "Secret"}, LastTimestamp: at(99999)})
		if page < 2 {
			l.Continue = strconv.Itoa(page + 1)
		}
		return l, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != keptRead {
		t.Fatalf("%d events", len(got))
	}
	newest := got[len(got)-1]
	if string(newest.UID) != "1199" || string(got[0].UID) != strconv.Itoa(1200-keptRead) {
		t.Errorf("kept %s to %s", got[0].UID, newest.UID)
	}
}

func TestCappedKeepsTheNewest(t *testing.T) {
	c := &capped{}
	io.WriteString(c, "old start\n")
	io.WriteString(c, strings.Repeat("x", mostShown))
	io.WriteString(c, "the end")
	got := c.String()
	if !strings.HasSuffix(got, "the end") || strings.Contains(got, "old start") || !strings.HasPrefix(got, "… (earlier output cut)") {
		t.Errorf("%q … %q", got[:40], got[len(got)-20:])
	}
	if len(got) > mostShown+40 {
		t.Errorf("%d bytes", len(got))
	}
}

func TestExecThatDoesNotEndKeepsItsOutput(t *testing.T) {
	f := newFixture(t)
	f.server.Timeout = 100 * time.Millisecond
	f.server.Exec = func(ctx context.Context, _, _ string, _ []string, out io.Writer) (int, error) {
		io.WriteString(out, "half way\n")
		<-ctx.Done()
		return 0, ctx.Err()
	}
	got, out := f.authed("POST", "/api/exec", `{"pod":"a","command":"sleep 100"}`)
	if got != 200 || !contains(out, "half way") || !contains(out, "did not end in time") || contains(out, `"code":0`) {
		t.Errorf("%d %s", got, out)
	}
}
