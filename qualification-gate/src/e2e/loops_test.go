package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// One test per way the old gate and broker stopped runs that the SSOT records, from acceptance/test_fixes.py
// (LoopCauses), ported 11 December 2026.

func jobResult(b *envBox, job string) map[string]any {
	var res map[string]any
	raw, err := os.ReadFile(filepath.Join(b.home, "jobs", job, "result.json"))
	if err != nil || json.Unmarshal(raw, &res) != nil {
		return nil
	}
	return res
}

func jobIDs(reply map[string]any) (ids []string) {
	for _, j := range reply["jobs"].([]any) {
		ids = append(ids, j.(map[string]any)["job"].(string))
	}
	return ids
}

func TestLoopAnInterruptedJobIsSimplyRunAgain(t *testing.T) {
	// master v6 5.4: a killed run lost its result and the next run then stopped.
	b := newBox(t)
	seedToyRepo(b)
	b.env["GATE_TEST_SLEEP"] = "3"
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "ws1")
	job := jobIDs(reply)[0]
	// Interrupted only once both a live step and its runner are on record: never a pid of 0. The wait is for the job
	// to reach its step on a loaded machine, as laneState waits; the step itself is unchanged.
	runnerPID := 0
	for deadline := time.Now().Add(60 * time.Second); runnerPID == 0 && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		var st map[string]any
		if raw, err := os.ReadFile(filepath.Join(b.home, "state", "running", job+".json")); err == nil && json.Unmarshal(raw, &st) == nil {
			step, _ := st["step_pid"].(float64)
			runner, _ := st["runner_pid"].(float64)
			if step > 0 && runner > 0 {
				runnerPID = int(runner)
			}
		}
	}
	if runnerPID == 0 {
		t.Fatal("the job never had both a running step and a runner on record, so there was nothing to interrupt")
	}
	proc, err := os.FindProcess(runnerPID)
	if err != nil || proc.Kill() != nil {
		t.Fatalf("the runner (pid %d) could not be found and killed: %v", runnerPID, err)
	}
	if wcode, results := b.waitJobs(reply); wcode == 0 || results[0]["status"] != "interrupted" || results[0]["outcome"] != "infrastructure" {
		t.Fatalf("a job whose runner was killed: %d %v", wcode, results)
	}
	_, again := b.runJSON("b", "--workspace", "ws1")
	if again["status"] != "queued" || jobIDs(again)[0] == job {
		t.Fatalf("the same request after an interrupted job: %v", again)
	}
	if wcode, results := b.waitJobs(again); wcode != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the job run again: %d %v", wcode, results)
	}
}
