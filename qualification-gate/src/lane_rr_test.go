package main

// Revision 3 (12 December 2026): one machine-wide Cargo build folder, one outputs folder per workspace, one copy of
// the commit per repository, one compile at a time on the machine, and one deadline per request (RR-02 to RR-05).

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The lane goes to whoever waited longest, not to whoever asks at the right moment; a dead waiter holds nobody up.
func TestTheCompileLaneIsTakenInTheOrderOfArrival(t *testing.T) {
	isolateAccountCache(t)
	holder, first, last := laneLock(), laneLock(), laneLock()
	if !holder.acquire() {
		t.Fatal("a fresh lane was taken")
	}
	dead := filepath.Join(holder.path+".queue", "00000000000000000001-1") // a ticket nobody holds
	if err := writeBytes(dead, nil); err != nil {
		t.Fatal(err)
	}
	tryFirst, leaveFirst := first.inTurn("the lane")
	time.Sleep(20 * time.Millisecond) // Windows' clock moves in steps of up to 16 ms
	tryLast, leaveLast := last.inTurn("the lane")
	defer leaveLast()
	if tryFirst() || tryLast() {
		t.Fatal("a waiter took a lane that was held")
	}
	holder.release()
	if tryLast() {
		t.Fatal("the last to come took the lane before the first")
	}
	if !tryFirst() || exists(dead) {
		t.Fatal("the first to come did not get the free lane, or the dead waiter's ticket stayed")
	}
	leaveFirst()
	first.release()
	if !tryLast() {
		t.Fatal("the last did not get its turn after the first")
	}
	last.release()
}

func TestAStepSaysWhatItBuiltAndWhatItReused(t *testing.T) {
	log := filepath.Join(t.TempDir(), "b.log")
	_ = writeBytes(log, []byte("$ cargo build\n       Fresh a v1.0.0\n       Fresh b v1.0.0\n       Fresh c v1.0.0\n       Dirty d v1.0.0: the file changed\n   Compiling d v1.0.0\n"))
	if got := crateCount(log); got != "  crates: 1 built, 3 reused (75%)" {
		t.Fatalf("the crates of a step: %q", got)
	}
	_ = writeBytes(log, []byte("$ go test ./...\nok\n"))
	if got := crateCount(log); got != "" {
		t.Fatalf("a step without Cargo counted crates: %q", got)
	}
}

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
