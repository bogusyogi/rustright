package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Workspace planning marks a live target as used. A rejected Class B request
// has no workspace runner to consume a speculative joint Clippy plan.
func TestClassBFailureDoesNotPlanUnstartedJointLints(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	prior := held
	t.Cleanup(func() { held = prior })
	held = nil
	repo := initFetchRepo(t, map[string]string{"source.txt": "fixture"})
	sha, err := headOf(repo, 0)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := treeOf(repo, sha)
	if err != nil {
		t.Fatal(err)
	}
	key, err := repoKey(repo)
	if err != nil {
		t.Fatal(err)
	}
	ws := Workspace{ID: "fixture", Dir: ".", Kind: "node", B: []Step{
		{Cmd: "cargo clippy -p fixture --all-targets --no-deps --locked --release -- -D warnings"},
	}} // deliberately plans a Cargo-shaped lint but does not execute Cargo
	run := &stageRun{repo: repo, sha: sha, tree: tree, rkey: key, named: []string{ws.ID}, asked: []string{ws.ID},
		cfg: &Config{Workspaces: []Workspace{ws}, Checks: []Check{{ID: "class-b", Dir: ".", Kind: "node", Lint: true, Cmd: "echo class-b-started && exit 19"}}}}
	selected := []*Workspace{&run.cfg.Workspaces[0]}
	marker := filepath.Join(outputsDir(key, ws.ID), ".gate-last-built.json")
	if err := writeJSON(marker, M{}); err != nil {
		t.Fatal(err)
	}
	modTime := func() time.Time {
		t.Helper()
		info, err := os.Stat(marker)
		if err != nil {
			t.Fatal(err)
		}
		return info.ModTime()
	}
	reset := func() time.Time {
		t.Helper()
		old := time.Unix(946684800, 0)
		if err := os.Chtimes(marker, old, old); err != nil {
			t.Fatal(err)
		}
		return modTime()
	}
	old := reset()
	jobs := []M{{}}
	run.lintTogether("build", selected, jobs)
	if modTime().Equal(old) || jobs[0]["lint_with"] == nil {
		t.Fatal("eligible success-side joint planning did not exercise the real marker observation")
	}
	old = reset()
	run.cfg.Parallel = true
	standIn := p("state", "no-cargo", "cargo"+exeSuffix)
	code, doc := run.buildAndTest("build", selected, false)
	if code == exitOK || str(doc, "status") != "fail" {
		t.Fatalf("Class B did not fail the request: exit=%d doc=%v", code, doc)
	}
	if log := readText(p("logs", "checks", key, sha[:12], "class-b.log")); !strings.Contains(log, "\nclass-b-started") {
		t.Fatalf("the failing Class B command did not actually run: %q", log)
	}
	if got := modTime(); !got.Equal(old) {
		t.Errorf("unstarted joint lint unnecessarily observed its target: %v changed to %v", old, got)
	}
	if _, err := os.Stat(standIn); !os.IsNotExist(err) {
		t.Errorf("unstarted parallel tests should not create their Cargo stand-in: %v", err)
	}

	// A successful Class B must still run parallel-build initialization.
	// A lint-only request exercises the initialization without using Cargo.
	t.Setenv("GATE_HOME", t.TempDir())
	run.began, run.cfg.Checks, run.asked = 0, nil, nil
	code, doc = run.buildAndTest("build", nil, false)
	if code != exitOK || str(doc, "status") != "pass" || !isFile(p("state", "no-cargo", "cargo"+exeSuffix)) {
		t.Fatalf("admitted parallel build did not prepare its stand-in: exit=%d doc=%v", code, doc)
	}
}
