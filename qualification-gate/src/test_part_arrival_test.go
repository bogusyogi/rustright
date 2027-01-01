package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Same native ticket fixture, varying only the secondary floor. An older
// request rejoins after a peer queued. A third request arrives still later.
func TestSecondaryTicketOrderAcrossParts(t *testing.T) {
	old := arrived
	defer func() { arrived = old }()
	base := time.Now().Add(-time.Minute)
	arrived = base
	for _, tc := range []struct {
		name  string
		floor int64
		first bool
	}{
		{"request age", 0, true},
		{"part arrival", base.Add(2 * time.Second).UnixNano(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lock := &OsLock{path: filepath.Join(t.TempDir(), "compile-tests.lock"), floor: tc.floor}
			defer lock.release()
			ticket := func(delta time.Duration) *OsLock {
				l := &OsLock{path: filepath.Join(lock.path+".queue", fmt.Sprintf("%020d-10", base.Add(delta).UnixNano()))}
				if !l.acquire() {
					t.Fatal("cannot reserve ticket")
				}
				t.Cleanup(l.release)
				return l
			}
			peer := ticket(time.Second)
			try, leave := lock.inTurn("second part")
			defer leave()
			ticket(3 * time.Second)
			if got := try(); got != tc.first {
				t.Fatalf("second part admitted before waiting peer: %v", got)
			}
			if !tc.first {
				peer.discardTicket()
				if !try() {
					t.Fatal("later arrival starved the waiting part")
				}
			}
		})
	}
}

// Check the real broker call site while holding the turn. Inspect the queued
// ticket before releasing it so the test never depends on which goroutine ran first.
func TestSecondaryTurnUsesPartArrival(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	old := arrived
	defer func() { arrived = old }()
	came := time.Now()
	arrived = came.Add(-time.Hour)
	heldTurn := &OsLock{path: sharedPath("compile-tests.lock")}
	if !heldTurn.acquire() {
		t.Fatal("cannot hold turn")
	}
	done := make(chan string, 1)
	go func() { done <- takeTestTurn(laneLock(), came) }()
	defer func() {
		heldTurn.release()
		if why := <-done; why != "" {
			t.Error(why)
		}
		leaveLane()
	}()
	want := fmt.Sprintf("%020d-%d", came.UnixNano(), os.Getpid())
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if entries, err := os.ReadDir(heldTurn.path + ".queue"); err == nil && len(entries) > 0 {
			if len(entries) != 1 || entries[0].Name() != want {
				t.Errorf("expected one ticket at part arrival %s, got %v", want, entries)
			}
			return
		}
	}
	t.Fatal("part never queued")
}
