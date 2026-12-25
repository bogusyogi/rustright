package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFetchPostCheckCannotPassAfterRequestDeadline(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	repo := initFetchRepo(t, map[string]string{
		"Cargo.toml": "[package]\nname = \"synthetic\"\nversion = \"0.1.0\"\n",
		"Cargo.lock": "version = 4\n",
	})
	// Native test binary stands in for a successful Cargo fetch on all three
	// systems. No actual package manager or network access is needed.
	slowTool(t, "cargo")
	env := Env{"SLOW_TOOL": "0s", "SystemRoot": os.Getenv("SystemRoot")}
	ws := &Workspace{ID: "fixture", Dir: ".", Kind: "cargo"}
	start := func() (M, int) {
		return fetchWorkspace(repo, "HEAD", "fixture", newID(), ws, env, now()+2, "Cargo.lock")
	}
	if row, code := start(); code != exitOK || str(row, "status") != "pass" {
		t.Fatalf("control with normal Git and a successful fetch must pass: exit=%d row=%v", code, row)
	}

	fake, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(t.TempDir(), "started-post-check")
	original := gitProgram
	t.Setenv("FINDER_FETCH_POSTCHECK_GIT", original())
	t.Setenv("FINDER_FETCH_POSTCHECK_TRACE", trace)
	gitProgram = func() string { return fake }
	t.Cleanup(func() { gitProgram = original })

	began := time.Now()
	row, code := start()
	if got := readText(trace); got != "post-check started" {
		t.Fatalf("the controlled Git status probe must really start, got %q", got)
	}
	if elapsed := time.Since(began); code != exitTimeout || str(row, "status") != "timeout" || elapsed > 5*time.Second {
		t.Fatalf("post-fetch Git verification must stay in the 2s request window (+3s scheduling margin), not certify a late pass: exit=%d row=%v elapsed=%v", code, row, elapsed)
	}
}
