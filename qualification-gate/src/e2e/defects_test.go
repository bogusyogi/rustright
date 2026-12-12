package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// From acceptance/test_gate.py (ReportedDefects, PerFileChecks, SetupSteps), ported 11 December 2026. Each
// defect found in review of 0.2.0, kept as a test; the per-file check; and setup steps.

func product(t *testing.T, result map[string]any, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(result["target"].(string), name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestDefectAskingForAnOlderCommitRebuildsItsOutput(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	first := b.git("rev-parse", "HEAD")
	b.startServices()
	built := func(extra ...string) (map[string]any, map[string]any) {
		t.Helper()
		_, reply := b.runJSON("build", extra...)
		code, results := b.waitJobs(reply)
		if reply["status"] != "queued" || code != 0 {
			t.Fatalf("building %v: %v %v", extra, reply, results)
		}
		for _, r := range results {
			if r["workspace"] == "ws1" {
				return reply, r
			}
		}
		t.Fatalf("no job for ws1: %v", results)
		return nil, nil
	}
	if _, ws1 := built(); product(t, ws1, "ws1-build.out") != "ws1 ok\n" {
		t.Fatalf("the first commit's product: %q", product(t, ws1, "ws1-build.out"))
	}
	b.write("ws1/src.txt", "two\n")
	b.commit("two")
	if _, ws1 := built(); product(t, ws1, "ws1-build.out") != "two\n" {
		t.Fatalf("the second commit's product: %q", product(t, ws1, "ws1-build.out"))
	}
	reply, ws1 := built("--commit", first, "--workspace", "ws1")
	// Class B runs again too: the second commit rebuilt the target since it last passed for this commit, so
	// its old pass proves nothing now.
	if steps := fmt.Sprint(reply["jobs"].([]any)[0].(map[string]any)["steps"]); steps != "[b:1 build:1]" {
		t.Fatalf("the older commit asked for again runs: %s", steps)
	}
	if got := product(t, ws1, "ws1-build.out"); got != "ws1 ok\n" {
		t.Fatalf("the older commit's product: %q", got)
	}
}

func TestDefectAnIdenticalRequestRunsNothing(t *testing.T) {
	// CHANGED on 5 December (review P0; the frozen assertion A05). 0.4.0 ran the build step on every request,
	// so a file deleted from the target came back. Now an identical request starts no process. What the gate
	// vouches for is a step's DECLARED outputs, which it keeps and checks by content.
	b := toyPassed(t, "build")
	emptied(b)
	code, reply := b.runJSON("build")
	if code != 0 || reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 || len(b.ledgerEvents("step")) != 0 || len(queued(t, b)) != 0 {
		t.Fatalf("an identical request: %d %v; steps %v; queue %v", code, reply, b.ledgerEvents("step"), queued(t, b))
	}
}

func TestDefectChangingWhereACheckRunsRerunsIt(t *testing.T) {
	b := newBox(t)
	b.write("rules.txt", "the same in both commits\n")
	b.write("good/code.txt", "ok\n")
	b.write("bad/code.txt", "BAD\n")
	check := map[string]any{"id": "c", "cmd": stepCmd("check", b.ledger, "c", "code.txt"), "dir": "good", "reads": []string{"rules.txt"}}
	cfg := map[string]any{"checks": []map[string]any{check}}
	b.writeConfig(cfg)
	b.commit("runs in good")
	b.startService("serve")
	if _, reply := b.runJSON("check"); reply["status"] != "pass" {
		t.Fatalf("the check in the good folder: %v", reply)
	}
	check["dir"] = "bad" // what the check reads is the same
	b.writeConfig(cfg)
	b.commit("runs in bad")
	if code, reply := b.runJSON("check"); code != 1 || reply["status"] != "class-a-failed" {
		t.Fatalf("the check moved to the bad folder: %d %v", code, reply)
	}
}

func TestDefectAStepListWithNoChecksIsRefused(t *testing.T) {
	b := newBox(t)
	b.write("ws/src.txt", "x\n")
	b.writeConfig(map[string]any{"_no_standard": true, "checks": []any{}, "workspaces": []map[string]any{{"id": "w", "dir": "ws", "build": []string{"echo build"}}}})
	b.commit("no checks")
	b.startServices()
	code, reply := b.runJSON("build")
	if code != 2 || reply["status"] != "bad-config" || len(reply["problems"].([]any)) != 2 || len(queued(t, b)) != 0 {
		t.Fatalf("a step list with no checks: %d %v", code, reply)
	}
}

func TestDefectAJobIsRefusedIfTheStepListChangedAfterItWasQueued(t *testing.T) {
	// a commit's gate.json cannot change; the machine's standard check can
	b := newBox(t)
	seedToyRepo(b)
	cfg := toyConfig(b)
	cfg["checks"] = append(cfg["checks"].([]map[string]any), map[string]any{"id": "standard", "standard": true})
	b.writeConfig(cfg)
	b.commit("the list names the standard check")
	b.pinFloor("pass", "--all")
	b.startService("serve")
	_, reply := b.runJSON("b", "--workspace", "ws1")
	if reply["status"] != "queued" {
		t.Fatalf("the request: %v", reply)
	}
	b.pinFloor("pass", "--more")
	b.startService("broker")
	_, results := b.waitJobs(reply)
	if reason, _ := results[0]["reason"].(string); results[0]["status"] != "refused" || !strings.Contains(reason, "step-list-changed") || stepLabels(b) != "[]" {
		t.Fatalf("a job whose step list changed while it waited: %v; ran %s", results[0], stepLabels(b))
	}
}

func TestDefectAJobFileTheGateDidNotWriteIsRefused(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	sha := b.git("rev-parse", "HEAD")
	b.startServices()
	b.runJSON("check")
	if result := forged(t, b, map[string]any{"repo": b.repo, "commit": sha, "workspace": "ws1", "to": "b"}); result["status"] != "refused" || stepLabels(b) != "[]" {
		t.Fatalf("a job file the gate did not write: %v; ran %s", result, stepLabels(b))
	}
}

func TestDefectDeclaredToolchainAndEnvironmentAreInTheKey(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	marker := filepath.Join(b.tmp, "toolchain-version.txt")
	_ = os.WriteFile(marker, []byte("1.80\n"), 0o644)
	cfg := toyConfig(b)
	cfg["fingerprints"] = []string{stepCmd("print", marker)}
	cfg["env"] = append(cfg["env"].([]string), "GATE_TEST_FLAGS")
	b.writeConfig(cfg)
	b.commit("a toolchain and a setting are declared")
	b.env["GATE_TEST_FLAGS"] = "a"
	b.startServices()
	_, reply := b.runJSON("b")
	if code, results := b.waitJobs(reply); reply["status"] != "queued" || code != 0 {
		t.Fatalf("the first build: %v %v", reply, results)
	}
	emptied(b)
	if _, reply = b.runJSON("b"); reply["status"] != "pass" {
		t.Fatalf("the same request again: %v", reply)
	}
	b.stopServices()
	_ = os.WriteFile(marker, []byte("1.81\n"), 0o644)
	b.startServices()
	_, reply = b.runJSON("b")
	if _, counts := classA(reply); counts["ran"].(float64) != 3 || len(reply["jobs"].([]any)) != 2 {
		t.Fatalf("after the toolchain changed: %v", reply)
	}
	_, results := b.waitJobs(reply)
	if why, _ := results[0]["steps"].([]any)[0].(map[string]any)["why"].(string); !strings.Contains(why, "toolchain, environment") {
		t.Fatalf("why the step ran again: %q", why)
	}
	b.stopServices()
	emptied(b)
	b.env["GATE_TEST_FLAGS"] = "b"
	b.startServices()
	_, reply = b.runJSON("check")
	if _, counts := classA(reply); counts["ran"].(float64) != 3 {
		t.Fatalf("after the declared setting changed: %v", reply)
	}
}

// eachFile is five source files and one that is not, under a check that is given the files to look at.
func eachFile(t *testing.T) *envBox {
	t.Helper()
	b := newBox(t)
	for i := 0; i < 5; i++ {
		b.write(fmt.Sprintf("src/f%d.rs", i), fmt.Sprintf("fn f%d() {}\n", i))
	}
	b.write("src/notes.md", "not a source file\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "each", "cmd": stepCmd("each", b.ledger), "reads": []string{"src"}, "files": []string{"*.rs"}}}})
	b.commit("five files")
	return b
}

// seenByEach is the files each run of the check was given.
func seenByEach(b *envBox) (runs []string) {
	for _, e := range b.ledgerEvents("each") {
		var files []string
		for _, f := range e["files"].([]any) {
			files = append(files, filepath.ToSlash(f.(string)))
		}
		sort.Strings(files)
		runs = append(runs, fmt.Sprint(files))
	}
	return runs
}

func TestPerFileOnlyNewAndChangedFilesAreCheckedAgain(t *testing.T) {
	b := eachFile(t)
	b.startService("serve")
	_, reply := b.runJSON("check")
	checks, _ := classA(reply)
	if reply["status"] != "pass" || fmt.Sprint(seenByEach(b)) != "[[src/f0.rs src/f1.rs src/f2.rs src/f3.rs src/f4.rs]]" || checks[0]["files"] != "5 of 5" {
		t.Fatalf("the first check: %v; given %v", reply, seenByEach(b))
	}
	b.write("src/f3.rs", "fn f3() { let _ = 1; }\n")
	b.write("src/new.rs", "fn new() {}\n")
	b.commit("one changed, one new")
	_, reply = b.runJSON("check")
	checks, _ = classA(reply)
	if seen := seenByEach(b); seen[len(seen)-1] != "[src/f3.rs src/new.rs]" || checks[0]["files"] != "2 of 6" {
		t.Fatalf("after one file changed and one was added: %v; given %v", reply, seen)
	}
	_, reply = b.runJSON("check")
	if _, counts := classA(reply); counts["ran"].(float64) != 0 || len(seenByEach(b)) != 2 {
		t.Fatalf("the same commit again: %v; given %v", reply, seenByEach(b))
	}
}

func TestPerFileAnotherFileTheCheckReadsRechecksEveryFile(t *testing.T) {
	// CHANGED FROM 0.4.0, which checked nothing again here. A file under `reads` that the patterns do not match
	// is an input to every file's result (a lint configuration, say), so changing it rechecks them all.
	b := eachFile(t)
	b.startService("serve")
	b.runJSON("check")
	b.write("src/notes.md", "still not a source file\n")
	b.commit("the other file changed")
	_, reply := b.runJSON("check")
	checks, _ := classA(reply)
	if reply["status"] != "pass" || checks[0]["files"] != "5 of 5" || checks[0]["why"] != "changed: src/notes.md" || len(seenByEach(b)) != 2 {
		t.Fatalf("after a file the patterns do not match changed: %v; given %v", reply, seenByEach(b))
	}
}

func TestPerFileAFailingFileIsCheckedAgainUntilItPasses(t *testing.T) {
	b := eachFile(t)
	b.write("src/f1.rs", "BAD\n")
	b.commit("one bad file")
	b.startService("serve")
	if code, reply := b.runJSON("check"); code != 1 || reply["status"] != "class-a-failed" {
		t.Fatalf("one bad file: %d %v", code, reply)
	}
	if _, reply := b.runJSON("check"); reply["status"] != "class-a-failed" { // no pass was stored: it fails again
		t.Fatalf("the same commit again: %v", reply)
	}
	b.write("src/f1.rs", "fn f1() {}\n")
	b.commit("fixed")
	if _, reply := b.runJSON("check"); reply["status"] != "pass" {
		t.Fatalf("after the fix: %v", reply)
	}
}

// plainSetup is a repository with a setup step for the checks and one for the workspace, neither saying what it
// leaves, as the step lists of 0.2.0 were.
func plainSetup(t *testing.T) *envBox {
	t.Helper()
	b := newBox(t)
	b.write("lock.txt", "v1\n")
	b.write("ws1/src.txt", "one\n")
	var cfg map[string]any
	raw, _ := json.Marshal(setupConfig(b))
	_ = json.Unmarshal(raw, &cfg)
	delete(cfg["setup"].([]any)[0].(map[string]any), "outputs")
	delete(cfg["workspaces"].([]any)[0].(map[string]any)["setup"].([]any)[0].(map[string]any), "outputs")
	b.writeConfig(cfg)
	b.commit("first")
	return b
}

func TestSetupRerunsOnlyWhenWhatItReadsChanges(t *testing.T) {
	b := plainSetup(t)
	b.startServices()
	_, reply := b.runJSON("b")
	code, results := b.waitJobs(reply)
	if reply["status"] != "queued" || code != 0 || setupsRun(b) != "deps ws" {
		t.Fatalf("the first build: %v %v; setup ran: %s", reply, results, setupsRun(b))
	}
	var names []string
	for _, s := range results[0]["steps"].([]any) {
		names = append(names, s.(map[string]any)["name"].(string))
	}
	if fmt.Sprint(names) != "[setup:1 b:1 b:2]" {
		t.Fatalf("the job's steps: %v", names)
	}
	b.write("ws1/src.txt", "one, edited\n")
	b.commit("an edit setup does not read")
	_, reply = b.runJSON("b")
	b.waitJobs(reply)
	if setupsRun(b) != "deps ws" {
		t.Fatalf("setup ran again for a file it does not read: %s", setupsRun(b))
	}
	b.write("lock.txt", "v2\n")
	b.commit("the lock file")
	_, reply = b.runJSON("b")
	code, results = b.waitJobs(reply)
	// The lock file changed, so both setups run again, and so does the check that runs in the copy the first
	// setup prepared.
	if _, counts := classA(reply); code != 0 || setupsRun(b) != "deps ws deps ws" || counts["ran"].(float64) != 1 {
		t.Fatalf("after the lock file changed: %v %v; setup ran: %s", reply, results, setupsRun(b))
	}
	b.write("ws1/src.txt", "one, edited again\n")
	b.commit("another edit setup does not read")
	_, reply = b.runJSON("check")
	if _, counts := classA(reply); reply["status"] != "pass" || counts["ran"].(float64) != 1 || setupsRun(b) != "deps ws deps ws" {
		t.Fatalf("another edit: %v; setup ran: %s", reply, setupsRun(b))
	}
}

func TestSetupRunsAgainAfterTheCopyIsDeleted(t *testing.T) {
	b := plainSetup(t)
	b.startService("serve")
	b.runJSON("check")
	if setupsRun(b) != "deps" {
		t.Fatalf("setup ran: %s", setupsRun(b))
	}
	copies, _ := filepath.Glob(filepath.Join(b.home, "builds", "*"))
	if len(copies) != 1 || os.RemoveAll(copies[0]) != nil {
		t.Fatalf("the gate's copies: %v", copies)
	}
	b.write("ws1/src.txt", "changed\n")
	b.commit("an edit")
	if _, reply := b.runJSON("check"); reply["status"] != "pass" || setupsRun(b) != "deps deps" {
		t.Fatalf("after the copy was deleted: %v; setup ran: %s", reply, setupsRun(b))
	}
}

func TestSetupAFailingSetupFailsClassAAndRunsNoCheck(t *testing.T) {
	b := plainSetup(t)
	b.writeConfig(map[string]any{"setup": []string{stepCmd("fail", "3")},
		"checks": []map[string]any{{"id": "never", "cmd": stepCmd("check", b.ledger, "never", "lock.txt")}}})
	b.commit("a setup that fails")
	b.startService("serve")
	code, reply := b.runJSON("check")
	checks, _ := classA(reply)
	setup, _ := reply["class_a"].(map[string]any)["setup"].([]any)
	if code != 1 || reply["status"] != "class-a-failed" || checks[0]["status"] != "not-run" || len(setup) == 0 ||
		setup[0].(map[string]any)["status"] != "fail" || checksRun(b) != "[]" {
		t.Fatalf("a failing setup: %d %v; checks run: %s", code, reply, checksRun(b))
	}
}
