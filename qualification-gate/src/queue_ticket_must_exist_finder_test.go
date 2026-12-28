package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A malformed queue directory is not evidence that there are no waiters.
// No production home, process, or active lease is touched by this fixture.
func TestCompileLeaseRequiresAnOwnedFIFOTicket(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		t.Run(either(blocked, "ticket directory is a file", "writable queue control"), func(t *testing.T) {
			lane := &OsLock{path: filepath.Join(t.TempDir(), "fixture-lane")}
			if blocked {
				if err := os.WriteFile(lane.path+".queue", []byte("must remain untouched"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			try, leave := lane.inTurn("fixture compile")
			defer leave()
			defer lane.release()
			if got := try(); got == blocked {
				t.Fatalf("compile lease granted=%t with queue blocked=%t", got, blocked)
			}
			if blocked {
				if lane.err == nil || readText(lane.path+".queue") != "must remain untouched" {
					t.Fatal("denied ticket must retain original evidence and its actionable lock error")
				}
				if err := os.Remove(lane.path + ".queue"); err != nil {
					t.Fatal(err)
				}
				if !try() || lane.err != nil {
					t.Fatalf("same waiter failed to acquire after queue recovery: %v", lane.err)
				}
			}
		})
	}
}
