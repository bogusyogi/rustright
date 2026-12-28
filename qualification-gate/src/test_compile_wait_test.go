package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A test compile yields to app builds for at most one interval across both queues.
func TestTestCompileWaitIncludesTheQueueForItsTurn(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	oldLimit, oldWait := testsWaitAtMost, inLine.Load()
	defer func() {
		testsWaitAtMost = oldLimit
		inLine.Store(oldWait)
	}()
	testsWaitAtMost = 150 * time.Millisecond
	turn := &OsLock{path: sharedPath("compile-tests.lock")}
	if !turn.acquire() {
		t.Fatal("could not reserve the test compile turn")
	}
	defer turn.release()
	lane := laneLock()
	lane.last = true
	defer lane.release()
	defer leaveLane()
	done := make(chan string, 1)
	go func() { done <- takeLane(lane, M{}) }()
	// Start the hold interval only after the second compile has actually joined.
	until := time.Now().Add(10 * time.Second)
	for {
		if tickets, err := os.ReadDir(turn.path + ".queue"); err == nil && len(tickets) != 0 {
			break
		}
		if time.Now().After(until) {
			turn.release()
			t.Fatalf("no test compile ticket appeared: %s", <-done)
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(testsWaitAtMost + 10*time.Millisecond)
	turn.release()
	if why := <-done; why != "" {
		t.Fatal(why)
	}
	if lane.last {
		t.Fatal("the main lane restarted the full yield interval after the test compile queue used it up")
	}
	if testTurn == nil || !lockHeld(turn.path, true) {
		t.Fatal("promotion lost exclusive ownership of the test compile turn")
	}
}

// Two old test requests are both eligible for promotion. An app already
// waiting during the first test compile must not wait for the second one.
func TestPromotedTestCompilesRespectWaitingApps(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	oldLimit, oldWait := testsWaitAtMost, inLine.Load()
	defer func() { testsWaitAtMost = oldLimit; inLine.Store(oldWait) }()
	testsWaitAtMost = time.Millisecond
	first := laneLock()
	first.last = true
	if why := takeTestTurn(first, time.Now().Add(-testsWaitAtMost)); why != "" {
		t.Fatal(why)
	}
	defer leaveLane()
	tryFirst, leaveFirst := first.inTurn("first test compile")
	defer leaveFirst()
	// Use actual native ticket locks. Both earlier test requests predate
	// this app. It became visible while the first test compiler waited.
	place := time.Now().UnixNano()
	app := &OsLock{path: filepath.Join(first.path+".queue", fmt.Sprintf("%020d-10", place))}
	if !app.acquire() {
		t.Fatal("could not reserve the app's place")
	}
	defer app.release()
	if !tryFirst() {
		t.Fatal("the first aged compiler did not regain its place")
	}
	ownLane = first
	leaveFirst()
	leaveLane()
	next := laneLock()
	defer next.release()
	next.last = true
	if why := takeTestTurn(next, time.Now().Add(-testsWaitAtMost)); why != "" {
		t.Fatal(why)
	}
	tryNext, leaveNext := next.inTurn("second test compile")
	defer leaveNext()
	later := &OsLock{path: filepath.Join(first.path+".queue", fmt.Sprintf("%020d-11", time.Now().UnixNano()+10000))}
	if !later.acquire() {
		t.Fatal("could not reserve a later app's place")
	}
	defer later.release()
	if tryNext() {
		t.Fatal("second expired test compile jumped an app already waiting behind the first")
	}
	app.discardTicket()
	if !tryNext() {
		t.Fatal("an app that came later prevented promotion even after the first app finished")
	}
}

// A killed compiler cannot write a handoff, nor can an older Gate. The
// successor must protect the app already waiting even on its first poll.
func TestTestTurnAfterProcessExit(t *testing.T) {
	if os.Getenv("GATE_TEST_TURN_HOLDER") == "child" {
		turn := &OsLock{path: "compile-tests.lock"}
		lane := &OsLock{path: "compile-lane.lock"}
		if !turn.acquire() || !lane.acquire() || os.WriteFile("ready", nil, 0600) != nil {
			t.Fatal("could not occupy the test turn and lane")
		}
		time.Sleep(time.Minute)
		return
	}
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := fixtureCommand(self, "-test.run=^TestTestTurnAfterProcessExit$")
	child.Dir = sharedPath()
	child.Env = append(os.Environ(), "GATE_TEST_TURN_HOLDER=child")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	}()
	for until := time.Now().Add(20 * time.Second); !exists(sharedPath("ready")); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("predecessor did not get both locks")
		}
	}
	lane := laneLock()
	app := &OsLock{path: filepath.Join(lane.path+".queue", fmt.Sprintf("%020d-12", time.Now().UnixNano()))}
	if !app.acquire() {
		t.Fatal("could not hold app ticket")
	}
	defer app.release()
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err == nil {
		t.Fatal("holder was not killed")
	}
	lane.last = true
	if why := takeTestTurn(lane, time.Now().Add(-testsWaitAtMost)); why != "" {
		t.Fatal(why)
	}
	defer leaveLane()
	defer lane.release()
	try, leave := lane.inTurn("replacement test compiler")
	defer leave()
	if try() {
		t.Fatal("a replacement test compiler passed an app already waiting when its predecessor died")
	}
	app.discardTicket()
	if !try() {
		t.Fatal("the dead predecessor blocked the lane after the app finished")
	}
}

// Ticket order includes a per-run counter. More than one ticket can be
// issued within one clock tick, in particular on Windows.
func TestWaitingAppAtTheSameClockTick(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UnixNano()
	for _, tick := range []int64{now, now + 1} {
		app := &OsLock{path: filepath.Join(dir, fmt.Sprintf("%020d-17", tick))}
		if !app.acquire() {
			t.Fatal("could not hold app ticket")
		}
		floor := afterWaitingApps(dir, now)
		app.discardTicket()
		if floor <= tick {
			t.Errorf("an admitted compiler could overtake app ticket %d at %d, floor %d", tick, now, floor)
		}
	}
}
