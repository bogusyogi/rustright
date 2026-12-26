package main

import (
	"path/filepath"
	"testing"
)

func checkWorkspaceTagKeyFollowsBuildScript(t *testing.T, dirname string, selected bool) {
	t.Helper()
	t.Setenv("GATE_HOME", t.TempDir())
	r := newRepo(t)
	r.write(filepath.Join(dirname, "build.rs"), "// this committed script runs git describe\n")
	r.write("plain.txt", "this selected input does not read tags")
	first := r.commit()
	r.git("tag", "test-release", first)
	r.write("other", "second commit, but the selected commit is unchanged")
	next := r.commit()
	reads := []string{either(selected, ".", "plain.txt")}
	ws := Workspace{ID: "fixture", Dir: ".", Kind: "node", Reads: reads, Build: []Step{{Cmd: "echo build"}}}
	cfg := &Config{Workspaces: []Workspace{ws}}
	plan := func() planStep {
		t.Helper()
		steps, err := workspacePlan(r.dir, first, cfg, &ws, "build", false)
		if err != nil || len(steps) != 1 {
			t.Fatalf("workspace plan: %v (%v)", steps, err)
		}
		return steps[0]
	}
	before := plan()
	r.git("tag", "-f", "test-release", next)
	after := plan()
	if selected && (before.Extra.Tags == "" || after.Extra.Tags == "" || before.Key == after.Key) {
		t.Fatalf("tag change did not invalidate committed build script %q: %q/%q, tags %q/%q", dirname, before.Key, after.Key, before.Extra.Tags, after.Extra.Tags)
	}
	if !selected && (before.Extra.Tags != "" || after.Extra.Tags != "" || before.Key != after.Key) {
		t.Fatalf("unselected build script moved cache key: %q/%q", before.Key, after.Key)
	}
}

func TestWorkspaceTagKeyFollowsOrdinaryBuildScriptPath(t *testing.T) {
	checkWorkspaceTagKeyFollowsBuildScript(t, "crate", true)
}

func TestWorkspaceTagKeyIgnoresUnselectedBuildScript(t *testing.T) {
	checkWorkspaceTagKeyFollowsBuildScript(t, " crate", false)
}
