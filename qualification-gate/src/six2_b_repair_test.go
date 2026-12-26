package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestSix2LogDiskFaultIsNotCodeFailure: a step whose log cannot be opened is a disk fault: its exit is -2, and the broker calls it infrastructure,
// not the code's failure (six2, 3).
func TestSix2LogDiskFaultIsNotCodeFailure(t *testing.T) {
	isolatedGate(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "not-a-folder")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, _ := runLogged("echo x", false, dir, stepEnv(nil), filepath.Join(file, "step.log"), 30)
	if code != -2 {
		t.Errorf("a log that cannot be opened gave exit %d: want the disk fault -2", code)
	}
	if got := outcomeOf(M{"status": "fail", "steps": []any{M{"name": "build", "status": "fail", "exit": float64(code)}}}); got != "infrastructure" {
		t.Errorf("a disk fault of the log is %q, not infrastructure", got)
	}
}

// TestSix2LockThatCannotOpenIsUnknown: a run whose lock cannot be opened is neither held nor free: its state is unknown, not running (six2, 1).
func TestSix2LockThatCannotOpenIsUnknown(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	const id = "six2-lock"
	if err := writeJSON(detachFile(id), M{"run_id": id, "state": "running", "status": "running", "pid": os.Getpid(), "started_at": time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(detachLock(id), 0o755); err != nil { // a folder where the lock's file should be: it cannot be opened
		t.Fatal(err)
	}
	rec, _ := runStatus(id)
	if rec["state"] == "running" {
		t.Errorf("a run whose lock cannot be opened reads as running: %v", rec)
	}
}

// TestSix2ChildWithALockThatCannotOpenRecordsItsEnd: a detached child that cannot open its lock records its end, so no status or wait goes on
// waiting for it (six2, 1).
func TestSix2ChildWithALockThatCannotOpenRecordsItsEnd(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	savedID, savedPinned := detachedID, pinned
	t.Cleanup(func() { detachedID, pinned = savedID, savedPinned })
	const id = "six2-child"
	if err := writeJSON(detachFile(id), M{"run_id": id, "route": "preflight", "state": "running", "status": "running", "pid": 0, "args": []string{}}); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(detachLock(id), 0o755); err != nil {
		t.Fatal(err)
	}
	runDetached(id)
	if rec := readJSON(detachFile(id)); rec["state"] == "running" {
		t.Errorf("a child that cannot open its lock leaves its run running, with no end on record")
	}
}
