package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStopAlreadyRequestedBeforeBuildStepDoesNotStartOrEvict(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	prevEnabled, prevStopped := endOnStop, stopping.Load()
	endOnStop = true
	t.Cleanup(func() { endOnStop = prevEnabled; stopping.Store(prevStopped) })

	for _, cancelled := range []bool{false, true} {
		label := either(cancelled, "stop already requested", "ordinary failed attempt control")
		t.Run(label, func(t *testing.T) {
			stopping.Store(cancelled)
			target, repo, logs := t.TempDir(), t.TempDir(), t.TempDir()
			const key = "previous-passed-step-"
			stepKey := key + either(cancelled, "cancelled", "control")
			marker := filepath.Join(target, ".gate-last-built.json")
			if err := writeJSON(marker, M{"build:1": stepKey}); err != nil {
				t.Fatal(err)
			}
			cachePut(stepKey, "build", "ws/build:1", "previous-revision", "previous-job", 1, "")
			if !cacheGet(stepKey) || str(readJSON(marker), "build:1") != stepKey {
				t.Fatal("fixture did not establish earlier build evidence")
			}
			ws := &Workspace{ID: "ws", Kind: "go", TimeoutS: 60}
			job := M{"id": "new-job", "repo": repo, "deadline": now() + 60}
			step := planStep{Name: "build:1", Class: "build", Key: stepKey, Cmd: "exit 17", Run: true}
			rows := runSteps(job, []planStep{step}, false, repo, stepEnv(nil), logs, ws, "", target)
			if len(rows) != 1 {
				t.Fatalf("want one step row, got %v", rows)
			}
			if !cancelled {
				if str(rows[0], "status") != "fail" || rows[0]["exit"] != 17 || cacheGet(stepKey) || str(readJSON(marker), "build:1") != "" {
					t.Fatalf("control never ran and invalidated the old pass normally: %v", rows)
				}
				return
			}
			files, err := os.ReadDir(logs)
			if err != nil {
				t.Fatal(err)
			}
			if str(rows[0], "status") != "not-run" || str(rows[0], "reason") != "cancelled" || !stopped(rows[0]) || rows[0]["timed_out"] == true ||
				len(files) != 0 || !cacheGet(stepKey) || str(readJSON(marker), "build:1") != stepKey {
				t.Errorf("a pre-existing stop must skip launch, avoid the clock label, and preserve prior evidence: rows=%v logs=%v cache=%v marker=%v",
					rows, files, readJSON(cachePath(stepKey)), readJSON(marker))
			}
		})
	}
}
