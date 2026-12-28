package pods

// What pods use, so that metrics-server has it and a HorizontalPodAutoscaler can act on it. virtax does not say, so
// each running machine is asked for its own /proc/stat and /proc/meminfo.

import (
	"bytes"
	"context"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	dto "github.com/prometheus/client_model/go"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
)

const readingTime = 5 * time.Second

type usage struct {
	pod     *corev1.Pod
	seconds float64 // of CPU since the pod was first read
	bytes   float64
}

// measure reads every pod that runs and is awake. One that cannot be read (its image has no cat, say) is left out.
func (p *Provider) measure(ctx context.Context) []usage {
	p.mu.Lock()
	var running []*corev1.Pod
	there := map[types.UID]bool{}
	for _, pod := range p.pods {
		there[pod.UID] = true
		if !finished(pod) && p.naps[pod.UID] == 0 && len(pod.Status.ContainerStatuses) > 0 &&
			pod.Status.ContainerStatuses[0].State.Running != nil {
			running = append(running, pod)
		}
	}
	for uid := range p.ticks {
		if !there[uid] {
			delete(p.ticks, uid)
		}
	}
	p.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, readingTime)
	defer cancel()
	read := make([]*usage, len(running))
	var wait sync.WaitGroup
	for i, pod := range running {
		wait.Add(1)
		go func() {
			defer wait.Done()
			var out bytes.Buffer
			code, err := p.machines.Exec(ctx, MachineName(pod), virtax.Command{
				Args: []string{"cat", "/proc/stat", "/proc/meminfo"}, Stdout: &out, Stderr: io.Discard})
			if err != nil || code != 0 {
				return
			}
			ticks, used, ok := parseUsage(out.String())
			if !ok {
				return
			}
			// A copy's counter begins where its parent's was: count from the first reading.
			p.mu.Lock()
			first, seen := p.ticks[pod.UID]
			if !seen || ticks < first {
				first, p.ticks[pod.UID] = ticks, ticks
			}
			p.mu.Unlock()
			read[i] = &usage{pod: pod, seconds: float64(ticks-first+1) / 100, bytes: float64(used)}
		}()
	}
	wait.Wait()
	var all []usage
	for _, u := range read {
		if u != nil {
			all = append(all, *u)
		}
	}
	return all
}

// parseUsage gives the busy CPU time in hundredths of a second and the memory in use in bytes.
func parseUsage(proc string) (ticks, used uint64, ok bool) {
	var total, available uint64
	var cpu bool
	for _, line := range strings.Split(proc, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		switch f[0] {
		case "cpu":
			// user nice system idle iowait irq softirq steal
			for _, i := range []int{1, 2, 3, 6, 7, 8} {
				if i < len(f) {
					n, _ := strconv.ParseUint(f[i], 10, 64)
					ticks += n
				}
			}
			cpu = true
		case "MemTotal:":
			total, _ = strconv.ParseUint(f[1], 10, 64)
		case "MemAvailable:":
			available, _ = strconv.ParseUint(f[1], 10, 64)
		}
	}
	if !cpu || total == 0 || available > total {
		return 0, 0, false
	}
	return ticks, (total - available) * 1024, true
}

// GetMetricsResource is what metrics-server reads.
func (p *Provider) GetMetricsResource(ctx context.Context) ([]*dto.MetricFamily, error) {
	all := p.measure(ctx)
	at := p.now().UnixMilli()
	family := func(name string, kind dto.MetricType) *dto.MetricFamily {
		help := name
		return &dto.MetricFamily{Name: &name, Help: &help, Type: &kind}
	}
	add := func(f *dto.MetricFamily, value float64, labels ...string) {
		m := &dto.Metric{TimestampMs: &at}
		for i := 0; i+1 < len(labels); i += 2 {
			m.Label = append(m.Label, &dto.LabelPair{Name: &labels[i], Value: &labels[i+1]})
		}
		if f.GetType() == dto.MetricType_COUNTER {
			m.Counter = &dto.Counter{Value: &value}
		} else {
			m.Gauge = &dto.Gauge{Value: &value}
		}
		f.Metric = append(f.Metric, m)
	}
	counter, gauge := dto.MetricType_COUNTER, dto.MetricType_GAUGE
	nodeCPU, nodeMemory := family("node_cpu_usage_seconds_total", counter), family("node_memory_working_set_bytes", gauge)
	podCPU, podMemory := family("pod_cpu_usage_seconds_total", counter), family("pod_memory_working_set_bytes", gauge)
	cpu, memory := family("container_cpu_usage_seconds_total", counter), family("container_memory_working_set_bytes", gauge)
	var seconds, used float64
	for _, u := range all {
		seconds, used = seconds+u.seconds, used+u.bytes
		add(podCPU, u.seconds, "namespace", u.pod.Namespace, "pod", u.pod.Name)
		add(podMemory, u.bytes, "namespace", u.pod.Namespace, "pod", u.pod.Name)
		container := u.pod.Spec.Containers[0].Name
		add(cpu, u.seconds, "container", container, "namespace", u.pod.Namespace, "pod", u.pod.Name)
		add(memory, u.bytes, "container", container, "namespace", u.pod.Namespace, "pod", u.pod.Name)
	}
	add(nodeCPU, seconds)
	add(nodeMemory, used)
	return []*dto.MetricFamily{nodeCPU, nodeMemory, podCPU, podMemory, cpu, memory}, nil
}
