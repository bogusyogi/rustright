package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUnopenableCompileQueueEntryIsNotAnActualWaitingPeer(t *testing.T) {
	queue := t.TempDir()
	name := "zz-unopenable-not-a-peer"
	path := filepath.Join(queue, name)
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	entry := queueTicketObservation(t, queue, name)
	probe := &OsLock{path: path}
	defer probe.release()
	if !entry.IsDir() || probe.acquire() || probe.err == nil {
		t.Fatalf("fixture must be a visible directory with a real native open failure: %v", probe.err)
	}
	if !lockHeld(path) {
		t.Fatal("fixture must distinguish the old conservative observation from actual contention")
	}
	if compileQueueWaits(queue) {
		t.Fatal("compile scheduling must not report an actual waiting peer on unknown native state")
	}
}
