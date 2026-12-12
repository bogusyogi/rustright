package e2e_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// From acceptance/test_gate.py (MoreBehaviour), ported 11 December 2026.

func toyServed(t *testing.T) *envBox {
	t.Helper()
	b := newBox(t)
	seedToyRepo(b)
	b.startService("serve")
	return b
}

func queued(t *testing.T, b *envBox) []string {
	t.Helper()
	entries, _ := os.ReadDir(filepath.Join(b.home, "queue"))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestMoreTheWorkingTreeIsNeverRead(t *testing.T) {
	b := toyServed(t)
	b.write("ws1/src.txt", "BAD but not committed\n")
	b.write("stray.txt", "untracked\n")
	code, reply := b.runJSON("check")
	if code != 0 || reply["status"] != "pass" || reply["uncommitted"].(float64) != 2 {
		t.Fatalf("with two uncommitted changes: %d %v", code, reply)
	}
	if _, out, errOut := b.gate("run"); !strings.Contains(out+errOut, "2 uncommitted change(s)") {
		t.Fatalf("the plain answer does not count them: %s%s", out, errOut)
	}
	_ = os.Remove(filepath.Join(b.repo, "stray.txt"))
	b.commit("commit the bad line")
	b.write("ws1/src.txt", "fixed, but only in the working tree\n")
	if code, reply = b.runJSON("check"); code != 1 || reply["status"] != "class-a-failed" {
		t.Fatalf("a fix that is not committed was read: %d %v", code, reply)
	}
}

func TestMoreAnOlderCommitCanBeRunByName(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	good := b.git("rev-parse", "HEAD")
	b.write("ws1/src.txt", "BAD\n")
	bad := b.commit("bad")
	b.startService("serve")
	_, reply := b.runJSON("check", "--commit", good)
	if _, counted := reply["uncommitted"]; reply["status"] != "pass" || reply["commit"] != good || counted {
		t.Fatalf("the older commit by name: %v", reply)
	}
	if _, reply = b.runJSON("check"); reply["status"] != "class-a-failed" || reply["commit"] != bad {
		t.Fatalf("the newest commit: %v", reply)
	}
	if _, reply = b.runJSON("check", "--commit", "no-such-thing"); reply["status"] != "error" {
		t.Fatalf("a commit that does not exist: %v", reply)
	}
}

func TestMoreChecksNeverWriteTheDevelopersRepository(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "messy", "cmd": stepCmd("edit", "left-behind.txt", "x")}}})
	b.commit("a check that leaves a file")
	b.startService("serve")
	if _, reply := b.runJSON("check"); reply["status"] != "pass" {
		t.Fatalf("the check: %v", reply)
	}
	if exists(filepath.Join(b.repo, "left-behind.txt")) || b.git("status", "--porcelain") != "" {
		t.Fatalf("the check wrote the developer's repository: %q", b.git("status", "--porcelain"))
	}
	if left, _ := filepath.Glob(filepath.Join(b.home, "builds", "*", "check-src", "left-behind.txt")); len(left) != 1 {
		t.Fatalf("what the check left is not in the gate's copy: %v", left)
	}
}

func TestMoreAMissingOrBrokenStepListIsRefused(t *testing.T) {
	b := newBox(t)
	b.write("a.txt", "x\n")
	b.commit("no step list")
	b.startService("serve")
	_, reply := b.runJSON("check")
	if why, _ := reply["error"].(string); reply["status"] != "no-config" || !strings.Contains(why, "gate.json") {
		t.Fatalf("a commit with no step list: %v", reply)
	}
	b.write("gate.json", `{"checks": [{"id": "a", "cmd": "true", "reads": ["../outside"]}], "extra": 1}`)
	b.commit("a broken step list")
	if _, reply = b.runJSON("check"); reply["status"] != "bad-config" || len(reply["problems"].([]any)) != 2 {
		t.Fatalf("a broken step list: %v", reply)
	}
}

