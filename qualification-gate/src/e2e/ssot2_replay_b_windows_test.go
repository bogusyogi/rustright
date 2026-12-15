//go:build windows

package e2e_test

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// ssot2ReplayBOpenAlone opens a file the way a writer in the middle of its write has it on Windows: for reading,
// shared with no one, so that every other open of it fails with a sharing violation until it is closed. It retries
// while the gate itself has the file open, and returns the close.
func ssot2ReplayBOpenAlone(t *testing.T, path string) func() {
	t.Helper()
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		h, err := syscall.CreateFile(name, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
		if err == nil {
			return func() { _ = syscall.CloseHandle(h) }
		}
	}
	t.Fatalf("could not open %s alone", path)
	return nil
}

// L179, the Windows handoff: three Windows journeys read a queued job's record while a writer had it open. An
// accepted ID is asked for while the record of the lane it is in is open and unreadable; it is never unknown.
func TestL179AnAcceptedJobWhoseRecordIsOpenElsewhereIsNeverReportedUnknown(t *testing.T) {
	b, job, release := ssotLifecycleHeld(t)
	records := []string{filepath.Join(b.home, "state", "running", job+".json")}
	for _, record := range records {
		closeIt := ssot2ReplayBOpenAlone(t, record)
		for i := 0; i < 15; i++ {
			_, out, errOut := b.gate("status", job)
			if text := strings.ToLower(out + errOut); strings.Contains(text, "unknown") || !strings.Contains(text, "running") {
				closeIt()
				t.Fatalf("an accepted job whose running record was open elsewhere: %s%s", out, errOut)
			}
		}
		closeIt()
	}
	release()
	res := resultOf(t, b, job)
	if res["status"] != "pass" {
		t.Fatalf("the held job: %v", res)
	}
	closeIt := ssot2ReplayBOpenAlone(t, filepath.Join(b.home, "jobs", job, "result.json"))
	defer closeIt()
	for i := 0; i < 15; i++ {
		if _, out, errOut := b.gate("status", job); strings.Contains(strings.ToLower(out+errOut), "unknown") {
			t.Fatalf("a finished job whose result record was open elsewhere was unknown: %s%s", out, errOut)
		}
	}
}
