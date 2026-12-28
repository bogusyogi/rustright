package main

import (
	"testing"
	"time"
)

// An admitted detached runner always writes both active state fields.
// Contradictory active evidence is not permission to run or finalize.
func TestDetachedActiveReceiptMustBeCoherent(t *testing.T) {
	for _, status := range []string{"running", "fail", ""} {
		t.Run("status="+status, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			const id, route = "fixture-active-status", "fixture-active-status-route"
			path := detachFile(id)
			beforeSteps, beforeID, beforePinned := stepsFile, detachedID, pinned
			calls := 0
			routes[route] = func([]string) int { calls++; return exitOK }
			t.Cleanup(func() {
				delete(routes, route)
				stepsFile, detachedID, pinned = beforeSteps, beforeID, beforePinned
			})
			payload := encodeJSON(M{"run_id": id, "state": "running", "status": status,
				"route": route, "started_at": time.Now().UTC().Format(time.RFC3339)})
			seed := func() {
				if err := writeBytes(path, payload); err != nil {
					t.Fatal(err)
				}
			}
			seed()
			state := either(status == "running", "running", "unreadable")
			if got, ok := runStatusByID(id); !ok || got["state"] != state || readText(path) != string(payload) {
				t.Errorf("active status projection is not coherent: %v", got)
			}
			if code := runDetached(id); status == "running" {
				if code != exitOK || calls != 1 || readJSON(path)["state"] != "pass" {
					t.Errorf("valid inert route did not run: exit=%d calls=%d", code, calls)
				}
			} else if code != exitDown || calls != 0 || readText(path) != string(payload) {
				t.Errorf("contradictory receipt started a route or lost evidence: exit=%d calls=%d", code, calls)
			}
			seed()
			lease := &OsLock{path: detachLock(id)}
			if !lease.acquire() {
				t.Fatal("terminal writer fixture could not obtain its lease")
			}
			t.Cleanup(lease.release)
			finishRun(id, "cancelled", exitUsage, "fixture cancellation")
			if status == "running" {
				if got := readJSON(path); got["state"] != "cancelled" {
					t.Errorf("real terminal writer rejected coherent active receipt: %v", got)
				}
			} else if readText(path) != string(payload) {
				t.Error("real terminal writer overwrote contradictory active evidence")
			}
		})
	}
}
