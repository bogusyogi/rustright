package main

import (
	"strings"
	"testing"
)

func TestForeignRunningReceiptCannotAuthorizeCancel(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	const id = "selected-run"
	path := detachFile(id)
	lease := &OsLock{path: detachLock(id)}
	if !lease.acquire() {
		t.Fatal("could not acquire fixture lease")
	}
	t.Cleanup(lease.release)
	// No PID is present or later written, and the isolated run has no
	// step ledger. Even the baseline cannot reach a native signal.
	rec := M{"run_id": id, "state": "running", "status": "running"}
	if err := writeJSON(path, rec); err != nil {
		t.Fatal(err)
	}
	if got, ok := runStatusByID(id); !ok || got["state"] != "running" {
		t.Fatalf("valid active fixture not observed: %v", got)
	}
	rec["run_id"] = "foreign-running-owner"
	if err := writeJSON(path, rec); err != nil {
		t.Fatal(err)
	}
	before := readText(path)
	if got, ok := runStatusByID(id); !ok || got["state"] != "unreadable" || !strings.Contains(str(got, "reason"), path) {
		t.Errorf("foreign active record was not named and refused: %v", got)
	}
	if code := cmdCancel([]string{id}); code == exitOK || isFile(detachCancel(id)) || readText(path) != before {
		t.Fatalf("foreign receipt granted stop authority or changed its evidence: exit=%d", code)
	}
}

func TestDetachedStartupRequiresCanonicalReceiptOwner(t *testing.T) {
	for _, exact := range []bool{true, false} {
		t.Run(either(exact, "same owner", "wrong owner"), func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			const id, route = "selected", "fixture-active-owner-route"
			calls := 0
			routes[route] = func([]string) int { calls++; return exitOK }
			beforeSteps, beforeID, beforePinned := stepsFile, detachedID, pinned
			t.Cleanup(func() {
				delete(routes, route)
				stepsFile, detachedID, pinned = beforeSteps, beforeID, beforePinned
			})
			path := detachFile(id)
			if err := writeJSON(path, M{"run_id": either(exact, id, "foreign"), "state": "running",
				"status": "running", "route": route, "pid": 0}); err != nil {
				t.Fatal(err)
			}
			before := readText(path)
			code := runDetached(id)
			if exact {
				if code != exitOK || calls != 1 || readJSON(path)["state"] != "pass" {
					t.Fatalf("same-owner inert route did not run: exit=%d calls=%d", code, calls)
				}
			} else if code != exitDown || calls != 0 || readText(path) != before {
				t.Fatalf("foreign-owner receipt admitted an inert route or changed evidence: exit=%d calls=%d", code, calls)
			}
		})
	}
}
