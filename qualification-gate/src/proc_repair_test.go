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

// stepMark is the name under which a step carries its mark (proc_unix.go).
const stepMark = "GATE_STEP_MARK"

// stillRunning is whether a process is alive: one that has ended, even as a zombie, is not.
func stillRunning(pid int) bool {
	out, _ := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	state := strings.TrimSpace(string(out))
	return state != "" && !strings.HasPrefix(state, "Z")
}

// TestP047: a grandchild in a session of its own ends with its step, when the step ends and when it is stopped; a process the step did not start stays.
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
	t.Run("another process of this user is left alone", func(t *testing.T) {
		dir := t.TempDir()
		markFile := filepath.Join(dir, "mark")
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _, _ = runLogged(fmt.Sprintf("printenv %s > '%s'; sleep 3", stepMark, markFile), false, dir, stepEnv(nil), filepath.Join(dir, "step.log"), 60)
		}()
		mark := ""
		for until := time.Now().Add(10 * time.Second); mark == "" && time.Now().Before(until); time.Sleep(20 * time.Millisecond) {
			raw, _ := os.ReadFile(markFile)
			mark = strings.TrimPrefix(strings.TrimSpace(string(raw)), stepMark+"=")
		}
		if mark == "" {
			t.Fatal("the step's mark was not in its environment")
		}
		// the mark is only in this process's arguments; the trailing ; : keeps sh from becoming sleep
		argv := exec.Command("sh", "-c", "sleep 300; :", stepMark+"="+mark)
		argv.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		plain := exec.Command("sleep", "300")
		plain.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		for _, c := range []*exec.Cmd{argv, plain} {
			if err := c.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL); _ = c.Wait() })
		}
		<-done
		if !stillRunning(argv.Process.Pid) || !stillRunning(plain.Process.Pid) {
			t.Fatal("a process of this user that the step did not start was ended")
		}
	})
}
