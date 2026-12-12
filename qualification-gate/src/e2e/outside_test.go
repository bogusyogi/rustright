package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// From acceptance/test_fixes.py (TestsOutsideTheBroker, CancelByName, AStepThatNeverEnds), ported 11 December
// 2026. Adrian, 5 December: tests build through the broker and run outside it; a second run of the same thing is
// rejected "so agent can decide to cancel and rerun". And a step that is still running has no audit mark.

// repoWithTests makes a repository at dir: one workspace with b, build and tests, and another beside it.
func repoWithTests(b *envBox, dir, name, seconds string) {
	b.t.Helper()
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		_ = os.MkdirAll(dir, 0o755)
		b.gitIn(dir, "init", "-q")
		b.gitIn(dir, "config", "user.email", "e2e@orthic.local")
		b.gitIn(dir, "config", "user.name", "E2E")
		b.gitIn(dir, "config", "core.autocrlf", "false")
	}
	step := func(label, s string) []string {
		return []string{stepCmd("step", b.ledger, name+"-"+label, "src.txt", s)}
	}
	tests := step("test", seconds)
	if hold, held := strings.CutPrefix(seconds, "hold:"); held { // the tests stay running until the file is removed
		tests = append(step("test", "0.05"), stepCmd("hold", hold))
	}
	cfg, _ := json.Marshal(withStandard(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{
			{"id": "ws", "dir": "ws", "reads": []string{"ws"}, "b": step("b", "0.05"), "build": step("build", "0.05"), "tests": tests},
			{"id": "other", "dir": "ws", "reads": []string{"ws"}, "b": step("other-b", "0.05")},
		},
	}))
	_ = os.MkdirAll(filepath.Join(dir, "ws"), 0o755)
	for rel, text := range map[string]string{"ws/src.txt": name + "\n", "gate.json": string(cfg)} {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), []byte(text), 0o644); err != nil {
			b.t.Fatal(err)
		}
	}
	b.gitIn(dir, "add", "-A")
	b.gitIn(dir, "commit", "-q", "-m", "first")
}

func askIn(t *testing.T, b *envBox, dir, to string, extra ...string) map[string]any {
	t.Helper()
	code, out, errOut := b.gateIn(dir, append([]string{"run", "--to", to, "--json"}, extra...)...)
	var reply map[string]any
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatalf("gate run in %s: %d %s%s", dir, code, out, errOut)
	}
	return reply
}

func busyWith(t *testing.T, reply map[string]any, job, state string) {
	t.Helper()
	busy, _ := reply["busy"].([]any)
	if reply["status"] != "busy" || len(busy) == 0 || busy[0].(map[string]any)["job"] != job || busy[0].(map[string]any)["state"] != state {
		t.Fatalf("the same request while its job is %s: %v", state, reply)
	}
}

func labelled(events []map[string]any, label string) map[string]any {
	for _, e := range events {
		if e["label"] == label {
			return e
		}
	}
	return nil
}

