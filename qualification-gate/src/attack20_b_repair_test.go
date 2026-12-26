package main

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// attack20Sleep is a step that runs for about twenty seconds on this OS.
func attack20Sleep() string {
	if runtime.GOOS == "windows" {
		return "ping -n 21 127.0.0.1 >nul"
	}
	return "sleep 20"
}

// attack20Holder starts a process that holds the lock at path until the test ends; it is not a run's child.
func attack20Holder(t *testing.T, path string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "hold-lock-for-p044", path) // the helper of folder_repair_test.go
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if line, _ := bufio.NewReader(out).ReadString('\n'); line != "held\n" {
		t.Fatalf("the holder did not take its lock: %q", line)
	}
}

// attack20Run writes a run's record as a child or a cancel would find it: running, with the pid given.
func attack20Run(t *testing.T, id string, pid int, started time.Time) {
	t.Helper()
	if err := os.MkdirAll(p("runs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(detachFile(id), M{"run_id": id, "route": "preflight", "state": "running", "status": "running", "pid": pid,
		"started_at": started.UTC().Format(time.RFC3339), "log": p("runs", id+".log"), "args": []string{"--no-such-flag"}}); err != nil {
		t.Fatal(err)
	}
}

// Attack 20, 1 (run.go): a step whose pid cannot be recorded is ended at once, not left running in its own session (26 December 2026).
func TestAttack20StepWithoutItsPidIsEnded(t *testing.T) {
	isolatedGate(t)
	savedFile, savedWrite := stepsFile, writeStepLine
	t.Cleanup(func() { stepsFile, writeStepLine = savedFile, savedWrite })
	stepsFile = filepath.Join(t.TempDir(), "run.steps")
	writeStepLine = func(path, line string) error {
		if line == "pending" {
			return recordLine(path, line)
		}
		return errors.New("no space left on device")
	}
	began := time.Now()
	code, _, _ := runLogged(attack20Sleep(), false, t.TempDir(), stepEnv(nil), filepath.Join(t.TempDir(), "step.log"), 60)
	if code == 0 || time.Since(began) > 10*time.Second {
		t.Errorf("a step whose pid was not recorded ran on: exit %d after %v", code, time.Since(began))
	}
}

// Attack 20, 2 (detach.go): a cancel that finds no process says so, and does not report the run cancelled (26 December 2026).
func TestAttack20CancelWithoutAProcessIsNotCancelled(t *testing.T) {
	isolatedGate(t)
	const id = "a20-nopid"
	attack20Run(t, id, 0, time.Now())
	if code := cancelRun(id); code == exitOK {
		t.Errorf("cancel reported the run cancelled (exit %d) though no process of it was reached", code)
	}
}

// Attack 20, 2 (detach.go): a child reads a stop asked for while it was between steps, and starts no step after it (26 December 2026).
func TestAttack20ChildLooksBeforeEachStep(t *testing.T) {
	isolatedGate(t)
	const id = "a20-child"
	attack20Run(t, id, 0, time.Now())
	if err := writeJSON(detachFile(id), M{"run_id": id, "state": "running", "status": "running", "pid": 0, "cancel_requested": true}); err != nil {
		t.Fatal(err)
	}
	savedID := detachedID
	t.Cleanup(func() { detachedID = savedID })
	detachedID = id
	marker := filepath.Join(t.TempDir(), "ran")
	touch := "touch '" + marker + "'"
	if runtime.GOOS == "windows" {
		touch = `echo ran > "` + marker + `"`
	}
	code, _, _ := runLogged(touch, false, t.TempDir(), stepEnv(nil), filepath.Join(t.TempDir(), "step.log"), 30)
	if code == 0 || exists(marker) {
		t.Errorf("a step started after a stop was asked for: exit %d, marker %v", code, exists(marker))
	}
}

// Attack 20, 3 (detach.go): a run whose end was never recorded is unknown, not cancelled (26 December 2026).
func TestAttack20UnrecordedEndIsUnknown(t *testing.T) {
	isolatedGate(t)
	const id = "a20-unknown"
	attack20Run(t, id, 999999999, time.Now())
	rec, ok := runStatus(id)
	if !ok || rec["state"] != "unknown" {
		t.Errorf("a run whose process is gone with no end recorded says %v, want unknown", rec["state"])
	}
}

// Attack 20, 4 (detach.go): a cancel whose child still lives and holds its folder does not report success (26 December 2026).
func TestAttack20CancelOfALiveChildIsNotSuccess(t *testing.T) {
	isolatedGate(t)
	const id = "a20-live"
	if err := os.MkdirAll(p("runs"), 0o755); err != nil {
		t.Fatal(err)
	}
	attack20Holder(t, detachLock(id))
	attack20Run(t, id, 999999999, time.Now()) // no process of this number can be ended, so the holder lives on
	if code := cancelRun(id); code == exitOK {
		t.Errorf("cancel reported success (exit %d) while the child lives and holds its folder", code)
	}
}

// Attack 20, 5 (detach.go): a child that finds its lock taken for a moment waits for it, and runs (26 December 2026).
func TestAttack20ChildWaitsForItsLock(t *testing.T) {
	isolatedGate(t)
	const id = "a20-wait"
	attack20Run(t, id, 0, time.Now())
	hold := &OsLock{path: detachLock(id)}
	if !hold.acquire() {
		t.Fatal("setup: the lock was not free")
	}
	go func() {
		time.Sleep(time.Second)
		hold.release()
	}()
	savedFile, savedID, savedPinned, savedOut, savedErr := stepsFile, detachedID, pinned, os.Stdout, os.Stderr
	t.Cleanup(func() {
		stepsFile, detachedID, pinned, os.Stdout, os.Stderr = savedFile, savedID, savedPinned, savedOut, savedErr
	})
	if code := runDetached(id); code == exitDown {
		t.Errorf("a child gave up its run after one try for a lock held for a moment (exit %d)", code)
	}
}

// Attack 20, 6 (detach.go): a child that has not yet taken its lock is not counted dead before it has had time to take it (26 December 2026).
func TestAttack20ChildThatTakesItsLockLater(t *testing.T) {
	isolatedGate(t)
	const id = "a20-late"
	attack20Run(t, id, 0, time.Now().Add(-time.Hour)) // started long ago on the record's clock: a machine that slept
	taken := make(chan *OsLock, 1)
	go func() {
		time.Sleep(time.Second)
		late := &OsLock{path: detachLock(id)}
		if late.acquire() {
			taken <- late
		} else {
			taken <- nil
		}
	}()
	rec, _ := runStatus(id)
	if rec["state"] != "running" {
		t.Errorf("a child that took its lock a second later was counted %v", rec["state"])
	}
	select {
	case late := <-taken:
		if late != nil {
			late.release()
		}
	case <-time.After(5 * time.Second):
	}
}
