package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func queueTicketObservation(t *testing.T, queue, name string) os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(queue)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(entries, func(entry os.DirEntry) bool { return entry.Name() == name })
	if at < 0 {
		t.Fatalf("queue probe could not see the fixture's entry %q", name)
	}
	return entries[at]
}

func TestCompileTicketProbeSeesAnActuallyHeldPeer(t *testing.T) {
	queue := t.TempDir()
	path := filepath.Join(queue, "00000000000000000001-7")
	holding := &OsLock{path: path}
	if !holding.acquire() {
		t.Fatalf("could not hold native test lock: %v", holding.err)
	}
	defer holding.release()
	entry := queueTicketObservation(t, queue, filepath.Base(path))
	if entry.IsDir() || !compileQueueWaits(queue) {
		t.Fatal("a fully admitted native waiting ticket must count as a peer")
	}
	holding.release()
	if compileQueueWaits(queue) {
		t.Fatal("same visible stale file without a native holder must not count")
	}
}
