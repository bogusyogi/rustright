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

// A rebuild nothing accounts for is noted where the owner sees it: the gate's
// own log, and one issue of the gate's own repository on GitHub, naming the
// repository built, commented on after it is opened. Under GitHub Actions it goes to the run's summary instead.
func TestARebuildNothingAccountsForIsNotedOnGitHub(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	t.Setenv("GITHUB_ACTIONS", "")
	ensureHome()
	r := newRepo(t)
	r.write("a.txt", "a\n")
	sha := r.commit()
	r.git("remote", "add", "origin", "git@github.com:acme/thing.git")
	bin, asked := t.TempDir(), filepath.Join(t.TempDir(), "asked")
	_ = os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\necho \"$*\" >> \""+asked+"\"\ncase \"$*\" in *issues\\ -f*) echo 7 ;; esac\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	miss := func() {
		noteMiss(r.dir, M{"commit": sha, "workspace": "app", "step": "build:1", "job": "j1", "what": "serde was\nrebuilt"})
	}
	miss()
	miss()
	said := readText(asked)
	if strings.Count(said, "api repos/") != 2 || !strings.HasPrefix(said, "api repos/bogusyogi/rustright/issues -f title=Gate: rebuilds nothing accounts for") ||
		!strings.Contains(said, "\napi repos/bogusyogi/rustright/issues/7/comments -f body=acme/thing `"+sha+"` workspace `app`, step `build:1`") ||
		!strings.HasSuffix(said, "serde was rebuilt\n") {
		t.Fatalf("GitHub was told:\n%s", said)
	}
	host, _ := os.Hostname()
	if log := readText(p("logs", "cache-misses.jsonl")); strings.Count(log, "\n") != 2 || !strings.Contains(log, `"workspace": "app"`) ||
		host != "" && strings.Contains(readText(asked), host) {
		t.Fatalf("the gate's own log, or the machine's name sent out:\n%s", log)
	}
	summary := filepath.Join(t.TempDir(), "summary.md")
	t.Setenv("GITHUB_ACTIONS", "true")
	t.Setenv("GITHUB_STEP_SUMMARY", summary)
	miss()
	if !strings.Contains(readText(summary), "a rebuild nothing accounts for") || strings.Count(readText(asked), "api repos/") != 2 {
		t.Fatalf("under GitHub Actions: summary %q, gh asked %q", readText(summary), readText(asked))
	}
}
