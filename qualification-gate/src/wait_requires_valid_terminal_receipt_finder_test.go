package main

import (
	"strings"
	"testing"
	"time"
)

// Readable JSON is not necessarily a valid result. L111 must name the
// precise receipt and preserve it, rather than defaulting its exit to zero.
func TestWaitRefusesMalformedTerminalRunReceipt(t *testing.T) {
	const id = "synthetic-receipt"
	for _, tc := range []struct {
		name string
		rec  M
		ok   bool
	}{
		{"good", M{"run_id": id, "state": "pass", "status": "pass", "exit_code": 0}, true},
		{"missing exit", M{"run_id": id, "state": "pass", "status": "pass"}, false},
		{"missing state", M{"run_id": id, "exit_code": 0}, false},
		{"foreign run", M{"run_id": "different-run", "state": "pass", "status": "pass", "exit_code": 0}, false},
		{"contradictory verdict", M{"run_id": id, "state": "fail", "status": "fail", "exit_code": 0}, false},
		{"contradictory JSON pass", M{"run_id": id, "state": "fail", "status": "pass", "exit_code": 1}, false},
		{"contradictory JSON fail", M{"run_id": id, "state": "pass", "status": "fail", "exit_code": 0}, false},
		{"missing JSON status", M{"run_id": id, "state": "pass", "exit_code": 0}, false},
		{"fractional exit", M{"run_id": id, "state": "pass", "status": "pass", "exit_code": 0.1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			path := detachFile(id)
			payload := encodeJSON(tc.rec)
			if err := writeBytes(path, payload); err != nil {
				t.Fatal(err)
			}
			got := cmdWait([]string{id, "--timeout", "1"})
			rec, found := runStatusByID(id)
			if tc.ok {
				if !found || got != exitOK || rec["state"] != "pass" || rec["status"] != "pass" {
					t.Fatalf("coherent receipt was not accepted: exit=%d receipt=%v", got, rec)
				}
			} else if !found || got != exitUsage || rec["state"] != "unreadable" || rec["status"] != "fail" || !strings.Contains(str(rec, "reason"), path) {
				t.Fatalf("malformed receipt was not named and refused: exit=%d receipt=%v", got, rec)
			}
			if readText(path) != string(payload) {
				t.Fatal("observation changed stored evidence")
			}
		})
	}
}

func TestWaitNamesCorruptResultWithoutWaitingForItsLease(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	const id = "malformed-with-lease"
	path := detachFile(id)
	if err := writeJSON(path, M{"run_id": id, "state": "pass"}); err != nil {
		t.Fatal(err)
	}
	lease := &OsLock{path: detachLock(id)}
	if !lease.acquire() {
		t.Fatal("could not hold fixture lease")
	}
	t.Cleanup(lease.release)
	if code := cmdWait([]string{id, "--timeout", "1"}); code != exitUsage || !lockHeld(detachLock(id)) {
		t.Fatalf("explicit corrupt receipt was not refused without waiting: exit=%d", code)
	}
}

func TestWaitAcceptsOwnTerminalWriterOutcomes(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	const id = "normal-terminal"
	for _, code := range []int{exitOK, exitFailed, exitUsage, exitDown, exitTimeout, exitChanged} {
		recordEnd(id, M{"run_id": id}, runState(code), code, "")
		if got := cmdWait([]string{id, "--timeout", "1"}); got != code {
			t.Errorf("written terminal status exited %d, want %d", got, code)
		}
	}
	recordEnd(id, M{"run_id": id}, "cancelled", exitUsage, "cancelled by name")
	if got := cmdWait([]string{id, "--timeout", "1"}); got != exitUsage {
		t.Fatalf("written cancellation exited %d, want %d", got, exitUsage)
	}
	rec, ok := runStatusByID(id)
	if !ok || rec["state"] != "cancelled" || rec["reason"] != "cancelled by name" {
		t.Fatalf("written cancellation lost its state or reason: %v", rec)
	}
}

// A native lease establishes liveness, not identity of the metadata next to it.
func TestRunStatusBindsRunningReceiptToRequestedID(t *testing.T) {
	const id = "queried-run"
	for _, tc := range []struct {
		name, author string
		held         bool
	}{
		{"own live writer", id, true},
		{"foreign live writer", "other-run", true},
		{"foreign receipt without lease", "other-run", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			path := detachFile(id)
			payload := encodeJSON(M{"run_id": tc.author, "state": "running", "status": "running", "pid": 1})
			if err := writeBytes(path, payload); err != nil {
				t.Fatal(err)
			}
			if tc.held {
				lease := &OsLock{path: detachLock(id)}
				if !lease.acquire() {
					t.Fatal("could not hold synthetic lease")
				}
				t.Cleanup(lease.release)
			}
			rec, found := runStatusByID(id)
			if tc.author == id {
				if !found || str(rec, "state") != "running" || str(rec, "run_id") != id {
					t.Fatalf("own running record was refused: %v", rec)
				}
			} else if !found || str(rec, "state") != "unreadable" || str(rec, "run_id") != id || !strings.Contains(str(rec, "reason"), path) {
				t.Errorf("foreign running record was not named and refused: %v", rec)
			}
			if readText(path) != string(payload) {
				t.Error("observation rewrote the run receipt")
			}
		})
	}
}

// Missing labels must share the user's wait budget, not each borrow a separate
// one-second observation window before the command checks its deadline again.
func TestWaitSpendsOneBudgetAcrossMissingLabels(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	const own = "already-complete"
	recordEnd(own, M{"run_id": own}, "pass", exitOK, "")
	if got := cmdWait([]string{own, "--timeout", "1"}); got != exitOK {
		t.Fatalf("ordinary ready receipt exited %d, want pass", got)
	}

	start := time.Now()
	got := cmdWait([]string{"never-one", "never-two", "never-three", "never-four", own, "--timeout", "1"})
	if elapsed := time.Since(start); got != exitTimeout || elapsed >= 3*time.Second {
		t.Fatalf("one-second wait exited %d after %s; want timeout without per-label grace periods", got, elapsed)
	}
}

func TestWaitStillObservesReceiptPublishedDuringItsGrace(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	const id = "not-yet-published"
	result := make(chan error, 1)
	go func() {
		time.Sleep(100 * time.Millisecond)
		result <- writeJSON(detachFile(id), M{"run_id": id, "state": "pass", "status": "pass", "exit_code": 0})
	}()
	got := cmdWait([]string{id, "--timeout", "2"})
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if got != exitOK {
		t.Fatalf("receipt published during wait exited %d, want pass", got)
	}
}

// Projection for fixtures that do not need foreground provenance.
func runStatusByID(id string) (M, bool) {
	rec, _, ok := observeRun(id, false)
	return rec, ok
}
