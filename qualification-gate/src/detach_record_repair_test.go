package main

import (
	"os"
	"testing"
)

// TestP045 a cancel written while a detached child starts is kept and the run ends cancelled (P045, 26 December 2026).
func TestP045(t *testing.T) {
	isolatedGate(t)
	const id = "p045-run"
	if err := os.MkdirAll(p("runs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(detachFile(id), M{"run_id": id, "route": "preflight", "state": "running", "status": "running", "pid": 0, "pinned": false,
		"log": p("runs", id+".log"), "args": []string{"--no-such-flag"}}); err != nil {
		t.Fatal(err)
	}
	savedGap, savedFile, savedDetached, savedPinned := recordGap, stepsFile, detachedID, pinned
	savedOut, savedErr := os.Stdout, os.Stderr
	t.Cleanup(func() {
		recordGap, stepsFile, detachedID, pinned = savedGap, savedFile, savedDetached, savedPinned
		os.Stdout, os.Stderr = savedOut, savedErr
	})
	recordGap = func() { // another process writes the cancel in the child's window
		cur := readJSON(detachFile(id))
		cur["cancel_requested"], cur["cancelled_by"] = true, "the request's owner"
		_ = writeJSON(detachFile(id), cur)
	}
	runDetached(id)
	rec := readJSON(detachFile(id))
	if rec["state"] != "cancelled" {
		t.Errorf("a cancel written while the child started was lost: the run ended %v (cancelled_by %v)", rec["state"], rec["cancelled_by"])
	}
}
