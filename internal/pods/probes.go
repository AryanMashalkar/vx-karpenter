package pods

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
)

// restartingReason is how a container waits between two machines, after its liveness probe failed.
const restartingReason = "Restarting"

// The longest wait before a machine that keeps failing its liveness probe is made again, in seconds.
const slowestRestart = 300

// badProbe says why a container's probes cannot be run, or nothing.
func badProbe(c corev1.Container) string {
	if c.StartupProbe != nil {
		return "startupProbe is not supported: use the initialDelaySeconds or failureThreshold of a livenessProbe"
	}
	for _, one := range []struct {
		name  string
		probe *corev1.Probe
	}{{"readinessProbe", c.ReadinessProbe}, {"livenessProbe", c.LivenessProbe}} {
		probe := one.probe
		if probe == nil {
			continue
		}
		switch {
		case probe.Exec != nil:
		case probe.HTTPGet != nil:
			if probe.HTTPGet.Host != "" {
				return one.name + ": httpGet.host is not supported, a probe asks the pod's machine"
			}
			if _, err := portOf(c, probe.HTTPGet.Port); err != nil {
				return one.name + ": " + err.Error()
			}
		case probe.TCPSocket != nil:
			if probe.TCPSocket.Host != "" {
				return one.name + ": tcpSocket.host is not supported, a probe asks the pod's machine"
			}
			if _, err := portOf(c, probe.TCPSocket.Port); err != nil {
				return one.name + ": " + err.Error()
			}
		default:
			return one.name + ": only exec, httpGet and tcpSocket probes are supported"
		}
	}
	return ""
}

func portOf(c corev1.Container, port intstr.IntOrString) (uint32, error) {
	number := port.IntValue()
	if port.Type == intstr.String {
		for _, p := range c.Ports {
			if p.Name == port.StrVal {
				return uint32(p.ContainerPort), nil
			}
		}
	}
	if number < 1 || number > 65535 {
		return 0, fmt.Errorf("the container has no port %q", port.String())
	}
	return uint32(number), nil
}

// check runs the probe once: nil when it passes.
func (p *Provider) check(ctx context.Context, pod *corev1.Pod, probe *corev1.Probe) error {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(max(1, probe.TimeoutSeconds))*p.second)
	defer cancel()
	name, c, address := MachineName(pod), pod.Spec.Containers[0], pod.Status.PodIP
	switch {
	case probe.Exec != nil:
		code, err := p.machines.Exec(ctx, name, virtax.Command{Args: probe.Exec.Command, Stdout: io.Discard, Stderr: io.Discard})
		if err == nil && code != 0 {
			err = fmt.Errorf("command ended with exit code %d", code)
		}
		return err
	case probe.TCPSocket != nil:
		port, err := portOf(c, probe.TCPSocket.Port)
		if err != nil {
			return err
		}
		conn, err := p.machines.Dial(ctx, name, address, port)
		if err != nil {
			return err
		}
		return conn.Close()
	}
	get := probe.HTTPGet
	port, err := portOf(c, get.Port)
	if err != nil {
		return err
	}
	scheme := "http"
	if get.Scheme == corev1.URISchemeHTTPS {
		scheme = "https"
	}
	url := scheme + "://" + net.JoinHostPort(address, strconv.Itoa(int(port))) + "/" + strings.TrimPrefix(get.Path, "/")
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	request.Header.Set("User-Agent", "kube-probe/virtax")
	for _, h := range get.HTTPHeaders {
		if strings.EqualFold(h.Name, "Host") {
			request.Host = h.Value
		} else {
			request.Header.Set(h.Name, h.Value)
		}
	}
	client := &http.Client{
		// As a kubelet: the certificate is not checked, and a redirect is itself a success.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				return p.machines.Dial(ctx, name, address, port)
			}},
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d", response.StatusCode)
	}
	return nil
}

// current gives the pod of that key while the machine made as number made is still its own.
func (p *Provider) current(k string, made uint64) *corev1.Pod {
	p.mu.Lock()
	defer p.mu.Unlock()
	pod, ok := p.pods[k]
	if _, starting := p.starting[k]; !ok || starting || p.made[k] != made || finished(pod) {
		return nil
	}
	return pod.DeepCopy()
}

// probe runs one of the pod's probes for as long as its machine lasts.
func (p *Provider) probe(k string, made uint64, probe *corev1.Probe, liveness bool) {
	period := time.Duration(probe.PeriodSeconds) * p.second
	if period <= 0 {
		period = 10 * p.second
	}
	successes, failures := int32(0), int32(0)
	for {
		pod := p.current(k, made)
		if pod == nil {
			return
		}
		// A hibernated machine answers nothing, and a probe must not count as that. Readiness stays as it was.
		if p.napping(pod.UID) {
			successes, failures = 0, 0
			time.Sleep(min(period, p.second))
			continue
		}
		var running *corev1.ContainerStateRunning
		if len(pod.Status.ContainerStatuses) > 0 {
			running = pod.Status.ContainerStatuses[0].State.Running
		}
		if running == nil || time.Since(running.StartedAt.Time) < time.Duration(probe.InitialDelaySeconds)*p.second {
			time.Sleep(min(period, p.second))
			successes, failures = 0, 0
			continue
		}
		err := p.check(context.Background(), pod, probe)
		// It may have gone to sleep while it was asked.
		if err != nil && p.napping(pod.UID) {
			continue
		}
		if err == nil {
			successes, failures = successes+1, 0
		} else {
			successes, failures = 0, failures+1
		}
		switch {
		case !liveness && successes >= max(1, probe.SuccessThreshold):
			// A copy is not Ready before its after-fork command has passed.
			if !p.afterForked(made, pod) {
				successes = 0
				break
			}
			p.setReadiness(k, made, true)
			p.warm(k, made)
		case failures >= max(1, probe.FailureThreshold) && p.reachable():
			// A virtax that cannot be reached fails every probe, and says nothing of the pod.
			if liveness {
				p.unhealthy(k, made, "liveness probe failed: "+err.Error())
				return
			}
			p.setReadiness(k, made, false)
		}
		time.Sleep(period)
	}
}

