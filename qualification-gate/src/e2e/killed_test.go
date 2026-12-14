package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// From acceptance/test_fixes.py (TestsOutsideTheBroker, AfterAKilledRun), ported 11 December 2026: tests run
// outside the broker, a killed runner is reported and the queue moves, and what a killed `gate ci` left is
// closed out by the next one. (That another repository and another workspace build while tests run is held by
// TestCoreTestsOutsideBrokerCancelAndTrim.)

// laneState waits for the record of a job in a lane (running or testing) that names its step's process.
func laneState(t *testing.T, b *envBox, lane, job string) map[string]any {
	t.Helper()
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		paths := []string{filepath.Join(b.home, "state", lane, job+".json")}
		if job == "" {
			paths, _ = filepath.Glob(filepath.Join(b.home, "state", lane, "*.json"))
		}
		for _, path := range paths {
			var st map[string]any
			if raw, err := os.ReadFile(path); err == nil && json.Unmarshal(raw, &st) == nil {
				if pid, _ := st["step_pid"].(float64); pid > 0 {
					return st
				}
			}
		}
	}
	_, status, _ := b.gate("status")
	log, _ := os.ReadFile(filepath.Join(b.home, "logs", "gate.log"))
	t.Fatalf("no job with a running step appeared in the %s lane in a minute\nstatus: %s\nservice log:\n%s", lane, status, log)
	return nil
}

func kill(t *testing.T, pid any) {
	t.Helper()
	n, _ := pid.(float64)
	proc, err := os.FindProcess(int(n))
	if n <= 0 || err != nil || proc.Kill() != nil {
		t.Fatalf("process %v could not be killed: %v", pid, err)
	}
}

func gone(t *testing.T, pid any, what string) {
	t.Helper()
	n, _ := pid.(float64)
	for deadline := time.Now().Add(20 * time.Second); pidAlive(int(n)); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s (pid %d) is still alive", what, int(n))
		}
	}
}

func resultOf(t *testing.T, b *envBox, job string) map[string]any {
	t.Helper()
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if res := jobResult(b, job); res != nil {
			return res
		}
	}
	t.Fatalf("job %s never had a result", job)
	return nil
}

// withATest is one workspace whose tests step sleeps, and another beside it.
func withATest(b *envBox, src, seconds string) {
	b.write("ws/src.txt", src+"\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{
			{"id": "ws", "dir": "ws", "reads": []string{"ws"},
				"b":     []string{stepCmd("step", b.ledger, "one-b", "src.txt", "0.05")},
				"tests": []string{stepCmd("step", b.ledger, "one-test", "src.txt", seconds)}},
			{"id": "other", "dir": "ws", "reads": []string{"ws"}, "b": []string{stepCmd("step", b.ledger, "other-b", "src.txt", "0.05")}},
		},
	})
	b.commit("a workspace with tests")
}

func TestKilledAFailingTestFailsTheJobAndIsNotStored(t *testing.T) {
	b := newBox(t)
	withATest(b, "FAILTEST", "0.05")
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "ws")
	wcode, results := b.waitJobs(reply)
	steps := results[0]["steps"].([]any)
	if wcode != 1 || results[0]["status"] != "fail" || results[0]["outcome"] != "code-failure" || steps[len(steps)-1].(map[string]any)["name"] != "test:1" {
		t.Fatalf("a failing test: %d %v", wcode, results[0])
	}
	if code, out, _ := b.gate("stored", b.repo, "--to", "b", "--workspace", "ws"); code != 1 || !strings.Contains(out, "test:1") {
		t.Fatalf("failed test without outputs was admitted: %d %s", code, out)
	}
	if code, out, _ := b.gate("stored", b.repo, "--to", "preflight", "--workspace", "ws"); code != 0 {
		t.Fatalf("a failed test invalidated preflight: %d %s", code, out)
	}
	_, again := b.runJSON("b", "--workspace", "ws")
	if got := fmt.Sprint(again["jobs"].([]any)[0].(map[string]any)["steps"]); got != "[test:1]" { // b is stored; the test is not
		t.Fatalf("asked again after a failing test, the job's steps are %s", got)
	}
	b.waitJobs(again) // it fails as the first did; the test does not end while it runs
}

