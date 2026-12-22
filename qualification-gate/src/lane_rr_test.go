package main

// Revision 3 (12 December 2026): one machine-wide Cargo build folder, one outputs folder per workspace, one copy of
// the commit per repository, one compile at a time on the machine, and one deadline per request (RR-02 to RR-05).

import (
	"strings"
	"testing"
)

// RR-03: the lane is the machine's, not the gate home's: a gate with another GATE_HOME finds it taken.
func TestTheCompileLaneIsTheMachinesWhateverTheHome(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	first := laneLock()
	if !first.acquire() {
		t.Skip("the machine's compile lane is in use now")
	}
	defer first.release()
	t.Setenv("GATE_HOME", t.TempDir())
	second := laneLock()
	if second.path != first.path {
		t.Fatalf("another home has another lane: %s and %s", first.path, second.path)
	}
	if second.acquire() {
		second.release()
		t.Fatal("a second gate home opened a second compile lane")
	}
	// A job waiting for the lane stops when its request's time is used up (G16) or it is cancelled.
	if why := takeLane(second, M{"deadline": now() - 1}); !strings.HasPrefix(why, "over-deadline") {
		t.Fatalf("a job waited past its deadline: %q", why)
	}
}
