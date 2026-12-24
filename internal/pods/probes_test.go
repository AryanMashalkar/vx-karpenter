package pods

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/virtual-kubelet/virtual-kubelet/node/api"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
)

const machine = "default-web-0b1c2d3e"

// probed runs a pod whose machine is up, with probe times a thousand times shorter.
func probed(t *testing.T, change func(*corev1.Pod), prepare func(*fake)) (*Provider, *fake) {
	f := &fake{states: []virtax.State{{Name: machine, Running: true, Address: "10.1.0.5"}}}
	if prepare != nil {
		prepare(f)
	}
	p := New(f, "net1", claims{})
	p.Retry, p.second = time.Millisecond, time.Millisecond
	q := pod()
	q.Spec.RestartPolicy = corev1.RestartPolicyAlways
	change(q)
	if err := p.CreatePod(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			p.Sync(ctx)
			time.Sleep(time.Millisecond)
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		p.DeletePod(context.Background(), q)
	})
	return p, f
}

func state(p *Provider) (corev1.PodStatus, corev1.ContainerStatus) {
	q, err := p.GetPod(context.Background(), "default", "web")
	if err != nil || len(q.Status.ContainerStatuses) == 0 {
		return corev1.PodStatus{}, corev1.ContainerStatus{}
	}
	return q.Status, q.Status.ContainerStatuses[0]
}

func ready(p *Provider) bool {
	s, c := state(p)
	for _, condition := range s.Conditions {
		if condition.Type == corev1.PodReady {
			return c.Ready && condition.Status == corev1.ConditionTrue
		}
	}
	return false
}

func command(args ...string) *corev1.Probe {
	return &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: args}}, PeriodSeconds: 1, FailureThreshold: 3, SuccessThreshold: 1, TimeoutSeconds: 100}
}

func TestAPodIsReadyOnlyWhileItsReadinessProbePasses(t *testing.T) {
	code := 1
	p, f := probed(t, func(q *corev1.Pod) { q.Spec.Containers[0].ReadinessProbe = command("test", "-f", "/ok") },
		func(f *fake) { f.probe = func([]string) (int, error) { return code, nil } })
	eventually(t, func() bool { s, _ := state(p); return s.Phase == corev1.PodRunning })
	time.Sleep(20 * time.Millisecond)
	if ready(p) {
		t.Fatal("ready before the probe passed")
	}
	f.set(func() { f.probe = func([]string) (int, error) { return 0, nil } })
	eventually(t, func() bool { return ready(p) })
	// While virtax cannot be reached nothing is known against the pod.
	f.set(func() { f.listFails, f.probe = true, func([]string) (int, error) { return 0, io.EOF } })
	time.Sleep(30 * time.Millisecond)
	if !ready(p) {
		t.Fatal("unready because virtax could not be reached")
	}
	f.set(func() { f.listFails, f.probe = false, func([]string) (int, error) { return 1, nil } })
	eventually(t, func() bool { return !ready(p) })
	if _, c := state(p); c.RestartCount != 0 || len(f.deletes()) != 0 {
		t.Fatal("a readiness probe restarted the pod")
	}
}

func TestAProbeWaitsItsDelay(t *testing.T) {
	p, _ := probed(t, func(q *corev1.Pod) {
		probe := command("true")
		probe.InitialDelaySeconds = 100000
		q.Spec.Containers[0].ReadinessProbe = probe
	}, func(f *fake) { f.probe = func([]string) (int, error) { t.Error("probed too soon"); return 0, nil } })
	time.Sleep(30 * time.Millisecond)
	if ready(p) {
		t.Fatal("ready")
	}
}

// web answers one request on each connection with the status of the path.
func web(address string, port uint32) (net.Conn, error) {
	if address != "10.1.0.5" || port != 8080 {
		return nil, io.ErrClosedPipe
	}
	ours, theirs := net.Pipe()
	go func() {
		defer theirs.Close()
		r, err := http.ReadRequest(bufio.NewReader(theirs))
		if err != nil {
			return
		}
		code := "500 No"
		if r.URL.Path == "/healthz" && r.Header.Get("X-A") == "b" {
			code = "200 OK"
		}
		io.Copy(theirs, strings.NewReader("HTTP/1.1 "+code+"\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"))
	}()
	return ours, nil
}