func TestKilledARunnerKilledDuringTestsIsReportedAndTheQueueMoves(t *testing.T) {
	b := newBox(t)
	withATest(b, "one", "30")
	b.startServices()
	_, first := b.runJSON("b", "--workspace", "ws")
	job := jobIDs(first)[0]
	marker := laneState(t, b, "testing", job)
	_, second := b.runJSON("b", "--workspace", "other")
	kill(t, marker["runner_pid"])
	if res := resultOf(t, b, job); res["status"] != "interrupted" || res["outcome"] != "infrastructure" {
		t.Fatalf("a job whose runner was killed during its tests: %v", res)
	}
	gone(t, marker["step_pid"], "the test the killed runner had started")
	if wcode, results := b.waitJobs(second); wcode != 0 {
		t.Fatalf("the next job did not run: %v", results)
	}
}

func TestKilledGateCIClosesOutWhatAKilledRunLeftAndThenRuns(t *testing.T) {
	// 6 December: `gate ci` refused a home in which an earlier `gate ci` had been killed, and went on refusing.
	b := newBox(t)
	seedToyRepo(b)
	b.env["GATE_TEST_SLEEP"] = "60"
	first := exec.Command(b.bin, "ci", b.repo, "--to", "b", "--workspace", "ws1", "--json")
	first.Env, first.Dir = b.envList(), b.repo
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	state := laneState(t, b, "running", "")
	_ = first.Process.Kill()
	_, _ = first.Process.Wait()
	kill(t, state["runner_pid"])
	gone(t, state["runner_pid"], "the killed run's runner")
	killed := fmt.Sprint(state["id"])
	if _, err := os.Stat(filepath.Join(b.home, "state", "running", killed+".json")); err != nil {
		t.Fatalf("the killed run left no record to close out: %v", err)
	}
	// and a job the killed run had queued and never started
	queued := "00000000000000000001-aaaaaa"
	never := map[string]any{}
	for k, v := range state {
		never[k] = v
	}
	never["id"], never["workspace"] = queued, "ws2"
	raw, _ := json.Marshal(never)
	if err := os.WriteFile(filepath.Join(b.home, "queue", queued+".json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	b.env["GATE_TEST_SLEEP"] = "0"
	code, reply := b.ciJSON("b", "--workspace", "ws1")
	if code != 0 || reply["final"] != "pass" || len(jobIDs(reply)) != 1 {
		t.Fatalf("gate ci after a killed run: %d %v", code, reply)
	}
	if res := jobResult(b, jobIDs(reply)[0]); res == nil || res["status"] != "pass" {
		t.Fatalf("the request that was asked for: %v", res)
	}
	if left := jobResult(b, killed); left == nil || left["status"] != "interrupted" || left["outcome"] != "infrastructure" {
		t.Fatalf("the killed run's job: %v", left)
	}
	gone(t, state["step_pid"], "the step the killed run had started")
	if res := jobResult(b, queued); res == nil || res["status"] != "cancelled" || res["outcome"] != "cancelled" ||
		!strings.Contains(fmt.Sprint(res["reason"]), "left in the queue by a gate ci that ended first") {
		t.Fatalf("the job the killed run had queued: %v", res)
	}
	labels := ""
	for _, ev := range b.ledgerEvents("step") {
		labels += fmt.Sprint(ev["label"]) + " "
	}
	if labels != "ws1-b " { // only the request that was asked for ran; the killed step wrote nothing
		t.Fatalf("the steps that ran: %s", labels)
	}
	for _, folder := range []string{"queue", "state/running", "state/testing"} {
		if left, _ := os.ReadDir(filepath.Join(b.home, filepath.FromSlash(folder))); len(left) != 0 {
			t.Fatalf("%s is not empty: %v", folder, left)
		}
	}
}

func TestKilledGateCIStillRefusesAHomeInWhichARunnerIsAlive(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	b.env["GATE_TEST_SLEEP"] = "6"
	first := exec.Command(b.bin, "ci", b.repo, "--to", "b", "--workspace", "ws1", "--json")
	first.Env, first.Dir = b.envList(), b.repo
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	state := laneState(t, b, "running", "")
	_ = first.Process.Kill() // the run is killed; its runner is not
	_, _ = first.Process.Wait()
	code, out, errOut := b.gate("ci", b.repo, "--to", "b", "--workspace", "ws1", "--json")
	if code != 3 || !strings.Contains(out+errOut, "unfinished jobs in this home") {
		t.Fatalf("gate ci in a home where a runner is alive: %d\n%s%s", code, out, errOut)
	}
	if res := resultOf(t, b, fmt.Sprint(state["id"])); res["status"] != "pass" { // the runner was left to finish its job
		t.Fatalf("the job whose runner was left alone: %v", res)
	}
}
