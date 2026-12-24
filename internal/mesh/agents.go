package mesh

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Replace looks for an agent already in this machine. One started with these args and this token makes running
// true. Any other, as of a relay that has moved, is stopped, so that its ports are free.
func Replace(args []string, token string) (running bool, err error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		its := strings.Split(strings.TrimSuffix(read(pid, "cmdline"), "\x00"), "\x00")
		if len(its) < 2 || !strings.HasPrefix(its[0], "/.vx-mesh") || its[1] != "agent" {
			continue
		}
		if slices.Equal(its, args) && slices.Contains(strings.Split(read(pid, "environ"), "\x00"), TokenEnv+"="+token) {
			return true, nil
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return false, fmt.Errorf("stopping agent %d: %w", pid, err)
		}
		// A process that has ended, reaped or not, has no command line and holds no ports.
		for end := time.Now().Add(5 * time.Second); read(pid, "cmdline") != ""; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				return false, fmt.Errorf("agent %d does not end", pid)
			}
		}
	}
	return false, nil
}

// read gives a file of the process, or nothing once it is gone.
func read(pid int, file string) string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/%s", pid, file))
	if err != nil {
		return ""
	}
	return string(b)
}
