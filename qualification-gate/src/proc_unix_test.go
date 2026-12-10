//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// The table macOS answers from: one ps for every process, read once. It names
// this process's parent as the system does. Run on Linux too, where ps is the
// same command.
func TestThePsTableNamesAProcesssParent(t *testing.T) {
	if _, err := exec.LookPath("ps"); err != nil {
		t.Skip("no ps here")
	}
	row, ok := psTable()[os.Getpid()]
	if !ok || row[0] != strconv.Itoa(os.Getppid()) || row[1] == "" {
		t.Fatalf("the table says %v for this process; its parent is %d", row, os.Getppid())
	}
}

// A step's command leads a session of its own: whatever runs in that session is
// in the step's tree, and a root that is not this process's session is not
// taken for it on that ground.
func TestAStepsSessionIsItsTree(t *testing.T) {
	sid := syscall.Getpgrp()
	if !inTree(sid) {
		t.Fatal("a process in the step's session was not taken as in its tree")
	}
	if inSession(sid + 1000000) {
		t.Fatal("another session was taken for this process's")
	}
}

// The dispatch `gate ci --to ci` makes after a green run: only for a public
// repository, only for a commit GitHub has, once, and never twice when its
// outcome is not known. gh is a stand-in here that answers as GitHub would and
// notes what it was asked.
func TestCIIsStartedOnceForAPublicPushedCommit(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	t.Setenv("GATE_OWNER_ONLY", "0")
	ensureHome()
	r := newRepo(t)
	r.write("gate.json", `{"checks": [{"id": "a", "cmd": "true"}], "workspaces": [{"id": "w", "dir": ".", "b": ["true"]}], "ci": {"workflow": "ci.yml"}}`)
	sha := r.commit()
	r.git("remote", "add", "origin", "https://github.com/acme/thing.git")
	bin, asked := t.TempDir(), filepath.Join(t.TempDir(), "asked")
	_ = os.WriteFile(filepath.Join(bin, "gh"), []byte(`#!/bin/sh
echo "$*" >> "`+asked+`"
case "$*" in
  "api repos/acme/thing --jq .private") cat "`+bin+`/private" ;;
  "api repos/acme/thing/commits/"*) cat "`+bin+`/pushed" ;;
  "workflow run"*) [ -f "`+bin+`/refuse" ] && { echo "HTTP 422"; exit 1; }; echo "https://github.com/acme/thing/actions/runs/1" ;;
esac
`), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	answer := func(name, text string) { _ = os.WriteFile(filepath.Join(bin, name), []byte(text+"\n"), 0o644) }
	sent := func() int { return strings.Count(readText(asked), "workflow run") }

	answer("private", "true")
	answer("pushed", sha)
	if _, err := dispatchCI(r.dir, sha); err == nil || !strings.Contains(err.Error(), "private") || sent() != 0 {
		t.Fatalf("a private repository was given CI: %v, %d sent", err, sent())
	}
	answer("private", "false")
	answer("pushed", "")
	if _, err := dispatchCI(r.dir, sha); err == nil || !strings.Contains(err.Error(), "not on GitHub") || sent() != 0 {
		t.Fatalf("a commit GitHub does not have was dispatched: %v, %d sent", err, sent())
	}
	answer("pushed", sha)
	answer("refuse", "")
	if _, err := dispatchCI(r.dir, sha); err == nil || sent() != 1 {
		t.Fatalf("a refused dispatch was taken as sent: %v", err)
	}
	remove(filepath.Join(bin, "refuse"))
	got, err := dispatchCI(r.dir, sha)
	if err != nil || str(got, "status") != "dispatched" || sent() != 2 ||
		!strings.Contains(readText(asked), "workflow run ci.yml --repo acme/thing --ref main -f commit="+sha) {
		t.Fatalf("the dispatch: %v %v\n%s", got, err, readText(asked))
	}
	if _, err := dispatchCI(r.dir, sha); err != nil || sent() != 2 {
		t.Fatalf("the same commit was dispatched again: %v, %d sent", err, sent())
	}
	// A dispatch begun and not known to have ended is not sent again.
	r.write("more.txt", "more\n")
	other := r.commit()
	answer("pushed", other)
	_ = writeJSON(p("dispatched", digestOf([]string{"acme/thing", other, "ci.yml"})+".json"), M{"status": "sending"})
	if _, err := dispatchCI(r.dir, other); err == nil || sent() != 2 {
		t.Fatalf("a dispatch of unknown outcome was sent again: %v, %d sent", err, sent())
	}
}
