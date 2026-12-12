package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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

func TestLoopLockFilesLeftOnDiskStopNothing(t *testing.T) {
	// SSOT 5.5: 11 runs stopped on a run lock. A lock here is held by the operating system for a live process,
	// so a file a dead one left means nothing and nobody clears one by hand.
	b := newBox(t)
	seedToyRepo(b)
	for _, name := range []string{"state/gate.lock", "state/broker.lock", "state/runner.lock", "leases/" + strings.Repeat("ab", 16)} {
		path := filepath.Join(b.home, filepath.FromSlash(name))
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte("left by a process that died\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b.startServices()
	_, reply := b.runJSON("b")
	if wcode, results := b.waitJobs(reply); wcode != 0 || reply["status"] != "queued" {
		t.Fatalf("with lock files and a lease left on disk: %v %v", reply["status"], results)
	}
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

func TestLoopEveryResultSaysWhichKindItIs(t *testing.T) {
	// "Did not start", "the code failed" and "the machine failed" are treated differently downstream. The gate
	// says which, so nothing guesses from an exit code.
	b := newBox(t)
	seedToyRepo(b)
	sha := b.git("rev-parse", "HEAD")
	b.startService("serve")
	_, reply := b.runJSON("b")
	ids := jobIDs(reply)
	if len(ids) != 2 {
		t.Fatalf("two workspaces, so two jobs: %v", reply)
	}
	first, second := ids[0], ids[1]
	if code, out, errOut := b.gate("cancel", second); code != 0 {
		t.Fatalf("cancel of a queued job: %d %s%s", code, out, errOut)
	}
	if res := jobResult(b, second); res == nil || res["status"] != "cancelled" || res["outcome"] != "cancelled" || len(res["steps"].([]any)) != 0 {
		t.Fatalf("a cancelled queued job: %v", res)
	}
	if code, out, errOut := b.gate("wait", second, "--timeout", "5"); code != 1 || !strings.Contains(out+errOut, "cancelled") { // never reported as a pass
		t.Fatalf("waiting on a cancelled job: %d %s%s", code, out, errOut)
	}
	forged, _ := json.Marshal(map[string]any{"repo": b.repo, "commit": sha, "workspace": "ws1", "to": "b"})
	if err := os.WriteFile(filepath.Join(b.home, "queue", "0000-forged.json"), forged, 0o644); err != nil {
		t.Fatal(err)
	}
	b.startService("broker")
	b.gate("wait", first, "0000-forged", "--timeout", "60")
	if one, two := jobResult(b, first), jobResult(b, "0000-forged"); one == nil || two == nil || one["outcome"] != "pass" || two["outcome"] != "refused" {
		t.Fatalf("a real job and a job file the gate did not write: %v and %v", one, two)
	}
	b.write("ws1/src.txt", "FAILB\n")
	b.commit("the code fails")
	_, reply = b.runJSON("b", "--workspace", "ws1")
	if _, results := b.waitJobs(reply); results[0]["status"] != "fail" || results[0]["outcome"] != "code-failure" {
		t.Fatalf("a step of the code that fails: %v", results[0])
	}
	if _, out, errOut := b.gate("status", "no-such-job"); !strings.Contains(out+errOut, "unknown") {
		t.Fatalf("a job that does not exist: %s%s", out, errOut)
	}
}
