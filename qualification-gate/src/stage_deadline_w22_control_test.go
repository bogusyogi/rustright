package main

import (
	"os"
	"path/filepath"
	"testing"
)

func stageDeadlineFixture(t *testing.T, dirs ...string) (string, func(func() float64) (bool, string)) {
	t.Helper()
	return stageProofFixture(t, true, dirs...)
}

func stageProofFixture(t *testing.T, hasProof bool, dirs ...string) (string, func(func() float64) (bool, string)) {
	t.Helper()
	t.Setenv("GATE_HOME", t.TempDir())
	r := newRepo(t)
	r.write("fixture", "producer and consumer input")
	dir := "."
	if len(dirs) != 0 {
		dir = dirs[0]
		r.write(filepath.Join(dir, "ordinary.txt"), "consumer directory")
	}
	sha := r.commit()
	producer := Workspace{ID: "producer", Dir: ".", Kind: "node", Reads: []string{"fixture"}, Build: []Step{{Cmd: "echo producer", Outputs: []string{"payload"}}}}
	consumer := Workspace{ID: "consumer", Dir: dir, Kind: "go", Inputs: []WorkspaceInput{{Workspace: "producer", Output: "payload"}}}
	cfg := &Config{Workspaces: []Workspace{producer, consumer}}
	if hasProof {
		plan, err := workspacePlan(r.dir, sha, cfg, &producer, "build", false)
		if err != nil || len(plan) != 1 {
			t.Fatalf("producer fixture plan: %v (%v)", plan, err)
		}
		target := t.TempDir()
		if err := os.WriteFile(filepath.Join(target, "payload"), []byte("sealed bytes"), 0o644); err != nil {
			t.Fatal(err)
		}
		if why := copyOutputs(target, plan[0]); why != "" {
			t.Fatal(why)
		}
		cachePut(plan[0].Key, "build", "producer", sha, "producer-fixture", 0, "")
	}
	refs, err := inputRefs(r.dir, sha, cfg, &consumer)
	if err != nil || len(refs) != 1 || (refs[0].Sha256 != "") != hasProof {
		t.Fatalf("producer declaration/readiness does not match fixture: %v (%v)", refs, err)
	}
	cwd := filepath.Join(r.dir, filepath.FromSlash(dir))
	stage := func(left func() float64) (bool, string) {
		return stageInputs(r.dir, sha, cfg, &consumer, cwd, digestOf(refs), left)
	}
	return filepath.Join(cwd, ".gate-inputs"), stage
}

func TestStagingWithBudgetPublishesVerifiedCopyAndManifest(t *testing.T) {
	root, stage := stageDeadlineFixture(t)
	if owned, why := stage(func() float64 { return 30 }); !owned || why != "" {
		t.Fatalf("an admitted producer should be staged: owned=%v %q", owned, why)
	}
	if readText(filepath.Join(root, "producer", "payload")) != "sealed bytes" ||
		str(readJSON(filepath.Join(root, "manifest.json")), "schema") != "rightkit.gate-inputs/1" {
		t.Fatal("staging did not write the expected payload and manifest")
	}
}
