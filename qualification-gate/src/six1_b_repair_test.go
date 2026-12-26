package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSix1CompletePassStaysAPass: a run whose steps all passed keeps its pass when a stop was asked for after they passed (six1, 1).
func TestSix1CompletePassStaysAPass(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	const id = "six1-pass"
	if err := writeJSON(detachFile(id), M{"run_id": id, "state": "running", "status": "running", "cancel_requested": true, "pid": 0}); err != nil {
		t.Fatal(err)
	}
	finishRun(id, "pass", exitOK, "")
	rec := readJSON(detachFile(id))
	if rec["state"] != "pass" || rec["exit_code"] != float64(exitOK) {
		t.Errorf("a complete pass with a stop asked after it is %v, exit %v: want pass, exit %d", rec["state"], rec["exit_code"], exitOK)
	}
}

// TestSix1ClockSetBackDoesNotLengthenAWait: a job waiting for a lock gives up at its deadline, even when the wall clock is set back during the wait
// (six1, 3).
func TestSix1ClockSetBackDoesNotLengthenAWait(t *testing.T) {
	saved := now
	t.Cleanup(func() { now = saved })
	start := saved()
	calls := 0
	now = func() float64 {
		calls++
		if calls == 1 {
			return start
		}
		return start - 3600 // the clock was set back an hour after the wait began
	}
	lock := filepath.Join(t.TempDir(), "job.lock")
	attack20Holder(t, lock) // another process holds the lock, so this one waits
	done := make(chan string, 1)
	go func() {
		done <- takeJobLock(&OsLock{path: lock}, M{"deadline": start + 0.3}, "a test lock", 10*time.Millisecond)
	}()
	select {
	case why := <-done:
		if !strings.Contains(why, "over-deadline") {
			t.Errorf("the wait ended with %q: want the deadline", why)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the wait did not end at its deadline after the clock was set back")
	}
}
