//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAttack24UnfinishedNoteSaysItWasNotWritten: a build folder that cannot be written says so, when the unfinished note cannot be kept (attack 24, 1).
func TestAttack24UnfinishedNoteSaysItWasNotWritten(t *testing.T) {
	isolatedGate(t)
	root, err := sharedRoot()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
	if said := stderrOfA21(t, noteUnfinished); !strings.Contains(said, "could not be written") {
		t.Errorf("an unfinished note that cannot be written is not said: %q", said)
	}
}

// TestAttack24CompileMarkerRefusedWhenNotWritten: a compile whose marker cannot be written is refused, so no unit is taken for done (attack 24, 2).
func TestAttack24CompileMarkerRefusedWhenNotWritten(t *testing.T) {
	isolatedGate(t)
	root, err := sharedRoot()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
	if err := noteCompilingB(); err == nil {
		t.Error("a compile marker that cannot be written reports no error: the compile would start without it")
	}
}

// TestAttack24UnstoredPassSaysSo: a pass that cannot be stored says so, and the step runs again next time (attack 24, 3).
func TestAttack24UnstoredPassSaysSo(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	if err := os.MkdirAll(p("cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p("cache"), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(p("cache"), 0o755) })
	said := stderrOfA21(t, func() { cachePut("ab12cd", "check", "fmt-x", "c1", "job1", 1, "cmd", nil, nil) })
	if !strings.Contains(said, "could not be stored") {
		t.Errorf("a pass that is not stored says nothing: %q", said)
	}
}

// TestAttack24RunWithoutItsPidDoesNotStart: a run whose pid cannot be recorded does not start its route, so nothing runs that cannot be found or stopped
// (attack 24, 4).
func TestAttack24RunWithoutItsPidDoesNotStart(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	savedID, savedPinned := detachedID, pinned
	t.Cleanup(func() { detachedID, pinned = savedID, savedPinned })
	const id = "a24-run"
	logPath := p("runs", id+".log")
	if err := writeJSON(detachFile(id), M{"run_id": id, "route": "preflight", "state": "running", "status": "running", "pid": 0, "log": logPath, "args": []string{}}); err != nil {
		t.Fatal(err)
	}
	lock, err := os.Create(detachLock(id)) // made before the folder is closed: the lock is taken, not made
	if err != nil {
		t.Fatal(err)
	}
	_ = lock.Close()
	dir := p("runs")
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if code := runDetached(id); code == exitOK {
		t.Errorf("a run whose pid cannot be recorded exits %d", code)
	}
	if exists(logPath) {
		t.Error("the run started: its log was opened although its pid was not recorded")
	}
}

// TestAttack24RefusalNotRecordedSaysSo: a GitHub refusal that cannot be recorded says so, and that the next ask sends the same request again
// (attack 24, 5).
func TestAttack24RefusalNotRecordedSaysSo(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	r := &stageRun{sha: mutantsSHA, tree: "tree1", rkey: "rk1"}
	dir := filepath.Dir(startFile(r))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	bin := t.TempDir()
	// GitHub refuses the dispatch, and the folder of the start record closes before the refusal is written.
	writeFakeTool(t, bin, "gh", "chmod a-w \""+dir+"\"\nprintf 'HTTP/2.0 422 Unprocessable Entity\\n\\n{\"message\":\"no\"}\\n'\nexit 1", "")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, problem := r.startRun("o/r", "ci.yml", "main")
	if !strings.Contains(problem, "could not be recorded") {
		t.Errorf("a refusal that is not recorded says nothing: %q", problem)
	}
}
