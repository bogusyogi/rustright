package main

import "testing"

// Simulate a delayed detached child at its CLI entry point. The route does
// no work except mark invocation. No process is spawned or signalled.
func TestDetachedChildCannotStartAfterCancellation(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		requested   bool
		wantCalls   int
		wantState   string
	}{
		{"already terminal", "cancelled", true, 0, "cancelled"},
		{"request while pending", "running", true, 0, "cancelled"},
		{"no cancellation control", "running", false, 1, "pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			const id, route = "late-child", "test-late-child-synthetic-route"
			calls := 0
			routes[route] = func([]string) int { calls++; return exitOK }
			priorSteps, priorID, priorPinned := stepsFile, detachedID, pinned
			t.Cleanup(func() {
				delete(routes, route)
				stepsFile, detachedID, pinned = priorSteps, priorID, priorPinned
			})
			if err := writeJSON(detachFile(id), M{"run_id": id, "route": route,
				"state": tc.state, "status": tc.state, "pid": 0, "cancel_requested": tc.requested}); err != nil {
				t.Fatal(err)
			}
			prior := readText(detachFile(id))
			code := runDetached(id)
			rec := readJSON(detachFile(id))
			if calls != tc.wantCalls || rec["state"] != tc.wantState || (code == exitOK) != (tc.wantCalls == 1) {
				t.Fatalf("unexpected detached start: calls=%d exit=%d receipt=%v", calls, code, rec)
			}
			if tc.state == "cancelled" && readText(detachFile(id)) != prior {
				t.Fatal("the late child changed the already terminal receipt")
			}
		})
	}
}
