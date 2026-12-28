package mesh

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Run again as a stand-in for an agent already in the machine.
func TestMain(m *testing.M) {
	if os.Getenv("STAND_IN") != "" {
		time.Sleep(time.Minute)
		return
	}
	os.Exit(m.Run())
}

func TestARunningAgentIsKeptWhenItIsTheSameAndReplacedWhenNot(t *testing.T) {
	old := exec.Command("/proc/self/exe")
	old.Args = []string{"/.vx-mesh-1", "agent", "-relay", "10.0.0.2:15002"}
	old.Env = []string{"STAND_IN=1", TokenEnv + "=secret"}
	if err := old.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { old.Wait(); close(ended) }()
	t.Cleanup(func() { old.Process.Kill(); <-ended })

	// Start can return a moment before /proc shows the new program's arguments and environment.
	for end := time.Now().Add(5 * time.Second); read(old.Process.Pid, "environ") == "" || !strings.HasPrefix(read(old.Process.Pid, "cmdline"), "/.vx-mesh"); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the stand-in did not start")
		}
	}
	if running, err := Replace(old.Args, "secret"); err != nil || !running {
		t.Fatal("the same agent was not taken for one", running, err)
	}
	select {
	case <-ended:
		t.Fatal("the same agent was stopped")
	default:
	}
	// The relay has moved.
	if running, err := Replace([]string{"/.vx-mesh-1", "agent", "-relay", "10.0.0.3:15002"}, "secret"); err != nil || running {
		t.Fatal(running, err)
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the agent of the old relay still runs")
	}
}
