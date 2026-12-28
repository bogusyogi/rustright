package main

import (
	"errors"
	"testing"
)

func TestDetachedRunnerDoesNotStartWithoutPublishingControlReceipt(t *testing.T) {
	for _, broken := range []bool{true, false} {
		t.Run(either(broken, "publication denied", "publication works"), func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			const id, route = "fixture-pid-publication", "fixture-pid-route"
			beforeSteps, beforeID, beforePinned := stepsFile, detachedID, pinned
			calls := 0
			routes[route] = func([]string) int { calls++; return exitOK }
			t.Cleanup(func() {
				delete(routes, route)
				stepsFile, detachedID, pinned = beforeSteps, beforeID, beforePinned
			})
			path := detachFile(id)
			if err := writeJSON(path, M{"run_id": id, "state": "running", "status": "running", "route": route}); err != nil {
				t.Fatal(err)
			}
			before := readText(path)
			attempted := false
			code := runDetachedPublishing(id, func(destination string, receipt any) error {
				if destination != path || receipt.(M)["run_id"] != id {
					t.Error("publication did not target the admitted receipt")
				}
				attempted = true
				if broken {
					return errors.New("synthetic pid publication failure")
				}
				return writeJSON(destination, receipt)
			})
			if !attempted || lockHeld(detachLock(id)) {
				t.Fatal("fixture publication skipped or runner lease was not released")
			}
			if broken {
				if code != exitDown || calls != 0 || readText(path) != before {
					t.Fatalf("unpublished runner admitted work or changed prior evidence: exit=%d calls=%d", code, calls)
				}
			} else if code != exitOK || calls != 1 || readJSON(path)["state"] != "pass" {
				t.Fatalf("published runner did not execute the inert route: exit=%d calls=%d", code, calls)
			}
		})
	}
}
