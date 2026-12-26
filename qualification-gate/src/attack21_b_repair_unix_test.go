//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A test binary started as "attack21-escape-stdout" starts a sleeper in a session of its own, which holds its standard output, and ends at once
// (attack 21, 1). The sleeper's pid is written to the file named after the mode.
func init() {
	if len(os.Args) == 3 && os.Args[1] == "attack21-escape-stdout" {
		sleeper := exec.Command("sleep", "60")
		sleeper.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		sleeper.Stdout = os.Stdout
		if err := sleeper.Start(); err != nil {
			os.Exit(1)
		}
		_ = os.WriteFile(os.Args[2], []byte(strconv.Itoa(sleeper.Process.Pid)), 0o644)
		os.Exit(0)
	}
}

// TestAttack21CaptureComesBackWhenAGrandchildHoldsStdout: a command that leaves a grandchild holding its standard output comes back from capture at its limit, and says it ran out of time.
func TestAttack21CaptureComesBackWhenAGrandchildHoldsStdout(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "sleeper.pid")
	t.Cleanup(func() {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(string(raw)); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	cmd := exec.Command(os.Args[0], "attack21-escape-stdout", pidFile)
	type result struct {
		code     int
		text     string
		finished bool
	}
	got := make(chan result, 1)
	go func() {
		code, text, finished := capture(cmd, time.Second)
		got <- result{code, text, finished}
	}()
	select {
	case r := <-got:
		if r.finished {
			t.Errorf("a command that ran out of its time says it finished (exit %d, %q)", r.code, r.text)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("capture did not come back: a grandchild that holds stdout kept it waiting")
	}
}

// TestAttack21StopRunHandsOnTheSignalsError: a stop that the system refuses is an error, so the caller does not wait for a stop that was never asked (attack 21, 4).
func TestAttack21StopRunHandsOnTheSignalsError(t *testing.T) {
	saved := signalRunB
	t.Cleanup(func() { signalRunB = saved })
	signalRunB = func(int, syscall.Signal) error { return syscall.EPERM }
	if err := stopRun(4242); err == nil {
		t.Error("a stop the system refused reports no error")
	}
}

// TestAttack21StopRunOfAGoneProcessIsNoError: a process that is gone already is no error to stop (attack 21, 4).
func TestAttack21StopRunOfAGoneProcessIsNoError(t *testing.T) {
	saved := signalRunB
	t.Cleanup(func() { signalRunB = saved })
	signalRunB = func(int, syscall.Signal) error { return syscall.ESRCH }
	if err := stopRun(4242); err != nil {
		t.Errorf("a process that is gone is reported as not stopped: %v", err)
	}
}

// TestAttack21UnrecordedCancelSaysSo: a stop whose record cannot be written says so, and does not pass as a cancel (attack 21, 2).
func TestAttack21UnrecordedCancelSaysSo(t *testing.T) {
	isolatedGate(t)
	const id = "a21-record"
	attack20Run(t, id, 0, time.Now())
	dir := p("runs")
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	said := stderrOfA21(t, func() { noteCancel(id, "a test") })
	if !strings.Contains(said, "could not be recorded") {
		t.Errorf("a stop that was not recorded says nothing: %q", said)
	}
}

// TestAttack21CancelOfAGoneRunSaysItEndedByItself: a run that ended before the stop is not reported cancelled (attack 21, 3).
func TestAttack21CancelOfAGoneRunSaysItEndedByItself(t *testing.T) {
	isolatedGate(t)
	const id = "a21-gone"
	ended := exec.Command("true")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	attack20Run(t, id, ended.Process.Pid, time.Now())
	// The run's process is gone, but a grandchild still holds its lock: runStatus then reads the run as running, and only the check
	// before the stop finds that the process has ended (attack 21, 3).
	attack20Holder(t, detachLock(id))
	var code int
	said := stdoutOfA21(t, func() { code = cancelRun(id) })
	if code == exitOK || !strings.Contains(said, "ended by itself") {
		t.Errorf("a run that had ended by itself: exit %d, said %q: want it said, not cancelled", code, said)
	}
}
