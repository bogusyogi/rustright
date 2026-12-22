package main

// Revision 3 (12 December 2026): one machine-wide Cargo build folder, one outputs folder per workspace, one copy of
// the commit per repository, one compile at a time on the machine, and one deadline per request (RR-02 to RR-05).

import (
	"testing"
	"time"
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
	// Time in line is not the request's (Prana's hub build, stopped on 22 December 2026 because another build ran first).
	left := 0.2
	job := M{"deadline": now() + left}
	time.AfterFunc(700*time.Millisecond, first.release)
	if why := takeLane(second, job); why != "" {
		t.Fatalf("a job was stopped for the time it waited in line: %q", why)
	}
	defer second.release()
	if d, _ := num(job, "deadline"); d-now() < left/2 || d-now() > left+0.1 {
		t.Fatalf("after its wait the job has %.2f s, want the %.2f s it had", d-now(), left)
	}
}
