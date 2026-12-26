package main

import (
	"os"
	"strings"
	"testing"
)

// A hard filesystem error is not evidence of a live runner. The malformed
// lock is scratch-only; the record has no PID and no step ledger.
func TestDetachedCancelDoesNotTreatAnUnopenableLeaseAsOwned(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	const id = "fixture-lock-fault"
	if err := writeJSON(detachFile(id), M{"run_id": id, "state": "running", "status": "running",
		"started_at": "2000-01-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(detachLock(id), 0o700); err != nil {
		t.Fatal(err)
	}
	probe := &OsLock{path: detachLock(id)}
	defer probe.release()
	if probe.acquire() || probe.err == nil {
		t.Fatalf("fixture did not cause a hard native lock-open fault: %v", probe.err)
	}
	before := readText(detachFile(id))
	rec, ok := runStatusByID(id)
	if !ok || rec["state"] != "unreadable" || !strings.Contains(str(rec, "reason"), detachLock(id)) {
		t.Errorf("hard lease fault was represented as a runnable owner: %v", rec)
	}
	if code := cmdCancel([]string{id}); code == exitOK || isFile(detachCancel(id)) ||
		!isDir(detachLock(id)) || readText(detachFile(id)) != before {
		t.Fatalf("hard lock fault granted stop authority or changed evidence: exit=%d", code)
	}
}
