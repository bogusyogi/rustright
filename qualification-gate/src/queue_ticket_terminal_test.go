package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A denied FIFO ticket has an existing terminal error at the real lane
// waiter: it does not claim the compile lease or present itself as a peer.
func TestCompileWaiterReportsOwnTicketFault(t *testing.T) {
	lane := &OsLock{path: filepath.Join(t.TempDir(), "terminal-ticket-fixture")}
	const evidence = "untouched queue-path evidence"
	if err := os.WriteFile(lane.path+".queue", []byte(evidence), 0o600); err != nil {
		t.Fatal(err)
	}
	// Model an earlier unsuccessful poll without changing the shared fault
	// budget. The real poll must replace this diagnostic with its OS error.
	lane.note(errors.New("an earlier fixture poll failed"))
	lane.since = time.Now().Add(-lockFaultFor)
	t.Cleanup(lane.release)
	got := takeJobLock(lane, M{"deadline": now() + 60}, "fixture compile", 0)
	if !strings.Contains(got, "lock-fault:") || !strings.Contains(got, "terminal-ticket-fixture.queue") {
		t.Fatalf("wanted the terminal ticket-open failure, got %q", got)
	}
	if lockHeld(lane.path) || readText(lane.path+".queue") != evidence {
		t.Fatal("failed admission held the compile lease or removed queue evidence")
	}
}
