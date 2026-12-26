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
		pid                        float64
		wantCalls                  int
		mockSaysStopped            bool
	}{
		{"current owner", id, "running", "running", token, 1, false},
		{"mock success without lease release", id, "running", "running", token, 1, true},
		{"foreign owner", "a-different-run", "running", "running", token, 0, false},
		{"terminal owner", id, "cancelled", "cancelled", token, 0, false},
		{"contradictory active state", id, "running", "fail", token, 0, false},
		{"fractional PID", id, "running", "running", token + 0.5, 0, false},
		{"PID exceeds signed range", id, "running", "running", 1 << 31, 0, false},
		{"kernel PID is not a signal target", id, "running", "running", 1, 0, false},
		{"negative PID is not a signal target", id, "running", "running", -token, 0, false},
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
				"status": tc.status, "pid": tc.pid, "exit_code": exitUsage})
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
			code := cancelObserved([]string{id}, observeRun, func(candidate int, peerHeld func() bool) bool {
				if candidate != token || !peerHeld() {
					t.Errorf("unexpected synthetic signal candidate or missing peer lease: %d", candidate)
				}
				calls++
				return tc.mockSaysStopped // final acquisition must not trust this mock as release evidence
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
