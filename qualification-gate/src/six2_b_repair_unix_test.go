//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSix2EndThatCannotBeRecordedIsNotRunning: a run whose process is gone and whose end cannot be written is answered as ended, with its
// result unknown, and not as running (six2, 2).
func TestSix2EndThatCannotBeRecordedIsNotRunning(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	gone := exec.Command("true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	const id = "six2-end"
	if err := writeJSON(detachFile(id), M{"run_id": id, "state": "running", "status": "running", "pid": gone.Process.Pid, "started_at": time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	lock, err := os.Create(detachLock(id)) // made while the folder is open: the lock is free, and taken only to be looked at
	if err != nil {
		t.Fatal(err)
	}
	_ = lock.Close()
	dir := p("runs")
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	rec, _ := runStatus(id)
	if rec["state"] == "running" {
		t.Errorf("a run whose process is gone, and whose end cannot be written, reads as running: %v", rec)
	}
}

// TestSix2PidRecordRefusalIsSaid: a step whose pid cannot be recorded runs on, and says so in its log (six2, 4).
func TestSix2PidRecordRefusalIsSaid(t *testing.T) {
	leaveFolder(t)
	saved := recordPidB
	t.Cleanup(func() { recordPidB = saved })
	recordPidB = func(string, string) error { return errors.New("disk full") }
	stepsFile = filepath.Join(t.TempDir(), "run.steps")
	logPath := filepath.Join(t.TempDir(), "step.log")
	code, _, _, _ := runLoggedEnded("true", false, t.TempDir(), Env{}, logPath, 30)
	raw, _ := os.ReadFile(logPath)
	if code != 0 || !strings.Contains(string(raw), "pid could not be recorded") {
		t.Errorf("a step whose pid cannot be recorded: exit %d, log %q: want exit 0 and the refusal said", code, raw)
	}
}
