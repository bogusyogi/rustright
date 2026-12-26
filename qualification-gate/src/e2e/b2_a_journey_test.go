//go:build !windows

package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestP245 (26 December 2026): a cancel while a build waits for its repository's results lock ends as cancelled, and is not
// reported as a result that could not be written. The lock is held by another process, as another build's write would hold it.
func TestP245CancelWhileTheResultsLockIsWaitedForIsCancelled(t *testing.T) {
	j := newJourney(t)
	j.write("src.txt", "x\n")
	hold := j.held(filepath.Join(j.tmp, "hold-build"))
	j.writeConfig(map[string]any{"workspaces": []map[string]any{space("ws", map[string]any{"build": []string{stepCmd("hold", hold)}, "tests": []string{stepCmd("pass")}})}})
	j.commit("a build that is cancelled while it waits for the results lock")

	building := j.start(j.repo, "build", "--workspace", "ws")
	until(t, "the build is at its steps", func() bool { return readOr(hold+".pid") != "" })

	// The repository's folder under the Gate home is the one the build's own locks made; its results lock is held from here.
	folders, _ := filepath.Glob(filepath.Join(j.home, "builds", "*"))
	if len(folders) != 1 {
		t.Fatalf("expected one build folder under the Gate home, got %v", folders)
	}
	lane, err := os.OpenFile(filepath.Join(folders[0], "results.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lane.Close() }()
	if err := syscall.Flock(int(lane.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	letGo(t, hold)
	building.says("waiting for another build's results to be written")
	if err := building.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	code := building.ends()
	errOut := building.err()

	if strings.Contains(errOut, "could not be written") {
		t.Errorf("a cancel in the results wait is reported as a write that failed:\n%s", errOut)
	}
	if !strings.Contains(errOut, "cancelled while it waited for another build's results to be written") {
		t.Errorf("the cancel is not said:\n%s", errOut)
	}
	if code != 2 { // exitUsage: the code the other waits give
		t.Errorf("exit %d, want 2 (the code a refused wait gives)\n%s", code, errOut)
	}
}

// TestAJobWithoutItsRecordIsNotStarted (audit of stages.go, 26 December 2026): a job whose run record cannot be written is not
// started. cancel and wait find a job by that record, so a job without it would be looked for under the wrong name. The Gate home's
// jobs folder is made a file, so no record can be made in it.
func TestAJobWithoutItsRecordIsNotStarted(t *testing.T) {
	j := newJourney(t)
	j.write("src.txt", "x\n")
	j.writeConfig(map[string]any{"workspaces": []map[string]any{space("ws", map[string]any{"build": []string{stepCmd("pass")}, "tests": []string{stepCmd("pass")}})}})
	j.commit("a build whose job record cannot be written")
	jobs := filepath.Join(j.home, "jobs")
	if err := os.RemoveAll(jobs); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jobs, []byte("not a folder"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := j.gate("build", "--workspace", "ws")
	if !strings.Contains(errOut, "the record of this job could not be written") {
		t.Errorf("a job with no record is not refused:\n%s", errOut)
	}
	if code != 2 {
		t.Errorf("exit %d, want 2 (a refused start)\n%s", code, errOut)
	}
}