func TestMorePackageRerunsTheBuildItNeedsAndStoresItsOutput(t *testing.T) {
	b := toyPassed(t, "build")
	emptied(b)
	steps := func(reply map[string]any) string {
		jobs, _ := reply["jobs"].([]any)
		if len(jobs) != 1 {
			return fmt.Sprint(reply)
		}
		return fmt.Sprint(jobs[0].(map[string]any)["steps"])
	}
	_, reply := b.runJSON("package", "--workspace", "ws1")
	if steps(reply) != "[package:1]" { // the build just made is not made again
		t.Fatalf("the package after the build: %v", reply)
	}
	code, results := b.waitJobs(reply)
	status := map[string]any{}
	for _, s := range results[0]["steps"].([]any) {
		status[s.(map[string]any)["name"].(string)] = s.(map[string]any)["status"]
	}
	if code != 0 || fmt.Sprint(status) != "map[b:1:cached build:1:cached package:1:pass]" {
		t.Fatalf("the package job: %d %v", code, results[0])
	}
	var stored []string
	_ = filepath.Walk(filepath.Join(b.home, "artifacts"), func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && !strings.HasSuffix(path, ".sums.json") { // the record of what was stored
			stored = append(stored, path)
		}
		return nil
	})
	if len(stored) != 1 || filepath.Base(stored[0]) != "ws1-pack.out" {
		t.Fatalf("what the gate stored: %v", stored)
	}
	// CHANGED FROM 0.4.0, which ran the package step again here. Its output is in the gate's store for these
	// inputs, so it is reused.
	if _, reply = b.runJSON("package", "--workspace", "ws1"); reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("the same package again: %v", reply)
	}
	// the stored output is deleted: it cannot be reused, so it is made again
	_ = os.Remove(stored[0])
	if _, reply = b.runJSON("package", "--workspace", "ws1"); steps(reply) != "[package:1]" {
		t.Fatalf("the package once its stored output is gone: %v", reply)
	}
	code, results = b.waitJobs(reply)
	all := results[0]["steps"].([]any)
	if code != 0 || all[len(all)-1].(map[string]any)["why"] != "its stored output is missing or no longer what was stored" || !exists(stored[0]) {
		t.Fatalf("the package made again: %d %v", code, results[0])
	}
}

func TestMoreASecondJobForABusyWorkspaceQueuesAndRunsAfterTheFirst(t *testing.T) {
	// 9 December 2026, G12: one job at a time per workspace, and a second job for it enters the queue. It was
	// refused as "busy" before.
	b := toyServed(t)
	_, first := b.runJSON("build", "--workspace", "ws1")
	if first["status"] != "queued" {
		t.Fatalf("the first request: %v", first)
	}
	b.write("ws1/src.txt", "one, edited\n")
	b.commit("second")
	code, second := b.runJSON("build", "--workspace", "ws1")
	if code != 0 || second["status"] != "queued" || len(queued(t, b)) != 2 {
		t.Fatalf("a second commit of a busy workspace: %d %v; queue %v", code, second, queued(t, b))
	}
	b.startService("broker")
	_, one := b.waitJobs(first)
	_, two := b.waitJobs(second)
	if one[0]["status"] != "pass" || two[0]["status"] != "pass" {
		t.Fatalf("the two jobs: %v %v", one, two)
	}
	if got, _ := os.ReadFile(filepath.Join(two[0]["target"].(string), "ws1-build.out")); string(got) != "one, edited\n" {
		t.Fatalf("the workspace's product: %q", got)
	}
}

func TestMoreASecondOverlappingRunIsRefusedAndNamesTheFirst(t *testing.T) {
	// CHANGED FROM 0.4.0, which answered with the job already queued. Adrian, 5 Dec: a second run of the same
	// thing is rejected, so the agent can decide to cancel and run again. Contract line AA11.
	b := toyServed(t)
	_, first := b.runJSON("build", "--workspace", "ws1")
	job := jobIDs(first)[0]
	code, second := b.runJSON("build", "--workspace", "ws1")
	busy, _ := second["busy"].([]any)
	if code != 2 || second["status"] != "busy" || len(second["jobs"].([]any)) != 0 || len(busy) != 1 || len(queued(t, b)) != 1 {
		t.Fatalf("the same request again: %d %v", code, second)
	}
	if held := busy[0].(map[string]any); held["workspace"] != "ws1" || held["job"] != job || held["state"] != "queued" {
		t.Fatalf("what the refusal names: %v", held)
	}
	if _, out, errOut := b.gate("run", "--to", "build", "--workspace", "ws1"); !strings.Contains(out+errOut, "already has job "+job+" queued") {
		t.Fatalf("the plain refusal: %s%s", out, errOut)
	}
	// a different stage of the same workspace, and another workspace, are not held
	if _, other := b.runJSON("b", "--workspace", "ws1"); other["status"] != "queued" {
		t.Fatalf("another stage of the same workspace: %v", other)
	}
	if _, other := b.runJSON("build", "--workspace", "ws2"); other["status"] != "queued" {
		t.Fatalf("another workspace: %v", other)
	}
	// one busy workspace refuses the whole request: nothing more is queued
	if _, both := b.runJSON("build"); both["status"] != "busy" || len(both["jobs"].([]any)) != 0 || len(queued(t, b)) != 3 {
		t.Fatalf("the whole repository while one workspace is busy: %v; queue %v", both, queued(t, b))
	}
	if code, out, errOut := b.gate("cancel", job); code != 0 {
		t.Fatalf("gate cancel: %d %s%s", code, out, errOut)
	}
	if _, again := b.runJSON("build", "--workspace", "ws1"); again["status"] != "queued" || jobIDs(again)[0] == job {
		t.Fatalf("after the cancel: %v", again)
	}
}

