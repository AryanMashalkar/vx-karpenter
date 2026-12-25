package mesh

import (
	"context"
	"net"
	"os"
	"os/exec"
	"slices"
	"sync"
	"testing"
	"time"
)

type countsFake struct {
	mu      sync.Mutex
	watched []string
	hit     []string
}

func (c *countsFake) Watch(a []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.watched = a
	return nil
}

func (c *countsFake) Seen() ([]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.hit
	c.hit = nil
	return out, nil
}

func TestTheWatcherIsToldWhatToWatchAndSaysWhatWasSentTo(t *testing.T) {
	counts := &countsFake{}
	l := listen(t)
	go (&Watcher{Token: "s", Counters: counts}).Serve(l)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan []string, 100)
	ended := make(chan error)
	go func() {
		ended <- Watch(ctx, l.Addr().String(), "s", func() []string { return []string{"10.0.0.1", "10.0.0.2"} }, func(a []string) {
			select {
			case got <- a:
			default:
			}
		})
	}()
	deadline := time.After(5 * time.Second)
	for told := false; !told; {
		select {
		case <-got:
		case <-deadline:
			t.Fatal("not told what to watch")
		}
		counts.mu.Lock()
		told = slices.Equal(counts.watched, []string{"10.0.0.1", "10.0.0.2"})
		counts.mu.Unlock()
	}
	counts.mu.Lock()
	counts.hit = []string{"10.0.0.2"}
	counts.mu.Unlock()
	for {
		select {
		case a := <-got:
			if len(a) == 0 {
				continue
			}
			if !slices.Equal(a, []string{"10.0.0.2"}) {
				t.Fatal(a)
			}
		case <-deadline:
			t.Fatal("not told of the traffic")
		}
		break
	}
	cancel()
	<-ended
}

func TestAWatcherSaysNothingToAWrongToken(t *testing.T) {
	l := listen(t)
	go (&Watcher{Token: "s", Counters: &countsFake{}}).Serve(l)
	err := Watch(context.Background(), l.Addr().String(), "wrong", func() []string { return nil }, func([]string) { t.Error("told something") })
	if err == nil {
		t.Fatal("no error")
	}
}

// Run in a network namespace of its own: unshare -n env MESH_NETNS=1 go test ./internal/mesh
func TestTheKernelCountsWhatIsSentToAWatchedAddress(t *testing.T) {
	if os.Getenv("MESH_NETNS") == "" {
		t.Skip("needs a network namespace of its own")
	}
	for _, args := range [][]string{{"link", "set", "lo", "up"}, {"addr", "add", "10.99.0.1/32", "dev", "lo"}, {"addr", "add", "10.99.0.2/32", "dev", "lo"}} {
		if out, err := exec.Command("ip", args...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	n := NewCounters()
	send := func(to string) {
		c, err := net.Dial("udp", to+":9")
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.Write([]byte("x"))
	}
	seen := func(want ...string) {
		t.Helper()
		got, err := n.Seen()
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("seen %v %v, wanted %v", got, err, want)
		}
	}
	if err := n.Watch([]string{"10.99.0.1", "not an address", "10.99.0.2"}); err != nil {
		t.Fatal(err)
	}
	seen()
	send("10.99.0.2")
	seen("10.99.0.2")
	seen()
	if err := n.Watch([]string{"10.99.0.1"}); err != nil {
		t.Fatal(err)
	}
	send("10.99.0.2")
	seen()
	send("10.99.0.1")
	seen("10.99.0.1")
}
