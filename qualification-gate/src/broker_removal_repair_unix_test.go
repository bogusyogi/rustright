//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// P041: a step whose stored answer cannot be removed is not run, and is reported as failed. Its command would otherwise run while the
// stale record stays, and a later plan could answer that record as the step's pass.
func TestP041UnremovableRecordStepIsNotRun(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	leaveFolder(t)
	const key = "p041-stored-answer"
	cachePut(key, "test", "app/test", "sha", "", 1, "exit", nil, nil)
	dir := filepath.Dir(cachePath(key))
	if err := os.Chmod(dir, 0o500); err != nil { // no entry in this folder can be removed
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(dir, 0o755) }()
	ran := filepath.Join(t.TempDir(), "ran") // written by the command: it exists only if the step ran
	steps := []planStep{{Name: "test:1", Class: "test", Cmd: "echo ran > " + ran, Key: key, Run: true}}
	report := runSteps(M{"id": "p041", "repo": t.TempDir(), "repo_key": "k", "commit": "sha", "workspace": "app", "deadline": now() + 60},
		steps, false, t.TempDir(), stepEnv(nil), t.TempDir(), &Workspace{ID: "app", Dir: ".", TimeoutS: 60}, "sha", t.TempDir())
	if _, err := os.Stat(ran); err == nil {
		t.Errorf("the step ran although its stored answer could not be removed (report %v)", report)
	}
	if len(report) == 0 || report[0]["status"] != "fail" {
		t.Errorf("the step was not reported as failed: %v", report)
	}
}
