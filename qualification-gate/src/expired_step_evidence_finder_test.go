package main

import (
	"path/filepath"
	"testing"
)

// A refused-to-start step never touched build products. It must not evict
// evidence from a previous run; keep real invalidation for steps that start.
func TestExpiredStepPreservesPreviousBuildEvidence(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	const key = "previous-step-key"
	target, repo, logs := t.TempDir(), t.TempDir(), t.TempDir()
	marker := filepath.Join(target, ".gate-last-built.json")
	if err := writeJSON(marker, M{"build:1": key}); err != nil {
		t.Fatal(err)
	}
	cachePut(key, "build", "ws/build:1", "previous-revision", "previous-job", 1, "")
	if !cacheGet(key) || str(readJSON(marker), "build:1") != key {
		t.Fatal("fixture did not establish the earlier cache pass and target marker")
	}

	ws := &Workspace{ID: "ws", TimeoutS: 60}
	job := M{"id": "expired-job", "repo": repo, "deadline": now() - 1}
	step := planStep{Name: "build:1", Class: "build", Key: key, Run: true}
	rows := runSteps(job, []planStep{step}, false, repo, Env{}, logs, ws, "", target)
	if len(rows) != 1 || str(rows[0], "status") != "not-run" || str(rows[0], "reason") != "over-deadline" || !stopped(rows[0]) {
		t.Fatalf("expired run was not refused as a not-started step: %v", rows)
	}
	if !cacheGet(key) || str(readJSON(marker), "build:1") != key {
		t.Fatalf("an unstarted step evicted prior evidence: cache=%v target=%v", readJSON(cachePath(key)), readJSON(marker))
	}
}
