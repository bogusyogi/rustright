package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFetchDeadlineBoundsCopyOfCommittedNodeInputs(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	files := map[string]string{"pnpm-lock.yaml": "lockfileVersion: '9.0'\n"}
	repo := initFetchRepo(t, files)
	sha, err := gitLine(repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	copyDir := t.TempDir()
	if err := pnpmLockCopy(repo, sha, ".", copyDir, now()+30); err != nil || readText(filepath.Join(copyDir, "pnpm-lock.yaml")) != "lockfileVersion: '9.0'\n" {
		t.Fatalf("control must copy real committed bytes: %v", err)
	}
	// The real copy can warm the process-wide Git cache. Run the slow
	// copy in another repository so its Git reads cannot reuse that answer.
	repo = initFetchRepo(t, files)
	sha, err = gitLine(repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	fake, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(t.TempDir(), "git-copy-trace")
	t.Setenv("FINDER_GIT_COPY_TRACE", trace)
	saved := gitProgram
	gitProgram = func() string { return fake }
	t.Cleanup(func() { gitProgram = saved })
	started := time.Now()
	row, code := fetchWorkspace(repo, sha, "fixture", "finder-copy", &Workspace{ID: "web", Dir: ".", Kind: "node"}, Env{}, now()+2, "pnpm-lock.yaml")
	elapsed := time.Since(started)
	if readText(trace) != "copy started" {
		t.Fatalf("fixture must witness the started Git listing of committed Node inputs: %q", readText(trace))
	}
	if code != exitTimeout || str(row, "status") != "timeout" || elapsed > 5*time.Second {
		t.Fatalf("deadline must also bound an in-flight copy of committed Node inputs (2s cap + 3s scheduling margin): exit=%d row=%v elapsed=%v", code, row, elapsed)
	}
}