// reachable says whether virtax answers.
func (p *Provider) reachable() bool {
	ctx, cancel := context.WithTimeout(context.Background(), p.Timeout)
	defer cancel()
	_, err := p.machines.States(ctx)
	return err == nil
}

// setReady makes the status say whether the pod's container is ready.
func setReady(s *corev1.PodStatus, ready bool) {
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	if len(s.ContainerStatuses) > 0 {
		s.ContainerStatuses[0].Ready = ready
	}
	for i := range s.Conditions {
		if t := s.Conditions[i].Type; t == corev1.PodReady || t == corev1.ContainersReady {
			s.Conditions[i].Status = status
		}
	}
}

func (p *Provider) setReadiness(k string, made uint64, ready bool) {
	p.mu.Lock()
	pod, ok := p.pods[k]
	if _, copied := p.copyReady[made]; copied && ready {
		p.copyReady[made] = true
	}
	if !ok || p.made[k] != made || finished(pod) || len(pod.Status.ContainerStatuses) == 0 ||
		pod.Status.ContainerStatuses[0].State.Running == nil || pod.Status.ContainerStatuses[0].Ready == ready {
		p.mu.Unlock()
		return
	}
	pod = pod.DeepCopy()
	setReady(&pod.Status, ready)
	p.pods[k] = pod
	p.mu.Unlock()
	p.tell(pod)
}

// unhealthy acts on a failed liveness probe. A pod that may be restarted gets a new machine, made from its image as
// a new container would be; its volumes stay. One that may not has failed.
func (p *Provider) unhealthy(k string, made uint64, why string) {
	p.mu.Lock()
	pod, ok := p.pods[k]
	if _, starting := p.starting[k]; !ok || starting || p.made[k] != made || finished(pod) || len(pod.Status.ContainerStatuses) == 0 {
		p.mu.Unlock()
		return
	}
	pod = pod.DeepCopy()
	log.Printf("pod %s: %s", k, why)
	name := MachineName(pod)
	container := &pod.Status.ContainerStatuses[0]
	ended := &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "Error", Message: why, FinishedAt: metav1.Now()}
	if running := container.State.Running; running != nil {
		ended.StartedAt = running.StartedAt
	}
	if pod.Spec.RestartPolicy == corev1.RestartPolicyNever {
		pod.Status.Phase, pod.Status.Reason, pod.Status.Message = corev1.PodFailed, "Unhealthy", why
		container.State = corev1.ContainerState{Terminated: ended}
		setReady(&pod.Status, false)
		p.pods[k], p.leftover[name] = pod.DeepCopy(), true
		p.mu.Unlock()
		p.tell(pod)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		p.keepLogs(ctx, k, pod)
		// Should this fail, Collect removes it.
		if err := p.remove(pod)(ctx); err != nil {
			log.Printf("pod %s: %v", k, err)
		}
		return
	}
	container.RestartCount++
	container.LastTerminationState = corev1.ContainerState{Terminated: ended}
	container.State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: restartingReason, Message: why}}
	container.Started = new(false)
	pod.Status.PodIP, pod.Status.PodIPs = "", nil
	setReady(&pod.Status, false)
	var wait time.Duration
	if n := container.RestartCount; n > 1 {
		wait = time.Duration(min(10<<min(n-2, 5), slowestRestart)) * p.second
	}
	p.pods[k] = pod.DeepCopy()
	delete(p.missing, pod.UID)
	delete(p.naps, pod.UID)
	delete(p.seen, pod.UID)
	s, ctx := p.newStart(k, pod.UID)
	p.mu.Unlock()
	p.tell(pod)
	go p.retry(ctx, s, k, pod, p.remove(pod), wait)
}

// keepLogs reads what the pod's program wrote, before its machine goes.
func (p *Provider) keepLogs(ctx context.Context, k string, pod *corev1.Pod) {
	r, err := p.machines.Logs(ctx, MachineName(pod), false, 0)
	if err != nil {
		log.Printf("pod %s: reading its logs: %v", k, err)
		return
	}
	defer r.Close()
	all, err := io.ReadAll(r)
	if err != nil {
		log.Printf("pod %s: reading its logs: %v", k, err)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if known, ok := p.pods[k]; ok && known.UID == pod.UID {
		p.logs[k] = string(all)
	}
}

// remove gives what removes the pod's machine, asking it to stop first.
func (p *Provider) remove(pod *corev1.Pod) func(context.Context) error {
	name, grace := MachineName(pod), graceOf(pod)
	return func(ctx context.Context) error {
		if err := p.machines.Delete(ctx, name, grace); err != nil && !errors.Is(err, virtax.ErrNotFound) {
			return err
		}
		return nil
	}
}
