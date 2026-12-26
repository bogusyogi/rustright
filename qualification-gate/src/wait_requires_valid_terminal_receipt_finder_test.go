package main

import (
	"strings"
	"testing"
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
				if !found || got != exitOK || rec["state"] != "pass" {
					t.Fatalf("coherent receipt was not accepted: exit=%d receipt=%v", got, rec)
				}
			} else if !found || got != exitUsage || rec["state"] != "unreadable" || !strings.Contains(str(rec, "reason"), path) {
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
