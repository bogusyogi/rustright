//go:build !windows

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// rowsOfA reads every row of logs/builds.jsonl, in the order written.
func rowsOfA(t *testing.T) []M {
	t.Helper()
	raw, _ := os.ReadFile(p("logs", "builds.jsonl"))
	var rows []M
	for _, line := range splitLines(string(raw)) {
		row := M{}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("a row of builds.jsonl is not JSON: %v\n%s", err, line)
		}
		rows = append(rows, row)
	}
	return rows
}

// TestAttack22WorkspacesEachHaveTheirFigures (round 22, OD-23): a build of two workspaces writes its row with each workspace's seconds,
// crates and steps answered from the store or run, beside the totals. Today the row has the totals only.
func TestAttack22WorkspacesEachHaveTheirFigures(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	defer func() { held = nil }()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	tree, err := treeOf(r.dir, sha)
	if err != nil {
		t.Fatal(err)
	}
	rkey, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	wss := []Workspace{
		{ID: "app", Dir: ".", Kind: "node", TimeoutS: 60, Build: []Step{{Cmd: "true"}}, Tests: []Step{{Cmd: "true"}}},
		{ID: "lib", Dir: ".", Kind: "node", TimeoutS: 60, Build: []Step{{Cmd: "true"}}, Tests: []Step{{Cmd: "true"}}},
	}
	cfg := &Config{repo: r.dir, sha: sha, Workspaces: wss}
	s := &stageRun{repo: r.dir, sha: sha, tree: tree, rkey: rkey, cfg: cfg, named: []string{"app", "lib"}, asked: []string{"app", "lib"}}
	s.buildAndTest("build", []*Workspace{&wss[0], &wss[1]}, false)

	var mine M
	for _, row := range rowsOfA(t) {
		if str(row, "commit") == sha && str(row, "status") != "" {
			mine = row
		}
	}
	if mine == nil {
		t.Fatal("the build wrote no row with a status")
	}
	spaces, _ := mine["per_workspace"].(M)
	for _, id := range []string{"app", "lib"} {
		space, _ := spaces[id].(M)
		for _, key := range []string{"seconds", "crates_built", "crates_reused", "steps_stored", "steps_run"} {
			if _, ok := space[key]; !ok {
				t.Errorf("workspace %s has no %s in the row: %v", id, key, spaces)
			}
		}
	}
	if _, ok := mine["steps_stored"]; !ok {
		t.Errorf("the row has no steps_stored for the whole build: %v", mine)
	}
}

// TestAttack22ABuildThatBeganWritesItsRow (round 22, OD-23): a build whose job records cannot be written is refused after it began,
// and its row says so. Today that end writes no row.
func TestAttack22ABuildThatBeganWritesItsRow(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	defer func() {
		if held != nil {
			held.leave()
		}
		held = nil
	}()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	tree, err := treeOf(r.dir, sha)
	if err != nil {
		t.Fatal(err)
	}
	rkey, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	holdFolder("build", r.dir, sha)
	wss := []Workspace{{ID: "app", Dir: ".", Kind: "node", TimeoutS: 60, Build: []Step{{Cmd: "true"}}, Tests: []Step{{Cmd: "true"}}}}
	cfg := &Config{repo: r.dir, sha: sha, Workspaces: wss}
	s := &stageRun{repo: r.dir, sha: sha, tree: tree, rkey: rkey, cfg: cfg, named: []string{"app"}, asked: []string{"app"}}
	jobs := p("jobs")
	if err := os.RemoveAll(jobs); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jobs, []byte("a file, not a folder"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _ := s.buildAndTest("build", []*Workspace{&wss[0]}, false)
	if code != exitUsage {
		t.Errorf("exit %d, want %d for a build whose job records cannot be written", code, exitUsage)
	}
	found := false
	for _, row := range rowsOfA(t) {
		if str(row, "commit") == sha && str(row, "status") == "refused" {
			found = true
		}
	}
	if !found {
		t.Error("the build began, was refused, and wrote no row with its outcome")
	}
}

// TestAttack22PreflightHasARow (round 22, OD-30): a preflight's time is in logs/builds.jsonl, so that doctor can list its flag.
// Today the preflight writes its flag to the flags log only.
func TestAttack22PreflightHasARow(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	defer func() { held = nil }()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	cfg := &Config{repo: r.dir, sha: sha, probeOnly: true,
		Workspaces: []Workspace{{ID: "app", Dir: ".", Kind: "node", TimeoutS: 60}},
		Checks:     []Check{{ID: "c", Workspace: "app", Cmd: "true", Reads: []string{"."}}}}
	rkey, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := treeOf(r.dir, sha)
	if err != nil {
		t.Fatal(err)
	}
	s := &stageRun{repo: r.dir, sha: sha, tree: tree, rkey: rkey, cfg: cfg, named: []string{"app"}, asked: []string{"app"}}
	if err := s.runPreflight(); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range rowsOfA(t) {
		if str(row, "commit") == sha {
			_, found = num(row, "preflight_seconds")
		}
	}
	if !found {
		t.Error("the preflight wrote no row with preflight_seconds to builds.jsonl")
	}
}

// TestAttack22OldRowsStayReadable (round 22, a guard): a row written before this change still gives the forecast its time, and a
// preflight's row, which has no status, is not a pass for the forecast.
func TestAttack22OldRowsStayReadable(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	repo := filepath.Join(t.TempDir(), "repo")
	old := `{"at":1,"repo":"` + repo + `","commit":"abc","status":"pass","worked_seconds":300,"in_line_seconds":0,"workspaces":"app","forecast_seconds":0,"test_seconds":{}}`
	pre := `{"at":2,"repo":"` + repo + `","commit":"abc","preflight_seconds":30}`
	if err := os.WriteFile(p("logs", "builds.jsonl"), []byte(old+"\n"+pre+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	took, n, _ := forecast(repo, "app")
	if n != 1 || took != 300 {
		t.Errorf("the forecast read %v s from %d rows, want 300 s from 1", took, n)
	}
}
