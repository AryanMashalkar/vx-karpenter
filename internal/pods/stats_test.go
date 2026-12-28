package pods

import (
	"context"
	"fmt"
	"io"
	"testing"

	dto "github.com/prometheus/client_model/go"

	"github.com/AryanMashalkar/vx-karpenter/internal/virtax"
)

// meter answers the reading of a machine's /proc files.
type meter struct {
	*fake
	ticks int
}

func (m *meter) Exec(_ context.Context, _ string, c virtax.Command) (int, error) {
	// user nice system idle iowait irq softirq steal: busy is user+nice+system+irq+softirq+steal.
	fmt.Fprintf(c.Stdout, "cpu  %d 0 0 9999 50 0 0 0 0 0\ncpu0 1 2 3\n", m.ticks)
	io.WriteString(c.Stdout, "MemTotal:       1000 kB\nMemFree:         100 kB\nMemAvailable:    600 kB\n")
	return 0, nil
}

func metric(families []*dto.MetricFamily, name string) []*dto.Metric {
	for _, f := range families {
		if f.GetName() == name {
			return f.Metric
		}
	}
	return nil
}

func TestPodsReportTheCPUAndMemoryTheirMachinesUse(t *testing.T) {
	p, f, _ := setup(t)
	m := &meter{fake: f, ticks: 5000}
	p.machines = m
	ctx := context.Background()
	p.CreatePod(ctx, pod())
	f.states = []virtax.State{{Name: "default-web-0b1c2d3e", Running: true, Address: "10.1.0.5"}}
	p.Sync(ctx)

	// A copy's counter begins where its parent's was, so what is reported counts from the first reading. It is never
	// zero: metrics-server throws a zero away.
	first, err := p.GetMetricsResource(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cpu := metric(first, "container_cpu_usage_seconds_total")
	if len(cpu) != 1 || cpu[0].GetCounter().GetValue() != 0.01 || cpu[0].GetTimestampMs() == 0 {
		t.Fatalf("first: %v", cpu)
	}
	labels := map[string]string{}
	for _, l := range cpu[0].Label {
		labels[l.GetName()] = l.GetValue()
	}
	if labels["container"] != "c" || labels["pod"] != "web" || labels["namespace"] != "default" {
		t.Fatalf("labels: %v", labels)
	}

	m.ticks += 250 // 2.5 s of CPU
	second, _ := p.GetMetricsResource(ctx)
	if v := metric(second, "container_cpu_usage_seconds_total")[0].GetCounter().GetValue(); v != 2.51 {
		t.Fatalf("cpu seconds: %v", v)
	}
	if v := metric(second, "pod_cpu_usage_seconds_total")[0].GetCounter().GetValue(); v != 2.51 {
		t.Fatalf("pod cpu seconds: %v", v)
	}
	if v := metric(second, "container_memory_working_set_bytes")[0].GetGauge().GetValue(); v != 400*1024 {
		t.Fatalf("memory: %v", v)
	}
	if v := metric(second, "node_memory_working_set_bytes")[0].GetGauge().GetValue(); v != 400*1024 {
		t.Fatalf("node memory: %v", v)
	}
}

func TestAMachineThatCannotBeReadIsLeftOut(t *testing.T) {
	p, f, _ := setup(t)
	ctx := context.Background()
	p.CreatePod(ctx, pod())
	f.states = []virtax.State{{Name: "default-web-0b1c2d3e", Running: true, Address: "10.1.0.5"}}
	p.Sync(ctx)
	f.probe = func([]string) (int, error) { return 127, nil } // an image with no cat
	got, err := p.GetMetricsResource(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(metric(got, "container_cpu_usage_seconds_total")); n != 0 {
		t.Fatalf("%d", n)
	}
}
