package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSealWriteFailureRetainsOldArtifactAndRetractsTargetMarker(t *testing.T) {
	step, target, run := markerRollbackFixture(t)
	seal, saved := sumsFile(step.Key), sumsFile(step.Key)+".saved"
	original := readText(seal)
	if original == "" {
		t.Fatal("no prior seal to protect")
	}
	if err := os.Rename(seal, saved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(seal, 0o755); err != nil {
		t.Fatal(err)
	}
	if row := run(); row["status"] != "fail" || strings.Contains(str(row, "tail"), "could not persist target pass") {
		t.Fatalf("the seal operation, not the marker operation, should fail: %v", row)
	}
	if got := str(readJSON(filepath.Join(target, ".gate-last-built.json")), step.Name); got != "" {
		t.Fatalf("failed replacement kept candidate target marker %q", got)
	}
	if err := os.Remove(seal); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(saved, seal); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(p("artifacts", step.Key, "app"))
	if err != nil || string(got) != "last good" || readText(seal) != original || !outputsStored(step.Key, step.Outputs) {
		t.Fatalf("prior bytes and seal did not survive: %q, %v", got, err)
	}
}

func TestOutputlessBuildStillRecordsMarkerAndWarmsNextPlan(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	r := newRepo(t)
	r.write("input", "unchanged")
	sha := r.commit()
	rkey, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	ws := &Workspace{ID: "app", Dir: ".", Kind: "node", TimeoutS: 30, Reads: []string{"input"},
		Build: []Step{{Cmd: "echo controlled-outputless-step"}}}
	cfg := &Config{}
	plan := func() planStep {
		t.Helper()
		steps, err := workspacePlan(r.dir, sha, cfg, ws, "build", true)
		if err != nil || len(steps) != 1 {
			t.Fatalf("expected one outputless step: %v (%v)", steps, err)
		}
		return steps[0]
	}
	step := plan()
	if !step.Run {
		t.Fatal("the first step must start cold")
	}
	target := outputsDir(rkey, ws.ID)
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	job := M{"repo": r.dir, "id": "outputless-job", "repo_key": rkey}
	if rows := runSteps(job, []planStep{step}, false, r.dir, stepEnv(nil), t.TempDir(), ws, sha, target); len(rows) != 1 || rows[0]["status"] != "pass" {
		t.Fatalf("outputless build did not pass: %v", rows)
	}
	if got := plan(); got.Key != step.Key || got.Run || !got.Hit {
		t.Fatalf("the unchanged second plan did not reuse the recorded pass: %+v", got)
	}
}

func TestUnavailablePriorCacheRetirementRefusesBeforeStartingStep(t *testing.T) {
	step, target, run := markerRollbackFixture(t)
	cache := cachePath(step.Key)
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "cannot-remove-nonempty"), []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	row := run()
	if row["status"] != "fail" || !strings.Contains(str(row, "tail"), "could not invalidate cached pass") {
		t.Fatalf("did not stop at the failed cache retirement: %v", row)
	}
	if got, err := os.ReadFile(filepath.Join(target, "app")); err != nil || string(got) != "last good" {
		t.Fatalf("step touched live output after cache retirement failed: %q, %v", got, err)
	}
}