func TestMoreOnlyTheTimeCapStopsACheck(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "slow", "timeout_s": 1, "cmd": stepCmd("sleep", "30")}}})
	b.commit("a slow check")
	b.startService("serve")
	started := time.Now()
	_, reply := b.runJSON("check")
	checks, _ := classA(reply)
	// The cap is on the check: its own seconds are present and under the 30 s it would sleep. The whole request
	// (admission, Class A) has its own bound, and its wall clock is logged apart.
	whole := time.Since(started)
	t.Logf("the whole request took %s", whole.Round(time.Millisecond))
	if took, ok := checks[0]["seconds"].(float64); !ok || took <= 0 || took >= 15 || checks[0]["status"] != "fail" || checks[0]["timed_out"] != true {
		t.Fatalf("a check past its cap: %v", reply)
	}
	if whole > time.Minute {
		t.Fatalf("a request whose only check is capped at 1 s took %s", whole)
	}
}

func TestMoreARequestWaitingWhenTheServiceRestartsIsStillAnswered(t *testing.T) {
	// coderight job 01796761994642236000-61ee92 (orthic#17): a `--to check` got no answer for its whole 3,600 s
	// and `gate status` said unknown, while the Mac's service ran under a loop that restarts it. A started
	// service deleted every request it found, a waiting one included.
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "slow", "cmd": stepCmd("sleep", "4")}}})
	b.commit("a check that takes four seconds")
	b.startService("serve")
	started := time.Now()
	asker := exec.Command(b.bin, "run", "--to", "check", "--json", "--timeout", "60")
	asker.Env, asker.Dir = b.envList(), b.repo
	var out bytes.Buffer
	asker.Stdout = &out
	if err := asker.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the request to be waiting", func() bool {
		waiting, _ := filepath.Glob(filepath.Join(b.home, "requests", "*.req.json"))
		return len(waiting) > 0
	})
	time.Sleep(time.Second) // the check is running
	b.stopServices()
	b.startService("serve")
	ended := make(chan error, 1)
	go func() { ended <- asker.Wait() }()
	select {
	case <-ended:
	case <-time.After(90 * time.Second):
		_ = asker.Process.Kill()
		t.Fatal("the asker was never answered")
	}
	var reply map[string]any
	_ = json.Unmarshal(out.Bytes(), &reply)
	if asker.ProcessState.ExitCode() != 0 || reply["status"] != "pass" {
		t.Fatalf("the request that was waiting when the service restarted: %d %s", asker.ProcessState.ExitCode(), out.String())
	}
	if time.Since(started) > 40*time.Second {
		t.Fatalf("the asker waited for its time-out: %s", time.Since(started))
	}
}

func TestMoreABrokerRestartReportsTheInterruptedJobAndKeepsTheQueue(t *testing.T) {
	b := toyServed(t)
	_, reply := b.runJSON("b")
	if len(queued(t, b)) != 2 {
		t.Fatalf("the queue: %v", queued(t, b))
	}
	_ = os.MkdirAll(filepath.Join(b.home, "state", "running"), 0o755)
	_ = os.WriteFile(filepath.Join(b.home, "state", "running", "0000-was-running.json"), []byte(`{"id": "0000-was-running", "workspace": "ws1"}`), 0o644)
	b.startService("broker")
	if code, results := b.waitJobs(reply); code != 0 {
		t.Fatalf("the queued jobs: %v", results)
	}
	if old := resultOf(t, b, "0000-was-running"); old["status"] != "interrupted" {
		t.Fatalf("the job that was running when the broker stopped: %v", old)
	}
}
