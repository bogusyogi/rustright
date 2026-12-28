package main

import (
	"testing"
	"time"
)

// A starting detached runner has no PID yet. Its fixture never has a
// signalable PID or an owned step. Release the lease only after the actual
// CLI writes the request, then publish inert PID 1 to stop startup polling.
func TestDetachedCancelUsesCanonicalRunReceipt(t *testing.T) {
	for _, viaAlias := range []bool{false, true} {
		t.Run(either(viaAlias, "job alias", "direct run id control"), func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			const id, alias = "canonical-run", "workspace-job"
			lease := &OsLock{path: detachLock(id)}
			if !lease.acquire() {
				t.Fatal("could not give the detached fixture its canonical lock")
			}
			t.Cleanup(lease.release)
			if err := writeJSON(detachFile(id), M{"run_id": id, "state": "running", "status": "running", "pid": 0,
				"started_at": time.Now().UTC().Format(time.RFC3339)}); err != nil {
				t.Fatal(err)
			}
			if err := writeBytes(p("jobs", alias, "run"), []byte(id+"\n")); err != nil {
				t.Fatal(err)
			}
			query := either(viaAlias, alias, id)
			if rec, ok := runStatusByID(runOf(query)); !ok || rec["run_id"] != id || rec["state"] != "running" {
				t.Fatalf("control did not resolve %s to the live canonical run: %v", query, rec)
			}
			done := make(chan bool, 1)
			go func() {
				deadline := time.Now().Add(2 * time.Second)
				for time.Now().Before(deadline) {
					if isFile(detachCancel(id)) {
						lease.release() // The pending child acknowledges the request without starting.
						done <- true
						return
					}
					time.Sleep(5 * time.Millisecond)
				}
				done <- false
			}()
			code := cmdCancel([]string{query})
			if !<-done {
				t.Fatal("fixture did not observe the real request before releasing the lease")
			}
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

// L344: a live lease is evidence that the cancellation is not complete.
// PID 1 is inert; this fixture never sends an OS signal.
func TestDetachedCancelDoesNotPublishWhileLeaseRemainsHeld(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	const id = "still-held"
	lease := &OsLock{path: detachLock(id)}
	if !lease.acquire() {
		t.Fatal("could not hold the fixture lease")
	}
	t.Cleanup(lease.release)
	if err := writeJSON(detachFile(id), M{"run_id": id, "state": "running", "status": "running", "pid": 1}); err != nil {
		t.Fatal(err)
	}
	code := cmdCancel([]string{id})
	rec := readJSON(detachFile(id))
	if code != exitFailed || rec["state"] != "running" || rec["status"] != "running" ||
		!isFile(detachCancel(id)) || !lockHeld(detachLock(id)) {
		t.Fatalf("must retain live state and acknowledge only the request: exit=%d receipt=%v", code, rec)
	}
}

// Historical direct-owned-step witnesses inspect without stopping.
func stepsLeft(id string) string { return ownedSteps(id, false) }

// The same observer/stop behavior as the production cancel dispatch.
func cmdCancel(args []string) int { return cancelObserved(args, observeRun, cancelProcess) }
