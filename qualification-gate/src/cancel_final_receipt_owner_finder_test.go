package main

import (
	"fmt"
	"testing"
	"time"
)

// An observer may see a new end between making the request and confirming
// it. A conclusion belongs only to the selected run. No PID is ever written
// and there is no step ledger, so the baseline cannot signal a process.
func TestCancelConfirmationCannotUseForeignTerminalReceipt(t *testing.T) {
	for _, own := range []bool{true, false} {
		t.Run(either(own, "same owner", "foreign terminal"), func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			const id = "selected-cancel"
			path := detachFile(id)
			lease := &OsLock{path: detachLock(id)}
			if !lease.acquire() {
				t.Fatal("could not obtain fixture lease")
			}
			t.Cleanup(lease.release)
			if err := writeJSON(path, M{"run_id": id, "state": "running", "status": "running",
				"started_at": time.Now().UTC().Format(time.RFC3339)}); err != nil {
				t.Fatal(err)
			}
			terminal := encodeJSON(M{"run_id": either(own, id, "foreign-cancelled"),
				"state": "cancelled", "status": "cancelled", "exit_code": exitUsage})
			done := make(chan error, 1)
			go func() {
				for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
					if isFile(detachCancel(id)) {
						err := writeBytes(path, terminal)
						lease.release()
						done <- err
						return
					}
				}
				done <- fmt.Errorf("fixture did not observe cancellation request")
			}()
			got := cmdCancel([]string{id})
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if got != either(own, exitOK, exitFailed) || readText(path) != string(terminal) {
				t.Fatalf("wrong receipt confirmation or modified evidence: exit=%d result=%s", got, readText(path))
			}
		})
	}
}
