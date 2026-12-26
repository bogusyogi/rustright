package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAttack22DirectorySyncFailureKeepsTheWrite: a write that is in place is not reported as not written when its folder cannot be synced;
// the loss on a power failure is said instead (attack 22, 2).
func TestAttack22DirectorySyncFailureKeepsTheWrite(t *testing.T) {
	saved := syncDirB
	t.Cleanup(func() { syncDirB = saved })
	syncDirB = func(string) error { return errors.New("folder sync refused") }
	path := filepath.Join(t.TempDir(), "marker.json")
	var err error
	said := stderrOfA21(t, func() { err = writeBytes(path, []byte("{}\n")) })
	if err != nil {
		t.Errorf("a write that is in place is reported as not written: %v", err)
	}
	if raw, _ := os.ReadFile(path); string(raw) != "{}\n" {
		t.Errorf("the write is not in place: %q", raw)
	}
	if !strings.Contains(said, "may not survive a power loss") {
		t.Errorf("a folder that could not be synced is not said: %q", said)
	}
}

// TestAttack22JobRunIsWholeAndSynced: the run a job belongs to is written through the same writer as its neighbours, synced once (attack 22, 3).
func TestAttack22JobRunIsWholeAndSynced(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	saved := syncFileB
	t.Cleanup(func() { syncFileB = saved })
	synced := 0
	syncFileB = func(f *os.File) error { synced++; return f.Sync() }
	if err := recordJobRunB("job-a22", "run-a22"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(p("jobs", "job-a22", "run"))
	if string(raw) != "run-a22" || synced != 1 {
		t.Errorf("the job's run reads %q after %d syncs: want the run whole and one sync", raw, synced)
	}
}
