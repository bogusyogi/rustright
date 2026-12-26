package main

import (
	"testing"
	"time"
)

// PID 1 is an inert sentinel below the command's stop/kill guard. Both
// cases have a detached record and no step ledger, so they cannot signal.
func TestDetachedCancelUsesCanonicalRunReceipt(t *testing.T) {
	for _, viaAlias := range []bool{false, true} {
		t.Run(either(viaAlias, "job alias", "direct run id control"), func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			const id, alias, pid = "canonical-run", "workspace-job", 1
			lease := &OsLock{path: detachLock(id)}
			if !lease.acquire() {
				t.Fatal("could not give the detached fixture its canonical lock")
			}
			t.Cleanup(lease.release)
			if err := writeJSON(detachFile(id), M{"run_id": id, "state": "running", "status": "running", "pid": pid,
				"started_at": time.Now().UTC().Format(time.RFC3339)}); err != nil {
				t.Fatal(err)
			}
			if err := writeBytes(p("jobs", alias, "run"), []byte(id+"\n")); err != nil {
				t.Fatal(err)
			}
			query := either(viaAlias, alias, id)
			if rec, ok := runStatus(query); !ok || rec["run_id"] != id || rec["state"] != "running" {
				t.Fatalf("control did not resolve %s to the live canonical run: %v", query, rec)
			}
			code := cmdCancel([]string{query})
			rec := readJSON(detachFile(id))
			if code != exitOK || rec["state"] != "cancelled" || rec["cancel_requested"] != true || isFile(detachFile(alias)) {
				t.Fatalf("cancel %s must update only the canonical run: exit=%d canonical=%v alias=%v",
					query, code, rec, readJSON(detachFile(alias)))
			}
		})
	}
}

func TestMissingRunForCancelAliasDoesNotChangeEarlierResult(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	const existing, alias, missing = "earlier-pass", "job-for-missing-run", "missing-run"
	data := encodeJSON(M{"run_id": existing, "state": "pass", "status": "pass", "exit_code": 0})
	if err := writeBytes(detachFile(existing), data); err != nil {
		t.Fatal(err)
	}
	if err := writeBytes(p("jobs", alias, "run"), []byte(missing+"\n")); err != nil {
		t.Fatal(err)
	}
	if code := cmdCancel([]string{alias}); code != exitUsage || readText(detachFile(existing)) != string(data) ||
		isFile(detachFile(alias)) || isFile(detachFile(missing)) {
		t.Errorf("unknown job alias changed the run store: exit=%d earlier=%s", code, readText(detachFile(existing)))
	}
}
