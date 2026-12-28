package main

import (
	"path/filepath"
	"slices"
	"testing"
)

func checkUniqueStagedInputs(t *testing.T, names []string) {
	t.Helper()
	t.Setenv("GATE_HOME", t.TempDir())
	r := newRepo(t)
	r.write("fixture", "real producer inputs")
	sha := r.commit()
	producer := Workspace{ID: "producer", Dir: ".", Kind: "node", Reads: []string{"fixture"}, Build: []Step{{Cmd: "echo producer", Outputs: []string{"a", "b"}}}}
	consumer := Workspace{ID: "consumer", Dir: ".", Kind: "go", Toolchain: "go1.27.5", Tests: []Step{{Cmd: "go test ./..."}}}
	for _, name := range names {
		consumer.Inputs = append(consumer.Inputs, WorkspaceInput{Workspace: "producer", Output: name})
	}
	cfg, err := parseConfig(string(encodeJSON(Config{Workspaces: []Workspace{producer, consumer}, Checks: []Check{{ID: "check", Kind: "node", Cmd: "echo preflight"}}})), "fixture")
	if err != nil || len(cfg.workspace("consumer").Inputs) != len(names) {
		t.Fatalf("fixture must parse and preserve its explicit declarations: %v", err)
	}
	plan, err := workspacePlan(r.dir, sha, cfg, cfg.workspace("producer"), "build", false)
	if err != nil || len(plan) != 1 {
		t.Fatalf("producer plan: %v (%v)", plan, err)
	}
	target := t.TempDir()
	for _, name := range []string{"a", "b"} {
		if err := writeBytes(filepath.Join(target, name), []byte("sealed bytes for "+name)); err != nil {
			t.Fatal(err)
		}
	}
	if why := copyOutputs(target, plan[0]); why != "" {
		t.Fatal(why)
	}
	cachePut(plan[0].Key, "build", "producer", sha, "producer-fixture", 0, "")
	refs, err := inputRefs(r.dir, sha, cfg, cfg.workspace("consumer"))
	if err != nil || len(refs) != 2 || refs[0].Rel != "b" || refs[1].Rel != "a" || refs[0].Sha256 == "" || refs[1].Sha256 == "" {
		t.Fatalf("expected two distinct verified outputs in first-declaration order: %v (%v)", refs, err)
	}
	if owned, why := stageInputs(r.dir, sha, cfg, cfg.workspace("consumer"), r.dir, digestOf(refs), func() float64 { return 30 }); !owned || why != "" {
		t.Fatalf("staging verified copies: owned=%v %q", owned, why)
	}
	root := filepath.Join(r.dir, ".gate-inputs")
	defer func() { _ = dropInputs(root) }()
	var got []string
	for _, row := range objs(readJSON(filepath.Join(root, "manifest.json"))["entries"]) {
		name := str(row, "rel")
		got = append(got, name)
		if readText(filepath.Join(root, "producer", name)) != "sealed bytes for "+name {
			t.Fatalf("wrong staged contents for %q", name)
		}
	}
	if !slices.Equal(got, []string{"b", "a"}) {
		t.Fatalf("manifest has duplicate or reordered entries: %v", got)
	}
}

func TestDistinctStagedOutputsKeepDeclarationOrder(t *testing.T) {
	checkUniqueStagedInputs(t, []string{"b", "a"})
}
