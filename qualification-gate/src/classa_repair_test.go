package main

import (
	"os"
	"path/filepath"
	"testing"
)

// P119: a Stage 1 check that compiles Go (go vet, go test -c, go build) is refused by name before any check starts.
func TestP119(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	defer func() { held = nil }()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	for _, cmd := range []string{"go vet ./...", "go test -c -o x ./pkg", "go -C sub build ./...", `sh -c "go test ./..."`, "go list -export ./...", "/opt/homebrew/bin/go build ."} {
		started := filepath.Join(t.TempDir(), "started") // written after the command: it exists only if the check ran
		cfg := &Config{repo: r.dir, sha: sha, probeOnly: true, Workspaces: []Workspace{{ID: "app", Dir: "."}},
			Checks: []Check{{ID: "go-check", Workspace: "app", Cmd: cmd + "; echo ran > " + started, Reads: []string{"."}}}}
		_, err := classARun(r.dir, sha, cfg, []string{"app"}, false, "k", t.TempDir(), now()+60)
		if err == nil {
			t.Errorf("%q: a Stage 1 check that compiles Go was not refused", cmd)
		}
		if _, statErr := os.Stat(started); statErr == nil {
			t.Errorf("%q: the check started", cmd)
		}
	}
	// the case that must still pass: a check that compiles nothing runs and passes
	ok := &Config{repo: r.dir, sha: sha, probeOnly: true, Workspaces: []Workspace{{ID: "app", Dir: "."}},
		Checks: []Check{{ID: "plain", Workspace: "app", Cmd: "echo fine; echo cargo go gone", Reads: []string{"."}}}}
	if doc, err := classARun(r.dir, sha, ok, []string{"app"}, false, "k", t.TempDir(), now()+60); err != nil || doc["status"] != "pass" {
		t.Errorf("a check that compiles nothing did not pass: %v %v", doc, err)
	}
}
