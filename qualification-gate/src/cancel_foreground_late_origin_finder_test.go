package main

import "testing"

// Inject a receipt becoming observable only during the status grace. The
// fixture has a real scratch foreground lease but no PID or step ledger.
func TestCancelNeverMakesADetachedMarkerForObservedForeground(t *testing.T) {
	for _, dir := range []string{"asked", "running"} {
		t.Run(dir, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			const id = "fixture-late-foreground"
			path := p(dir, id+".json")
			lease := &OsLock{path: p(dir, id+".lock")}
			if !lease.acquire() {
				t.Fatal("could not obtain fixture foreground lease")
			}
			t.Cleanup(lease.release)
			data := encodeJSON(M{"run_id": id})
			code := cancelObserved([]string{id}, func(selected string, preferAsked bool) (M, bool, bool) {
				if selected != id || !preferAsked || isFile(path) {
					t.Fatalf("unexpected initial observation: selected=%q order=%t", selected, preferAsked)
				}
				if err := writeBytes(path, data); err != nil {
					t.Fatal(err)
				}
				return observeRun(selected, preferAsked)
			}, nil)
			if code != exitFailed || isFile(detachCancel(id)) || readText(path) != string(data) || !lockHeld(lease.path) {
				t.Fatalf("foreground run used detached effects or lost its held state: exit=%d marker=%t", code, isFile(detachCancel(id)))
			}
		})
	}
}