func TestHTTPAndTCPProbesConnectToThePodsAddress(t *testing.T) {
	get := func(path string, port intstr.IntOrString) *corev1.Probe {
		probe := command()
		probe.ProbeHandler = corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: path, Port: port, HTTPHeaders: []corev1.HTTPHeader{{Name: "X-A", Value: "b"}}}}
		return probe
	}
	tcp := func(port int) *corev1.Probe {
		probe := command()
		probe.ProbeHandler = corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt(port)}}
		return probe
	}
	for name, c := range map[string]struct {
		probe *corev1.Probe
		ready bool
	}{
		"get":         {get("/healthz", intstr.FromInt(8080)), true},
		"named port":  {get("healthz", intstr.FromString("http")), true},
		"get refused": {get("/broken", intstr.FromInt(8080)), false},
		"tcp":         {tcp(8080), true},
		"tcp no one":  {tcp(81), false},
	} {
		t.Run(name, func(t *testing.T) {
			p, _ := probed(t, func(q *corev1.Pod) {
				q.Spec.Containers[0].Ports = []corev1.ContainerPort{{Name: "http", ContainerPort: 8080}}
				q.Spec.Containers[0].ReadinessProbe = c.probe
			}, func(f *fake) { f.listening = web })
			if c.ready {
				eventually(t, func() bool { return ready(p) })
				return
			}
			time.Sleep(30 * time.Millisecond)
			if ready(p) {
				t.Fatal("ready")
			}
		})
	}
}

func TestAFailedLivenessProbeMakesTheMachineAnew(t *testing.T) {
	p, f := probed(t, func(q *corev1.Pod) { q.Spec.Containers[0].LivenessProbe = command("healthy") },
		func(f *fake) { f.probe = func([]string) (int, error) { return 0, nil } })
	time.Sleep(30 * time.Millisecond)
	if _, c := state(p); c.RestartCount != 0 || !c.Ready {
		t.Fatalf("a healthy pod: %+v", c)
	}
	failures := 0
	f.set(func() {
		f.probe = func([]string) (int, error) {
			if failures++; failures <= 3 {
				return 1, nil
			}
			return 0, nil
		}
	})
	eventually(t, func() bool {
		_, c := state(p)
		return c.RestartCount == 1 && c.State.Running != nil && c.Ready
	})
	s, c := state(p)
	if s.Phase != corev1.PodRunning || c.LastTerminationState.Terminated == nil || !strings.Contains(c.LastTerminationState.Terminated.Message, "liveness") {
		t.Fatalf("%+v", c)
	}
	if got := f.deletes(); len(got) != 1 || got[0] != machine || f.runs() != 2 {
		t.Fatal(got, f.runs())
	}
}

func TestAFailedLivenessProbeFailsAPodThatIsNeverRestarted(t *testing.T) {
	p, f := probed(t, func(q *corev1.Pod) {
		q.Spec.RestartPolicy = corev1.RestartPolicyNever
		q.Spec.Containers[0].LivenessProbe = command("healthy")
	}, func(f *fake) { f.probe, f.logs = func([]string) (int, error) { return 1, nil }, "said\n" })
	eventually(t, func() bool { s, _ := state(p); return s.Phase == corev1.PodFailed })
	eventually(t, func() bool { return len(f.deletes()) == 1 })
	r, err := p.GetContainerLogs(context.Background(), "default", "web", "c", api.ContainerLogOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if all, _ := io.ReadAll(r); string(all) != "said\n" {
		t.Fatalf("logs %q", all)
	}
	if f.runs() != 1 {
		t.Fatal("made again")
	}
}

func TestProbesThatCannotBeRunAreRefused(t *testing.T) {
	grpc := &corev1.Probe{ProbeHandler: corev1.ProbeHandler{GRPC: &corev1.GRPCAction{Port: 1}}}
	for name, change := range map[string]func(*corev1.Container){
		"startupProbe": func(c *corev1.Container) { c.StartupProbe = command("true") },
		"grpc":         func(c *corev1.Container) { c.LivenessProbe = grpc },
		"host": func(c *corev1.Container) {
			c.ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Host: "elsewhere", Port: intstr.FromInt(1)}}}
		},
		"no port": func(c *corev1.Container) {
			c.ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromString("web")}}}
		},
	} {
		p, f, told := setup(t)
		q := pod()
		change(&q.Spec.Containers[0])
		p.CreatePod(context.Background(), q)
		if got := told(); len(f.ran) != 0 || got == nil || got.Status.Reason != "Unsupported" || got.Status.Message == "" {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// Sync copies a pod before it asks virtax: what it then reads must not undo what a probe has decided since.
func TestWhatWasReadBeforeAPodFailedItsProbeDoesNotBringItBack(t *testing.T) {
	p, _, _ := setup(t)
	ctx := context.Background()
	p.CreatePod(ctx, pod())
	up := virtax.State{Running: true}
	before, _ := p.GetPod(ctx, "default", "web")
	p.unhealthy("default/web", p.made["default/web"], "liveness probe failed")
	if err := p.update(ctx, before, up); err != nil {
		t.Fatal(err)
	}
	if s, _ := state(p); s.Phase != corev1.PodFailed {
		t.Fatal(s.Phase)
	}
}
