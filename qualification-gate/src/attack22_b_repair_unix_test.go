//go:build !windows

package main

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestAttack22UnrecordedStopSaysOnlyWhatIsTrue: a stop request that cannot be recorded says that, and why; it does not claim what the run will do
// (attack 22, 1).
func TestAttack22UnrecordedStopSaysOnlyWhatIsTrue(t *testing.T) {
	isolatedGate(t)
	const id = "a22-record"
	attack20Run(t, id, 0, time.Now())
	dir := p("runs")
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	said := stderrOfA21(t, func() { noteCancel(id, "a test") })
	if !strings.Contains(said, "stop request could not be recorded in run "+id) || strings.Contains(said, "as cancelled") || strings.Contains(said, "will end") {
		t.Errorf("an unrecorded stop says %q: want the request, the run and the reason, and no claim about the outcome", said)
	}
}

// TestAttack22StopRunOfNoRunSignalsNothing: pid 0, 1 and -1 are no run's process, so stopRun signals none of them (attack 22, 4).
func TestAttack22StopRunOfNoRunSignalsNothing(t *testing.T) {
	saved := signalRunB
	t.Cleanup(func() { signalRunB = saved })
	var sent []int
	signalRunB = func(pid int, _ syscall.Signal) error { sent = append(sent, pid); return nil }
	for _, pid := range []int{0, 1, -1} {
		if err := stopRun(pid); err == nil {
			t.Errorf("stopRun(%d) reports no error for a pid that is no run's process", pid)
		}
	}
	if len(sent) != 0 {
		t.Errorf("stopRun signalled %v for pids that are no run's process", sent)
	}
}

// TestAttack22KillRunOfNoRunSignalsNothing: killRun ends nothing for pid 0, 1 and -1, which would reach the whole system (attack 22, 4).
func TestAttack22KillRunOfNoRunSignalsNothing(t *testing.T) {
	saved := killOwnedB
	t.Cleanup(func() { killOwnedB = saved })
	var sent []int
	killOwnedB = func(p *os.Process) error { sent = append(sent, p.Pid); return nil }
	for _, pid := range []int{0, 1, -1} {
		killRun(pid)
	}
	if len(sent) != 0 {
		t.Errorf("killRun ended %v for pids that are no run's process", sent)
	}
}
