//go:build linux

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// bootAndTicksB are this process's start ticks and this boot's id, as the test reads them itself.
func bootAndTicksB(t *testing.T) (string, string) {
	t.Helper()
	_, fields := procStat(os.Getpid())
	if len(fields) <= 19 {
		t.Fatal("this process has no start ticks in /proc")
	}
	raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}
	return fields[19], strings.TrimSpace(string(raw))
}

// stepsOfB writes one step line for this process under a run id, with the start it is recorded with, and says whether the run's steps still count as living.
func stepsOfB(t *testing.T, start string) string {
	t.Helper()
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	const id = "01-run"
	_ = os.MkdirAll(filepath.Dir(stepsOf(id)), 0o755)
	appendLine(stepsOf(id), fmt.Sprintf("%d %s", os.Getpid(), start))
	return stepsLeft(id)
}

// TestP043 the start of a live Linux process is its start ticks with the boot id, which a clock change does not move (P043, 26 December 2026).
func TestP043(t *testing.T) {
	ticks, boot := bootAndTicksB(t)
	if now := leaderStart(os.Getpid()); now != "ticks:"+ticks+"@"+boot {
		t.Errorf("the start of this process is %q: want its ticks and this boot's id", now)
	}
}

// TestP043OwnStartKeepsSteps a step recorded with this process's own start is still taken as living (P043, 26 December 2026).
func TestP043OwnStartKeepsSteps(t *testing.T) {
	if left := stepsOfB(t, leaderStart(os.Getpid())); left == "" {
		t.Error("the steps of a live process with its own start are not taken as living")
	}
}

// TestP043OtherBootIsAnotherProcess a start with the same ticks from another boot is not this process: it is never taken as living (P043, 26 December 2026).
func TestP043OtherBootIsAnotherProcess(t *testing.T) {
	ticks, _ := bootAndTicksB(t)
	if left := stepsOfB(t, "ticks:"+ticks+"@another-boot"); left != "" {
		t.Errorf("a start from another boot was taken for this process: %q", left)
	}
}

// TestP043OldRecordOtherWallIsAnotherProcess an older Gate's start with another wall time is not this process (P043, 26 December 2026).
func TestP043OldRecordOtherWallIsAnotherProcess(t *testing.T) {
	ticks, _ := bootAndTicksB(t)
	if left := stepsOfB(t, "ticks:"+ticks+"|Mon Jan  1 00:00:00 2001"); left != "" {
		t.Errorf("an older record with another wall time was taken for this process: %q", left)
	}
}
