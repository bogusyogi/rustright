package main

import (
	"fmt"
	"testing"
	"time"
)

func TestPendingCancelDoesNotSignalFromAnUnboundReceipt(t *testing.T) {
	const id = "pending-cancel-owner"
	// This is a synthetic integer sent only to the injected observer.
	const token = 1 << 30
	for _, tc := range []struct {
		name, owner, state, status string
		wantCalls                  int
	}{
		{"current owner", id, "running", "running", 1},
		{"foreign owner", "a-different-run", "running", "running", 0},
		{"terminal owner", id, "cancelled", "cancelled", 0},
		{"contradictory active state", id, "running", "fail", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			path := detachFile(id)
			lease := &OsLock{path: detachLock(id)}
			if !lease.acquire() {
				t.Fatal("could not acquire scratch run lease")
			}
			t.Cleanup(lease.release)
			if err := writeJSON(path, M{"run_id": id, "state": "running", "status": "running"}); err != nil {
				t.Fatal(err)
			}
			replacement := encodeJSON(M{"run_id": tc.owner, "state": tc.state,
				"status": tc.status, "pid": token, "exit_code": exitUsage})
			done := make(chan error, 1)
			go func() {
				for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
					if isFile(detachCancel(id)) {
						done <- writeBytes(path, replacement)
						return
					}
				}
				done <- fmt.Errorf("fixture did not observe the stop request")
			}()
			calls := 0
			code := cancelObserved([]string{id}, observeRun, func(candidate int, _ func() bool) bool {
				if candidate != token {
					t.Errorf("unexpected synthetic signal candidate %d", candidate)
				}
				calls++
				return false // never call native stop/kill or signal a process
			})
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if code != exitFailed || calls != tc.wantCalls || readText(path) != string(replacement) {
				t.Fatalf("wrong terminal or owner admission: exit=%d signals=%d receipt=%s", code, calls, readText(path))
			}
		})
	}
}
