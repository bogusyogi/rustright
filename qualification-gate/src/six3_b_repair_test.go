package main

import (
	"os"
	"testing"
)

// six3Foreground writes the record of a foreground run whose process is gone, and nothing else of it: no end, no lock.
func six3Foregroundb(t *testing.T, id string) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	if err := writeJSON(p("running", id+".json"), M{"run_id": id, "route": "build", "folder": t.TempDir(), "pid": float64(4000000), "pid_start": ""}); err != nil {
		t.Fatal(err)
	}
}

// TestSix3ForegroundEndWithoutAStopIsUnknown: a foreground run whose process is gone, and which nobody asked to stop, ends unknown, not
// cancelled. A closed terminal is no stop (six3, 1).
func TestSix3ForegroundEndWithoutAStopIsUnknown(t *testing.T) {
	const id = "six3-closed-terminal"
	six3Foregroundb(t, id)
	liveRuns("running")
	rec := readJSON(detachFile(id))
	if rec["state"] != "unknown" {
		t.Errorf("a foreground run ended without a stop is %v, want unknown", rec["state"])
	}
	if code, _ := num(rec, "exit_code"); int(code) != exitUsage {
		t.Errorf("its exit is %v, want %d", code, exitUsage)
	}
	if isFile(p("running", id+".json")) {
		t.Errorf("its running record is still there")
	}
}

// TestSix3ForegroundEndAfterAStopIsCancelled: a foreground run stopped by name, and gone afterwards, ends cancelled (six3, 1).
func TestSix3ForegroundEndAfterAStopIsCancelled(t *testing.T) {
	const id = "six3-stopped"
	six3Foregroundb(t, id)
	noteCancel(id, "the request's owner")
	liveRuns("running")
	if state := readJSON(detachFile(id))["state"]; state != "cancelled" {
		t.Errorf("a foreground run stopped by name ended %v, want cancelled", state)
	}
}

// TestSix3StopLeavesTheRecordAlone: a stop writes its own file and never the run's record, whatever state the record has (six3, 2).
func TestSix3StopLeavesTheRecordAlone(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	for _, state := range []string{"running", "pass"} {
		id := "six3-record-" + state
		if err := writeJSON(detachFile(id), M{"run_id": id, "state": state, "status": state, "exit_code": float64(exitOK)}); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(detachFile(id))
		if err != nil {
			t.Fatal(err)
		}
		noteCancel(id, "the request's owner")
		after, err := os.ReadFile(detachFile(id))
		if err != nil {
			t.Fatal(err)
		}
		if string(before) != string(after) {
			t.Errorf("a stop on a record in state %s rewrote the record", state)
		}
		if !isFile(cancelFile(id)) || !stopAsked(id) {
			t.Errorf("a stop on a record in state %s was not kept in its own file", state)
		}
	}
}

// TestSix3PassStaysAPassWhenAStopComesLate: a run that wrote its pass, and then a stop arrives, is a pass. The stop does not turn it into a cancel (six3, 2).
func TestSix3PassStaysAPassWhenAStopComesLate(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	const id = "six3-late-stop"
	if err := writeJSON(detachFile(id), M{"run_id": id, "state": "running", "status": "running"}); err != nil {
		t.Fatal(err)
	}
	if err := finishRun(id, "pass", exitOK, ""); err != nil {
		t.Fatal(err)
	}
	noteCancel(id, "the request's owner")
	if err := finishRun(id, "cancelled", exitUsage, "cancelled by name"); err != nil {
		t.Fatal(err)
	}
	if state := readJSON(detachFile(id))["state"]; state != "pass" {
		t.Errorf("a pass with a late stop reads %v, want pass", state)
	}
}

// TestSix3FinishRunWithAStopIsCancelled: a run that ends after a stop was asked for ends cancelled, whatever its code (six3, 2).
func TestSix3FinishRunWithAStopIsCancelled(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	const id = "six3-finish-stop"
	if err := writeJSON(detachFile(id), M{"run_id": id, "state": "running", "status": "running"}); err != nil {
		t.Fatal(err)
	}
	noteCancel(id, "the request's owner")
	if err := finishRun(id, "fail", exitFailed, ""); err != nil {
		t.Fatal(err)
	}
	rec := readJSON(detachFile(id))
	if rec["state"] != "cancelled" {
		t.Errorf("a run stopped by name and then failed reads %v, want cancelled", rec["state"])
	}
	if code, _ := num(rec, "exit_code"); int(code) != exitUsage {
		t.Errorf("its exit is %v, want %d", code, exitUsage)
	}
}
