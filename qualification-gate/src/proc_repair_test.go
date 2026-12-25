//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// stillRunning is whether a process is alive: one that has ended, even as a zombie, is not.
func stillRunning(pid int) bool {
	out, _ := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	state := strings.TrimSpace(string(out))
	return state != "" && !strings.HasPrefix(state, "Z")
}

// TestP047 guards what works (green on Linux and macOS without a change, 26 December 2026): a grandchild in a session of its own ends with its step, when the step ends and when it is stopped; a process the step did not start stays.
func TestP047(t *testing.T) {
	if _, err := exec.LookPath("perl"); err != nil {
		t.Fatal("perl, which starts the grandchild in a session of its own, is missing")
	}
	for _, c := range []struct {
		name, tail string
		timeoutS   float64
	}{
		{"the step ends", "exit 0", 60},
		{"the step is stopped", "sleep 300", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			other := exec.Command("sleep", "300")
			if err := other.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
			pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
			cmd := fmt.Sprintf("perl -MPOSIX -e 'POSIX::setsid(); exec \"sleep\", \"300\"' & echo $! > '%s'; %s", pidFile, c.tail)
			_, _, _ = runLogged(cmd, false, t.TempDir(), stepEnv(nil), filepath.Join(t.TempDir(), "step.log"), c.timeoutS)
			raw, err := os.ReadFile(pidFile)
			pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
			if pid <= 1 {
				t.Fatalf("the grandchild did not start: %v", err)
			}
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
			for until := time.Now().Add(5 * time.Second); stillRunning(pid) && time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
			}
			if stillRunning(pid) {
				t.Fatalf("a grandchild in a session of its own is left after %s", c.name)
			}
			if !stillRunning(other.Process.Pid) {
				t.Fatalf("a process the step did not start was ended when %s", c.name)
			}
		})
	}
}
