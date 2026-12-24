package virtax

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// run starts the wrapper with a shell that runs program, and gives the exit file's path.
func run(t *testing.T, restart Restart, program string) (*exec.Cmd, string) {
	dir := t.TempDir()
	exit := filepath.Join(dir, "exit")
	c := exec.Command("/bin/sh", "-c", wrapper(restart, exit), "vx", "/bin/sh", "-c", program, "p", dir)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Kill(-c.Process.Pid, syscall.SIGKILL) })
	return c, exit
}

// The wrapper syncs before it writes the code, which takes long on a machine with much unwritten data.
func wait(t *testing.T, path string) string {
	for range 6000 {
		if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
			return string(b)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s was never written", path)
	return ""
}

func TestTheWrapperKeepsTheExitCodeAndStaysUp(t *testing.T) {
	_, exit := run(t, Never, "exit 3")
	if got := wait(t, exit); got != "3\n" {
		t.Fatalf("%q", got)
	}
	// A job that fails is run again until it succeeds.
	_, exit = run(t, OnFailure, `[ -e "$1/again" ] && exit 0; : >"$1/again"; exit 1`)
	if got := wait(t, exit); got != "0\n" {
		t.Fatalf("%q", got)
	}
}

func TestTheWrapperHandsSIGTERMToTheProgramAndEnds(t *testing.T) {
	for _, restart := range []Restart{Never, OnFailure} {
		c, exit := run(t, restart, `trap 'echo >"$1/told"; exit 7' TERM; : >"$1/up"; while :; do sleep 0.05; done`)
		dir := filepath.Dir(exit)
		for range 500 {
			if _, err := os.Stat(filepath.Join(dir, "up")); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		c.Process.Signal(syscall.SIGTERM) // the wrapper alone, as the machine's init does
		done := make(chan error, 1)
		go func() { done <- c.Wait() }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%v: the wrapper did not end", restart)
		}
		if _, err := os.Stat(filepath.Join(dir, "told")); err != nil || c.ProcessState.ExitCode() != 7 {
			t.Fatalf("%v: program told: %v, wrapper %v", restart, err, c.ProcessState)
		}
	}
}
