package main

import "testing"

// An active foreground record is bound to its actual native lease basename.
// A misplaced receipt may block claim admission but cannot be signalled or
// used to pretend a differently named run was stopped.
func TestForegroundCancellationBindsTheHeldLeaseBasename(t *testing.T) {
	for _, own := range []bool{true, false} {
		t.Run(either(own, "matching owner", "misplaced owner"), func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			const id = "native-lease-owner"
			recorded := either(own, id, "different-request")
			f := p("running", id+".json")
			lock := &OsLock{path: p("running", id+".lock")}
			if !lock.acquire() {
				t.Fatal("could not hold scratch foreground lease")
			}
			t.Cleanup(lock.release)
			if err := writeJSON(f, M{"run_id": recorded}); err != nil {
				t.Fatal(err)
			}
			before := readText(f)
			observed, foreground, visible := observeRun(recorded, true)
			if (visible && observed["state"] == "running" && observed["run_id"] == recorded) != own {
				t.Errorf("status attributed a foreground lease to the wrong owner: %v", observed)
			}
			found := visible && foreground
			stopped := found && cancelForeground(recorded, observed) // fixture has no PID or step ledger
			if found != own || stopped || readText(f) != before || !lockHeld(lock.path) {
				t.Fatalf("invalid lease attribution: found=%t stopped=%t receipt=%s", found, stopped, readText(f))
			}
		})
	}
}

func TestClaimTreatsMisplacedHeldReceiptAsUnknownScope(t *testing.T) {
	for _, own := range []bool{true, false} {
		t.Run(either(own, "verifiably unrelated", "unbound scope"), func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			const id = "prior-native-claim"
			f := p("asked", id+".json")
			lock := &OsLock{path: p("asked", id+".lock")}
			if !lock.acquire() {
				t.Fatal("could not hold prior scratch claim")
			}
			t.Cleanup(lock.release)
			if err := writeJSON(f, M{"run_id": either(own, id, "another-request"),
				"repo_key": "nominally-unrelated", "route": "remote", "commit": "another-tip", "workspaces": []any{}}); err != nil {
				t.Fatal(err)
			}
			before := readText(f)
			request := &folderHold{rec: M{"run_id": "next", "route": "remote", "commit": "new-tip", "folder": t.TempDir()}}
			release, err := request.claimBuild("target-repository", nil)
			if release != nil {
				defer release()
			}
			if (err == nil) != own || (release != nil) != own || readText(f) != before || !lockHeld(lock.path) {
				t.Fatalf("unbound scope changed claim authority or receipt: err=%v granted=%t receipt=%s", err, release != nil, readText(f))
			}
		})
	}
}
