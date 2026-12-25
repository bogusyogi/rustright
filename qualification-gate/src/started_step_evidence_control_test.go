package main

import (
	"path/filepath"
	"testing"
)

func TestStartedFailedStepInvalidatesPreviousBuildEvidence(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	const key = "previous-step-key"
	target, repo, logs := t.TempDir(), t.TempDir(), t.TempDir()
	marker := filepath.Join(target, ".gate-last-built.json")
	if err := writeJSON(marker, M{"build:1": key}); err != nil {
		t.Fatal(err)
	}
	cachePut(key, "build", "ws/build:1", "previous-revision", "previous-job", 1, "")
	if !cacheGet(key) || str(readJSON(marker), "build:1") != key {
		t.Fatal("fixture did not establish the earlier pass and target marker")
	}

	ws := &Workspace{ID: "ws", Kind: "go", TimeoutS: 60}
	job := M{"id": "started-job", "repo": repo, "deadline": now() + 60}
	step := planStep{Name: "build:1", Class: "build", Key: key, Cmd: "exit 17", Run: true}
	rows := runSteps(job, []planStep{step}, false, repo, stepEnv(nil), logs, ws, "", target)
	if len(rows) != 1 || str(rows[0], "status") != "fail" || rows[0]["exit"] != 17 {
		t.Fatalf("control command did not actually run and fail: %v", rows)
	}
	if cacheGet(key) || str(readJSON(marker), "build:1") != "" {
		t.Fatalf("a failed attempted step retained stale evidence: cache=%v target=%v", readJSON(cachePath(key)), readJSON(marker))
	}
}
