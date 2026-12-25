package mesh

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type countsFake struct {
	mu      sync.Mutex
	watched []string
	hit     []string
	applied int
}

func (c *countsFake) Watch(a []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.watched = a
	c.applied++
	return nil
}

func (c *countsFake) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.applied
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

// A pod machine has the relay's token; it must not be the watcher's.
func TestTheWatchTokenIsNotTheRelayToken(t *testing.T) {
	if WatchToken("key") == Token("key") || WatchToken("key") == WatchToken("other") || len(WatchToken("key")) != 64 {
		t.Fatal(WatchToken("key"), Token("key"))
	}
}

// talkTo connects as vx-kubelet does, sends line once and says when the connection is closed by the watcher.
func talkTo(t *testing.T, address, line string) (closed chan struct{}) {
	t.Helper()
	c, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	fmt.Fprintf(c, "s\n%s\n", line)
	closed = make(chan struct{})
	go func() {
		for {
			if _, err := fmt.Fprintf(c, "%s\n", line); err != nil {
				return
			}
			time.Sleep(Beat / 2)
		}
	}()
	go func() {
		io.Copy(io.Discard, c)
		close(closed)
	}()
	return closed
}

func TestOneControllerAtATimeTheNewestOne(t *testing.T) {
	counts := &countsFake{}
	l := listen(t)
	go (&Watcher{Token: "s", Counters: counts}).Serve(l)
	first := talkTo(t, l.Addr().String(), "10.0.0.1")
	until(t, func() bool { return counts.count() > 0 })
	second := talkTo(t, l.Addr().String(), "10.0.0.2")
	select {
	case <-first:
	case <-time.After(2 * time.Second):
		t.Fatal("the first connection stayed")
	}
	select {
	case <-second:
		t.Fatal("the second connection was closed")
	case <-time.After(3 * Beat):
	}
}

func TestTheListIsAppliedAtEveryBeatSoThatLostRulesComeBack(t *testing.T) {
	counts := &countsFake{}
	l := listen(t)
	go (&Watcher{Token: "s", Counters: counts}).Serve(l)
	talkTo(t, l.Addr().String(), "10.0.0.1")
	until(t, func() bool { return counts.count() >= 4 })
}

func TestTheListIsCappedAndAnEndlessLineEndsTheConnection(t *testing.T) {
	counts := &countsFake{}
	l := listen(t)
	go (&Watcher{Token: "s", Counters: counts}).Serve(l)
	talkTo(t, l.Addr().String(), strings.Repeat("10.0.0.1 ", maxWatched+100))
	until(t, func() bool { return counts.count() > 0 })
	counts.mu.Lock()
	n := len(counts.watched)
	counts.mu.Unlock()
	if n != maxWatched {
		t.Fatal("watching", n)
	}
	select {
	case <-talkTo(t, l.Addr().String(), strings.Repeat("x", 1<<20)):
	case <-time.After(2 * time.Second):
		t.Fatal("an endless line was taken")
	}
}

func until(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never happened")
		}
	}
}

// Run in a network namespace of its own: unshare -n env MESH_NETNS=1 go test ./internal/mesh
func TestLostRulesAreMadeAgainAndOpenConnectionsCountAsTraffic(t *testing.T) {
	if os.Getenv("MESH_NETNS") == "" {
		t.Skip("needs a network namespace of its own")
	}
	run := func(name string, args ...string) {
		t.Helper()
		if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v: %s", name, args, err, out)
		}
	}
	run("ip", "link", "set", "lo", "up")
	run("ip", "addr", "replace", "10.99.0.3/32", "dev", "lo")
	// A node tracks connections for kube-proxy; here a rule of the test's own has them tracked.
	run("nft", "add table ip track; add chain ip track out { type filter hook output priority 0; }; add rule ip track out ct state established counter")
	n := NewCounters().(*counters)
	n.every = 0
	watched := []string{"10.99.0.3"}
	seen := func(want ...string) {
		t.Helper()
		if err := n.Watch(watched); err != nil {
			t.Fatal(err)
		}
		got, err := n.Seen()
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("seen %v %v, wanted %v", got, err, want)
		}
	}
	seen()
	run("nft", "delete", "table", "ip", "vxwatch")
	if got, err := n.Seen(); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	seen()
	l, err := net.Listen("tcp", "10.99.0.3:8080")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	s, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	seen("10.99.0.3")
	// Nothing is sent, and it still counts: a request is being worked on.
	seen("10.99.0.3")
	c.Close()
	s.Close()
	time.Sleep(100 * time.Millisecond)
	n.Seen()
	seen()
}
