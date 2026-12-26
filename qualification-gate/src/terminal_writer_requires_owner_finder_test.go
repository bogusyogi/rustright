package main

import "testing"

// A terminal write is a separate admission boundary from initial startup.
// Keep a real fixture lease while reading the late record, as runDetached,
// status recovery, and cancel do, but do not launch/stop any process.
func TestDetachedTerminalWriterCannotFinalizeForeignRecord(t *testing.T) {
	for _, own := range []bool{true, false} {
		t.Run(either(own, "same owner", "foreign owner"), func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			const id = "fixture-terminal-owner"
			lease := &OsLock{path: detachLock(id)}
			if !lease.acquire() {
				t.Fatal("could not hold fixture lease")
			}
			t.Cleanup(lease.release)
			path := detachFile(id)
			if err := writeJSON(path, M{"run_id": either(own, id, "another-run"),
				"state": "running", "status": "running"}); err != nil {
				t.Fatal(err)
			}
			before := readText(path)
			finishRun(id, "cancelled", exitUsage, "fixture stop")
			rec := readJSON(path)
			if own {
				code, ok := num(rec, "exit_code")
				if !ok || int(code) != exitUsage || rec["state"] != "cancelled" || rec["reason"] != "fixture stop" {
					t.Fatalf("valid same-owner result was not recorded: %v", rec)
				}
			} else if readText(path) != before {
				t.Fatalf("terminal writer modified unrelated run evidence: %v", rec)
			}
		})
	}
}
