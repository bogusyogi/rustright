//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Unix keeps the open ticket alive across a directory rename. Its original
// path no longer identifies a readable queue: do not treat that as no waiters.
func TestCompileCannotUseUnreadableQueueAfterObtainingTicket(t *testing.T) {
	lane := &OsLock{path: filepath.Join(t.TempDir(), "fixture-lane")}
	queue, displaced := lane.path+".queue", lane.path+".moved"
	try, leave := lane.inTurn("fixture compile")
	defer leave()
	defer lane.release()
	entries, err := os.ReadDir(queue)
	if err != nil || len(entries) != 1 {
		t.Fatalf("fixture requires an actual ticket before displacing the queue: %v %v", entries, err)
	}
	if err := os.Rename(queue, displaced); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(queue, []byte("displaced queue sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	if try() || lane.err == nil || lockHeld(lane.path) {
		t.Fatal("unreadable queue granted the compile lease or hid the filesystem error")
	}
	// Age only the fixture's observed fault; the next failed poll must keep
	// its age, so the normal waiter can stop rather than wait indefinitely.
	lane.since = time.Now().Add(-lockFaultFor)
	if try() {
		t.Fatal("persistent queue fault acquired the lane")
	}
	if err := lane.lasting(); err == nil || !strings.Contains(err.Error(), queue) {
		t.Fatalf("persistent scan fault did not name the queue: %v", err)
	}
	if readText(queue) != "displaced queue sentinel" {
		t.Fatal("admission changed the unrelated queue-path sentinel")
	}
	if err := os.Remove(queue); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(displaced, queue); err != nil {
		t.Fatal(err)
	}
	if !try() || lane.err != nil {
		t.Fatalf("restored original queue did not admit its existing waiter: %v", lane.err)
	}
}