func TestOutsideAnotherRepositoryBuildsWhileTheTestsRun(t *testing.T) {
	b := newBox(t)
	other := filepath.Join(b.tmp, "repo2")
	// The tests are held until the other work has finished: no window of seconds to race on a loaded machine.
	hold := filepath.Join(b.tmp, "one-tests-hold")
	_ = os.WriteFile(hold, nil, 0o644)
	defer os.Remove(hold)
	repoWithTests(b, b.repo, "one", "hold:"+hold)
	repoWithTests(b, other, "two", "0.1")
	b.startServices()
	first := askIn(t, b, b.repo, "b", "--workspace", "ws")
	waitFor(t, "one-b to run", func() bool { return len(b.ledgerEvents("step")) > 0 })
	second := askIn(t, b, other, "b", "--workspace", "ws")      // another repository
	third := askIn(t, b, b.repo, "b", "--workspace", "other")   // another workspace of this one
	fourth := askIn(t, b, b.repo, "build", "--workspace", "ws") // the same workspace
	var jobs []string
	for _, reply := range []map[string]any{first, second, third, fourth} {
		ids := jobIDs(reply)
		if len(ids) != 1 {
			t.Fatalf("a request was not queued: %v", reply)
		}
		jobs = append(jobs, ids[0])
	}
	laneState(t, b, "testing", jobs[0])
	if _, out, errOut := b.gate("status", jobs[0]); !strings.Contains(out+errOut, "testing") {
		t.Fatalf("gate status of a job in its tests: %s%s", out, errOut)
	}
	// the first has not answered yet: asking for the same thing is refused
	busyWith(t, askIn(t, b, b.repo, "b", "--workspace", "ws"), jobs[0], "testing")
	// other work finishes while these tests are still running: the tests hold up neither another repository nor
	// another workspace
	if code, out, errOut := b.gate("wait", "--timeout", "120", jobs[1], jobs[2]); code != 0 {
		t.Fatalf("another repository's and another workspace's jobs beside the tests: %d %s%s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(b.home, "state", "testing", jobs[0]+".json")); err != nil {
		t.Fatal("the tests had ended before the other work finished, so nothing was shown")
	}
	released := float64(time.Now().UnixNano()) / 1e9
	_ = os.Remove(hold)
	if code, out, errOut := b.gate(append([]string{"wait", "--timeout", "120"}, jobs...)...); code != 0 {
		t.Fatalf("the four jobs: %d %s%s", code, out, errOut)
	}
	steps, test := b.ledgerEvents("step"), labelled(b.ledgerEvents("test"), "one-test")
	if test == nil {
		t.Fatalf("the tests never ran: %v", b.ledgerEvents(""))
	}
	// the same workspace's next job waited: its copy and target were in use
	if start := labelled(steps, "one-build")["start"].(float64); start < released {
		t.Fatalf("the same workspace's next job started at %v, before its tests were released at %v", start, released)
	}
	// tests run with no lease, so they cannot compile
	if test["lease"] != "" || test["lane"] != "test" {
		t.Fatalf("the tests ran with a lease or outside the test lane: %v", test)
	}
	var ran []string
	for _, s := range jobResult(b, jobs[0])["steps"].([]any) {
		ran = append(ran, fmt.Sprint(s.(map[string]any)["name"], " ", s.(map[string]any)["status"]))
	}
	if fmt.Sprint(ran) != "[b:1 pass test:1 pass test:2 pass]" {
		t.Fatalf("the first job's steps: %v", ran)
	}
	// a test pass is stored: the same commit again has nothing to run
	servedWhole(t, askIn(t, b, b.repo, "b", "--workspace", "ws"))
}

func TestOutsideARunningJobIsCancelledByNameAndTheNextOneRuns(t *testing.T) {
	b := newBox(t)
	b.write("ws/src.txt", "slow\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"}, "b": []string{stepCmd("slowif", "src.txt", "60")}}},
	})
	b.commit("slow")
	b.startServices()
	_, first := b.runJSON("b")
	job := jobIDs(first)[0]
	running := laneState(t, b, "running", job)
	_, again := b.runJSON("b")
	busyWith(t, again, job, "running")
	if _, out, errOut := b.gate("run", "--to", "b"); !strings.Contains(out+errOut, "cancel it and ask again") {
		t.Fatalf("the refusal does not say what to do: %s%s", out, errOut)
	}
	started := time.Now()
	code, out, errOut := b.gate("cancel", job)
	if code != 0 || !strings.Contains(out+errOut, "cancelled running job") || time.Since(started) > 20*time.Second {
		t.Fatalf("gate cancel after %s: %d %s%s", time.Since(started), code, out, errOut)
	}
	result := jobResult(b, job)
	if result == nil || result["status"] != "cancelled" || result["outcome"] != "cancelled" {
		t.Fatalf("the cancelled job: %v", result)
	}
	gone(t, running["step_pid"], "the cancelled job's step")
	if code, _, _ := b.gate("wait", job, "--timeout", "5"); code != 1 { // never read as a pass
		t.Fatalf("gate wait on a cancelled job: %d", code)
	}
	if code, _, _ := b.gate("cancel", job); code != 1 { // nothing left to cancel
		t.Fatalf("a second cancel: %d", code)
	}
	// nothing was stored for the cancelled run; a new commit goes straight in
	b.write("ws/src.txt", "fast\n")
	b.commit("fast")
	_, reply := b.runJSON("b")
	if code, results := b.waitJobs(reply); reply["status"] != "queued" || code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the next commit: %v %d %v", reply, code, results)
	}
	_, reply = b.runJSON("b", "--commit", result["commit"].(string))
	if reply["status"] != "queued" { // the cancelled commit has no stored pass
		t.Fatalf("the cancelled commit asked again: %v", reply)
	}
	b.gate("cancel", jobIDs(reply)[0])
}

func TestOutsideAStepHasNoAuditMarkWhileItRuns(t *testing.T) {
	// A runner killed in the middle of a step never reports on it. What the step last passed with must not be
	// what the next run is judged by (found by the lab).
	b := newBox(t)
	b.write("src.txt", "one\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "b": []string{stepCmd("fresh", b.ledger)}}},
	})
	b.commit("a step that reports what cargo would")
	b.startServices()
	_, reply := b.runJSON("b")
	if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the first build: %d %v", code, results)
	}
	found, _ := filepath.Glob(filepath.Join(b.home, "builds", "*", "audit", "ws.json"))
	if len(found) != 1 {
		t.Fatalf("the audit's marks for the workspace: %v", found)
	}
	marks := func() map[string]any {
		var m map[string]any
		raw, _ := os.ReadFile(found[0])
		_ = json.Unmarshal(raw, &m)
		return m
	}
	if len(marks()) != 1 { // it passed: its mark is there
		t.Fatalf("after a pass: %v", marks())
	}
	b.write("src.txt", "two\n")
	b.commit("another commit")
	hold := b.ledger + ".hold"
	_ = os.WriteFile(hold, nil, 0o644)
	_ = os.WriteFile(b.ledger, nil, 0o644)
	_, reply = b.runJSON("b")
	waitFor(t, "the step to start", func() bool { return len(b.ledgerEvents("step")) > 0 })
	during := marks()
	_ = os.Remove(hold)
	if during == nil || len(during) != 0 { // and nothing says it passed
		t.Fatalf("while the step runs, the audit still holds: %v", during)
	}
	if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the second build: %d %v", code, results)
	}
	if len(marks()) != 1 {
		t.Fatalf("after the second pass: %v", marks())
	}
}
