package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestP249 a detached start that fails leaves no run record that says running (P249, 26 December 2026).
func TestP249(t *testing.T) {
	isolatedGate(t)
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", repo}, args...)...)
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=gate", "GIT_AUTHOR_EMAIL=gate@example.org", "GIT_COMMITTER_NAME=gate", "GIT_COMMITTER_EMAIL=gate@example.org")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("commit", "-q", "--allow-empty", "-m", "a commit")
	saved := startDetached
	t.Cleanup(func() { startDetached = saved })
	startDetached = func([]string, []string) (<-chan struct{}, error) { return nil, errors.New("no program to start") }
	a, err := parseArgs([]string{repo}, []string{"commit", "workspace"}, []string{"json", "detach"})
	if err != nil {
		t.Fatal(err)
	}
	if code := detachRun("preflight", a, []string{"preflight", repo, "--detach"}); code == exitOK {
		t.Fatalf("a run that could not start was accepted (exit %d)", code)
	}
	files, _ := filepath.Glob(p("runs", "*.json"))
	if len(files) != 1 {
		t.Fatalf("want one run record, found %d", len(files))
	}
	if rec := readJSON(files[0]); rec["state"] == "running" || rec["status"] == "running" {
		t.Errorf("a run that never started says %v: it holds up runStatus for 10 s", rec["state"])
	}
}
