package main

// In-process forms of rules that were end-to-end tests (e2e five_test.go, more_test.go, loops_test.go). Each calls the
// gate's own functions: pipelineRun for a request, execute/runJob for a job the broker would start, the cmd*
// functions for the command line. No service or broker runs; a step or check is a real command, started by the
// gate as it starts any, but it is this test program in a helper mode (TestG2StepHelper), so nothing is built and
// nothing waits.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// TestG2StepHelper is the program a step or check runs here. Run as a test it does nothing: only a command line
// that carries "--" and a mode after it makes it act.
func TestG2StepHelper(t *testing.T) {
	at := slices.Index(os.Args, "--")
	if at < 0 || at+1 >= len(os.Args) {
		return
	}
	mode, args := os.Args[at+1], os.Args[at+2:]
	event := func(ledger string, ev M) {
		raw, _ := json.Marshal(ev)
		f, err := os.OpenFile(ledger, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			os.Exit(2)
		}
		_, _ = f.Write(append(raw, '\n'))
		_ = f.Close()
	}
	switch mode {
	case "pass":
		os.Exit(0)
	case "check": // check <ledger> <name> <files...>
		event(args[0], M{"kind": "check", "name": args[1]})
		var bad []string
		for _, f := range args[2:] {
			if raw, err := os.ReadFile(f); err == nil && strings.Contains(string(raw), "BAD") {
				bad = append(bad, f)
			}
		}
		if len(bad) > 0 {
			fmt.Println("BAD found in", strings.Join(bad, ", "))
			os.Exit(1)
		}
	case "step": // step <ledger> <label> <src>
		text, _ := os.ReadFile(args[2])
		label := args[1]
		if target := os.Getenv("CARGO_TARGET_DIR"); target != "" {
			_ = os.MkdirAll(filepath.Join(target, "release"), 0o755)
			_ = os.WriteFile(filepath.Join(target, "release", label+".out"), text, 0o644)
			_ = os.WriteFile(filepath.Join(target, label+".out"), text, 0o644)
		}
		kind := "step"
		if os.Getenv("GATE_LANE") == "test" {
			kind = "test"
		}
		event(args[0], M{"kind": kind, "label": label})
		if strings.HasSuffix(label, "-b") && strings.Contains(string(text), "FAILB") {
			fmt.Println("clippy says no")
			os.Exit(1)
		}
	case "edit": // edit <file> <content>
		if err := os.WriteFile(args[0], []byte(args[1]), 0o644); err != nil {
			os.Exit(1)
		}
	}
	os.Exit(0)
}

// g2Cmd is a command line that runs the helper in one of its modes.
func g2Cmd(args ...string) string {
	exe, _ := os.Executable()
	parts := []string{fmt.Sprintf("%q", exe), "-test.run=TestG2StepHelper", "--"}
	for _, a := range args {
		parts = append(parts, fmt.Sprintf("%q", a))
	}
	return strings.Join(parts, " ")
}

type g2Box struct {
	t      *testing.T
	r      *testRepo
	ledger string
}

// g2New is an isolated gate home with a pinned floor (the helper's "pass"), a time on record for every stage (so no
// work is never-timed), and an empty repository.
func g2New(t *testing.T) *g2Box {
	t.Helper()
	t.Setenv("GATE_HOME", t.TempDir())
	cache := t.TempDir() // the compile lane is the user account's, found in its cache folder
	t.Setenv("LOCALAPPDATA", cache)
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("GATE_UNKNOWN_MEMORY_SHARE", "0.02")
	t.Setenv("GATE_DISK_FLOOR_MB", "256")
	for _, name := range []string{"GATE_OWNER_KEY", "GATE_OWNER_ONLY", "GATE_REFUSE_COLD", "GATE_ALLOW_COLD", "RUSTC_WRAPPER", "CARGO_BUILD_RUSTC_WRAPPER"} {
		t.Setenv(name, "")
		_ = os.Unsetenv(name)
	}
	ensureHome()
	exe, _ := os.Executable()
	raw, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	_ = writeJSON(p("floor.json"), M{"cmd": []string{exe, "-test.run=TestG2StepHelper", "--", "pass"}, "sha256": []string{hex.EncodeToString(sum[:])}})
	for _, stage := range []string{"setup", "b", "build", "test", "package"} {
		key, _ := json.Marshal([]string{stage})
		digest := sha256.Sum256(key)
		path := filepath.Join(home(), "cache", "times", hex.EncodeToString(digest[:])+".json")
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(`{"seconds": 1}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r := newRepo(t)
	r.git("config", "commit.gpgsign", "false")
	r.git("config", "tag.gpgsign", "false")
	return &g2Box{t: t, r: r, ledger: filepath.Join(t.TempDir(), "ledger.jsonl")}
}

func (b *g2Box) config(cfg M) {
	b.t.Helper()
	checks := []any{M{"id": "standard", "standard": true}}
	if list, ok := cfg["checks"].([]M); ok {
		for _, c := range list {
			checks = append(checks, c)
		}
	}
	cfg["checks"] = checks
	raw, _ := json.MarshalIndent(cfg, "", "  ")
	b.r.write(configFile, string(raw))
}

// seedToy is the toy repository of the end-to-end tests: two workspaces and a docs folder.
func (b *g2Box) seedToy() {
	b.t.Helper()
	ws := func(name string) M {
		return M{"id": name, "dir": name, "reads": []string{name, "shared"},
			"b":       []string{g2Cmd("step", b.ledger, name+"-b", "src.txt")},
			"build":   []string{g2Cmd("step", b.ledger, name+"-build", "src.txt")},
			"package": []M{{"cmd": g2Cmd("step", b.ledger, name+"-pack", "src.txt"), "outputs": []string{name + "-pack.out"}}}}
	}
	b.r.write("ws1/src.txt", "ws1 ok\n")
	b.r.write("ws2/src.txt", "ws2 ok\n")
	b.r.write("shared/lib.txt", "shared ok\n")
	b.r.write("docs/readme.txt", "docs ok\n")
	b.config(M{"checks": []M{
		{"id": "ws1-clean", "cmd": g2Cmd("check", b.ledger, "ws1-clean", "ws1/src.txt"), "reads": []string{"ws1"}},
		{"id": "ws2-clean", "cmd": g2Cmd("check", b.ledger, "ws2-clean", "ws2/src.txt"), "reads": []string{"ws2"}},
		{"id": "docs", "cmd": g2Cmd("check", b.ledger, "docs", "docs/readme.txt"), "reads": []string{"docs"}},
	}, "workspaces": []any{ws("ws1"), ws("ws2")}})
	b.r.commit()
}

// asJSON is a reply as a client reads it: through the file the service writes.
func g2JSON(m M) M {
	raw, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	var out M
	_ = json.Unmarshal(raw, &out)
	return out
}

func (b *g2Box) run(to string, workspaces ...string) M {
	b.t.Helper()
	return g2JSON(pipelineRun(b.r.dir, to, workspaces, ""))
}

func (b *g2Box) runAt(to, commit string) M {
	b.t.Helper()
	return g2JSON(pipelineRun(b.r.dir, to, nil, commit))
}

func g2JobIDs(reply M) (ids []string) {
	jobs, _ := reply["jobs"].([]any)
	for _, j := range jobs {
		ids = append(ids, j.(map[string]any)["job"].(string))
	}
	return ids
}

// runJobNamed is the broker's part for one queued job (dispatchJob) and the runner's (runJob), in this process.
func (b *g2Box) runJobNamed(id string) M {
	b.t.Helper()
	path := p("queue", id+".json")
	job := jobFile(path, id)
	_ = os.MkdirAll(p("jobs", id), 0o755)
	if err := writeJSON(p("jobs", id, "job.json"), job); err != nil {
		b.t.Fatal(err)
	}
	remove(path)
	if code := runJob(id); code != 0 {
		b.t.Fatalf("the runner of %s ended with %d", id, code)
	}
	result := readJSON(p("jobs", id, "result.json"))
	if result == nil {
		b.t.Fatalf("job %s has no result", id)
	}
	return g2JSON(result)
}

// drain runs every job the reply queued, in the order given, and returns their results.
func (b *g2Box) drain(reply M) (results []M) {
	b.t.Helper()
	for _, id := range g2JobIDs(reply) {
		results = append(results, b.runJobNamed(id))
	}
	return results
}

func (b *g2Box) events(kind string) (out []M) {
	raw, _ := os.ReadFile(b.ledger)
	for _, line := range strings.Split(string(raw), "\n") {
		var ev M
		if json.Unmarshal([]byte(line), &ev) == nil && (kind == "" || ev["kind"] == kind) {
			out = append(out, ev)
		}
	}
	return out
}

func (b *g2Box) emptied() { _ = os.WriteFile(b.ledger, nil, 0o644) }

func (b *g2Box) stepLabels() string {
	labels := []string{}
	for _, e := range b.events("step") {
		labels = append(labels, e["label"].(string))
	}
	return fmt.Sprint(labels)
}

func (b *g2Box) checksRun() string {
	names := []string{}
	for _, e := range b.events("check") {
		names = append(names, e["name"].(string))
	}
	sort.Strings(names)
	return fmt.Sprint(names)
}

// toyPassed is a toy repository whose first request to the stage has run to a pass.
func g2ToyPassed(t *testing.T, to string) *g2Box {
	t.Helper()
	b := g2New(t)
	b.seedToy()
	reply := b.run(to)
	if reply["status"] != "queued" {
		t.Fatalf("the first request: %v", reply)
	}
	for _, res := range b.drain(reply) {
		if res["status"] != "pass" {
			t.Fatalf("the first request's job: %v", res)
		}
	}
	return b
}

// g2ClassA is the checks of a reply's Class A other than the standard one, and the counts without it.
func g2ClassA(reply M) (checks []map[string]any, counts map[string]any) {
	ca, _ := reply["class_a"].(map[string]any)
	counts = map[string]any{}
	if all, ok := ca["counts"].(map[string]any); ok {
		for k, v := range all {
			counts[k] = v
		}
	}
	for _, c := range ca["checks"].([]any) {
		if c.(map[string]any)["id"] == "standard" {
			for _, k := range []string{"total", c.(map[string]any)["status"].(string)} {
				if n, ok := counts[k].(float64); ok {
					counts[k] = n - 1
				}
			}
			continue
		}
		checks = append(checks, c.(map[string]any))
	}
	return checks, counts
}

func g2Step(result M, name string) map[string]any {
	for _, s := range result["steps"].([]any) {
		if step := s.(map[string]any); step["name"] == name {
			return step
		}
	}
	return nil
}

// g2Capture is what fn writes to standard output and standard error.
func g2Capture(t *testing.T, fn func()) string {
	t.Helper()
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = wr, wr
	done := make(chan string, 1)
	go func() { raw, _ := io.ReadAll(rd); done <- string(raw) }()
	func() {
		defer func() { os.Stdout, os.Stderr = stdout, stderr }()
		fn()
	}()
	_ = wr.Close()
	return <-done
}

func g2Queue() (names []string) {
	entries, _ := os.ReadDir(p("queue"))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// forged puts a job straight into the queue, as nothing but the gate should, and runs it as the broker would.
func (b *g2Box) forged(job M) M {
	b.t.Helper()
	if err := writeJSON(p("queue", "0000-forged.json"), job); err != nil {
		b.t.Fatal(err)
	}
	return b.runJobNamed("0000-forged")
}

// stepsDigest is the step list's id as a real request carries it to the broker, taken from the job it queued.
func (b *g2Box) stepsDigest(ws string) string {
	b.t.Helper()
	reply := b.run("b", ws)
	b.drain(reply)
	return str(readJSON(p("jobs", g2JobIDs(reply)[0], "job.json")), "steps_digest")
}

// -- five_test.go ----------------------------------------------------------------------------------------------------

func TestG2TheBrokerRefusesAJobWhoseClassAHasNotPassed(t *testing.T) {
	b := g2New(t)
	b.seedToy()
	digest := b.stepsDigest("ws1") // the same step list, at a commit that passed
	b.r.write("ws1/src.txt", "BAD\n")
	sha := b.r.commit()
	result := b.forged(M{"repo": b.r.dir, "commit": sha, "workspace": "ws1", "to": "build", "repo_key": "x",
		"steps_digest": digest, "cmd": "echo this field is ignored"})
	if reason := str(result, "reason"); result["status"] != "refused" || !strings.Contains(reason, "class-a-not-passed") {
		t.Fatalf("a job whose Class A has not passed: %v", result)
	}
	if got := b.stepLabels(); got != "[ws1-b]" { // only the real request's step ran
		t.Fatalf("the steps that ran: %s", got)
	}
}

func TestG2AForgedJobRunsOnlyWhatTheCommitDeclares(t *testing.T) {
	b := g2New(t)
	b.seedToy()
	sha := b.r.git("rev-parse", "HEAD")
	if reply := b.run("check"); reply["status"] != "pass" {
		t.Fatalf("the check: %v", reply)
	}
	result := b.forged(M{"repo": b.r.dir, "commit": sha, "workspace": "ws1", "to": "b", "cmd": "echo injected",
		"steps": []string{"echo injected"}, "steps_digest": b.stepsDigest("ws2")})
	steps, _ := result["steps"].([]any)
	if result["status"] != "pass" || len(steps) != 1 || steps[0].(map[string]any)["name"] != "b:1" {
		t.Fatalf("the forged job: %v", result)
	}
	if got := b.stepLabels(); got != "[ws2-b ws1-b]" { // the real request, then the forged job
		t.Fatalf("the steps that ran: %s", got)
	}
}

func TestG2NothingRunsWhenTheGateServiceIsDown(t *testing.T) {
	b := g2New(t)
	b.seedToy()
	var code int
	out := g2Capture(t, func() { code = cmdRun([]string{b.r.dir, "--to", "build"}) })
	if code != 3 || !strings.Contains(out, "not running") || len(b.events("")) != 0 || len(g2Queue()) != 0 {
		t.Fatalf("gate run with no service: %d %s; ran: %v; queued: %v", code, out, b.events(""), g2Queue())
	}
}

func TestG2ClassAFirstAndEveryFailureReported(t *testing.T) {
	b := g2New(t)
	b.seedToy()
	b.r.write("ws1/src.txt", "BAD\n")
	b.r.write("docs/readme.txt", "BAD\n")
	sha := b.r.commit()
	reply := b.run("build")
	checks, _ := g2ClassA(reply)
	var failed []string
	for _, c := range checks {
		if c["status"] == "fail" {
			failed = append(failed, c["id"].(string))
		}
	}
	sort.Strings(failed)
	// gate run answers with exit code 1 for exactly this status (cmdRun: "class-a-failed" is exitFailed)
	if reply["status"] != "class-a-failed" || fmt.Sprint(failed) != "[docs ws1-clean]" || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("two failing checks: %v", reply)
	}
	if queued := g2Queue(); len(queued) != 0 || b.stepLabels() != "[]" {
		t.Fatalf("a job was queued or a step ran: %v %s", queued, b.stepLabels())
	}
	if _, timed := reply["class_a"].(map[string]any)["seconds"]; !timed {
		t.Fatalf("the answer does not say how long Class A took: %v", reply["class_a"])
	}
	found, _ := filepath.Glob(filepath.Join(home(), "verdicts", "*", sha+".json"))
	if len(found) != 1 {
		t.Fatalf("the verdict for the commit: %v", found)
	}
	verdict := g2JSON(readJSON(found[0]))
	scans := map[string]any{}
	for _, s := range verdict["scans"].([]any) {
		scans[s.(map[string]any)["id"].(string)] = s.(map[string]any)["status"]
	}
	if verdict["status"] != "fail" || verdict["commit"] != sha || fmt.Sprint(scans) != "map[docs:fail standard:pass ws1-clean:fail ws2-clean:pass]" {
		t.Fatalf("the verdict: %v", verdict)
	}
}

func TestG2APassingCheckIsNotRerunAfterAnotherIsFixed(t *testing.T) {
	b := g2New(t)
	b.seedToy()
	b.r.write("ws1/src.txt", "BAD\n")
	b.r.commit()
	b.run("check")
	if got := b.checksRun(); got != "[docs ws1-clean ws2-clean]" {
		t.Fatalf("the checks that ran: %s", got)
	}
	b.r.write("ws1/src.txt", "fixed\n")
	b.r.commit()
	if reply := b.run("check"); reply["status"] != "pass" || b.checksRun() != "[docs ws1-clean ws1-clean ws2-clean]" {
		t.Fatalf("after the fix: %v; the checks that ran: %s", reply, b.checksRun())
	}
}

func TestG2ClassBBeforeTheHeavyCompile(t *testing.T) {
	b := g2New(t)
	b.seedToy()
	b.r.write("ws1/src.txt", "FAILB\n")
	b.r.commit()
	reply := b.run("build", "ws1")
	results := b.drain(reply)
	// gate wait answers with exit code 1 for any status but pass (cmdWait)
	if reply["status"] != "queued" || results[0]["status"] != "fail" || g2Step(results[0], "b:1")["status"] != "fail" ||
		g2Step(results[0], "build:1")["status"] != "not-run" || len(results[0]["steps"].([]any)) != 2 || b.stepLabels() != "[ws1-b]" {
		t.Fatalf("a failing Class B step: %v %v; ran %s", reply, results, b.stepLabels())
	}
}

func TestG2TheSameCommitTwiceRerunsNoCheck(t *testing.T) {
	b := g2ToyPassed(t, "b")
	before := len(b.events(""))
	reply := b.run("b")
	_, counts := g2ClassA(reply)
	cached := fmt.Sprint(reply["cached"])
	if reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 || (cached != "[ws1 ws2]" && cached != "[ws2 ws1]") ||
		counts["ran"].(float64) != 0 || len(b.events("")) != before {
		t.Fatalf("the same commit again: %v; %d ran before, %d now", reply, before, len(b.events("")))
	}
}

func TestG2EditingOneWorkspaceRerunsOnlyItsChecks(t *testing.T) {
	b := g2ToyPassed(t, "b")
	b.emptied()
	b.r.write("ws1/src.txt", "one, edited\n")
	b.r.commit()
	reply := b.run("b")
	jobs, _ := reply["jobs"].([]any)
	if len(jobs) != 1 || jobs[0].(map[string]any)["workspace"] != "ws1" || fmt.Sprint(reply["cached"]) != "[ws2]" {
		t.Fatalf("an edit to one workspace: %v", reply)
	}
	results := b.drain(reply)
	if b.checksRun() != "[ws1-clean]" || b.stepLabels() != "[ws1-b]" || results[0]["steps"].([]any)[0].(map[string]any)["why"] != "changed: ws1" {
		t.Fatalf("what ran: checks %s, steps %s, %v", b.checksRun(), b.stepLabels(), results[0]["steps"])
	}
	checks, _ := g2ClassA(reply)
	var why []string
	for _, c := range checks {
		if c["status"] == "pass" {
			why = append(why, fmt.Sprint(c["why"]))
		}
	}
	if fmt.Sprint(why) != "[changed: ws1]" {
		t.Fatalf("why each check ran: %v", checks)
	}
}

func TestG2ACommitThatTouchesNoDeclaredFileRerunsNothing(t *testing.T) {
	b := g2ToyPassed(t, "b")
	b.emptied()
	b.r.write("NOTES.md", "not read by any step\n")
	b.r.commit()
	if reply := b.run("b"); reply["status"] != "pass" || len(b.events("")) != 0 {
		t.Fatalf("a commit no step reads: %v; ran %v", reply, b.events(""))
	}
}

func TestG2ChangingTheGateInvalidatesNothing(t *testing.T) {
	b := g2ToyPassed(t, "b")
	b.emptied()
	real := version
	version = "9.9.9" // another build of the gate
	defer func() { version = real }()
	reply := b.run("b")
	if _, counts := g2ClassA(reply); reply["status"] != "pass" || counts["ran"].(float64) != 0 || len(b.events("")) != 0 {
		t.Fatalf("another build of the gate ran something again: %v; %v", reply, b.events(""))
	}
}

// -- more_test.go ----------------------------------------------------------------------------------------------------

func TestG2TheWorkingTreeIsNeverRead(t *testing.T) {
	b := g2New(t)
	b.seedToy()
	b.r.write("ws1/src.txt", "BAD but not committed\n")
	b.r.write("stray.txt", "untracked\n")
	reply := b.run("check")
	if reply["status"] != "pass" || reply["uncommitted"].(float64) != 2 {
		t.Fatalf("with two uncommitted changes: %v", reply)
	}
	if out := g2Capture(t, func() { printRun(reply) }); !strings.Contains(out, "2 uncommitted change(s)") {
		t.Fatalf("the plain answer does not count them: %s", out)
	}
	_ = os.Remove(filepath.Join(b.r.dir, "stray.txt"))
	b.r.commit()
	b.r.write("ws1/src.txt", "fixed, but only in the working tree\n")
	if reply = b.run("check"); reply["status"] != "class-a-failed" {
		t.Fatalf("a fix that is not committed was read: %v", reply)
	}
}

func TestG2AnOlderCommitCanBeRunByName(t *testing.T) {
	b := g2New(t)
	b.seedToy()
	good := b.r.git("rev-parse", "HEAD")
	b.r.write("ws1/src.txt", "BAD\n")
	bad := b.r.commit()
	reply := b.runAt("check", good)
	if _, counted := reply["uncommitted"]; reply["status"] != "pass" || reply["commit"] != good || counted {
		t.Fatalf("the older commit by name: %v", reply)
	}
	if reply = b.run("check"); reply["status"] != "class-a-failed" || reply["commit"] != bad {
		t.Fatalf("the newest commit: %v", reply)
	}
	if reply = b.runAt("check", "no-such-thing"); reply["status"] != "error" {
		t.Fatalf("a commit that does not exist: %v", reply)
	}
}

func TestG2ChecksNeverWriteTheDevelopersRepository(t *testing.T) {
	b := g2New(t)
	b.config(M{"checks": []M{{"id": "messy", "cmd": g2Cmd("edit", "left-behind.txt", "x")}}})
	b.r.commit()
	if reply := b.run("check"); reply["status"] != "pass" {
		t.Fatalf("the check: %v", reply)
	}
	if exists(filepath.Join(b.r.dir, "left-behind.txt")) || b.r.git("status", "--porcelain") != "" {
		t.Fatalf("the check wrote the developer's repository: %q", b.r.git("status", "--porcelain"))
	}
	if left, _ := filepath.Glob(filepath.Join(home(), "builds", "*", "check-src", "left-behind.txt")); len(left) != 1 {
		t.Fatalf("what the check left is not in the gate's copy: %v", left)
	}
}

func TestG2AMissingOrBrokenStepListIsRefused(t *testing.T) {
	b := g2New(t)
	b.r.write("a.txt", "x\n")
	b.r.commit()
	reply := b.run("check")
	if why := str(reply, "error"); reply["status"] != "no-config" || !strings.Contains(why, "gate.json") {
		t.Fatalf("a commit with no step list: %v", reply)
	}
	b.r.write("gate.json", `{"checks": [{"id": "a", "cmd": "true", "reads": ["../outside"]}], "extra": 1}`)
	b.r.commit()
	if reply = b.run("check"); reply["status"] != "bad-config" || len(reply["problems"].([]any)) != 2 {
		t.Fatalf("a broken step list: %v", reply)
	}
}

func TestG2PackageRerunsTheBuildItNeedsAndStoresItsOutput(t *testing.T) {
	b := g2ToyPassed(t, "build")
	b.emptied()
	steps := func(reply M) string {
		jobs, _ := reply["jobs"].([]any)
		if len(jobs) != 1 {
			return fmt.Sprint(reply)
		}
		return fmt.Sprint(jobs[0].(map[string]any)["steps"])
	}
	reply := b.run("package", "ws1")
	if steps(reply) != "[package:1]" { // the build just made is not made again
		t.Fatalf("the package after the build: %v", reply)
	}
	results := b.drain(reply)
	status := map[string]any{}
	for _, s := range results[0]["steps"].([]any) {
		status[s.(map[string]any)["name"].(string)] = s.(map[string]any)["status"]
	}
	if results[0]["status"] != "pass" || fmt.Sprint(status) != "map[b:1:cached build:1:cached package:1:pass]" {
		t.Fatalf("the package job: %v", results[0])
	}
	var stored []string
	_ = filepath.Walk(filepath.Join(home(), "artifacts"), func(path string, info os.FileInfo, err error) error {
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
	if reply = b.run("package", "ws1"); reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("the same package again: %v", reply)
	}
	// the stored output is deleted: it cannot be reused, so it is made again
	_ = os.Remove(stored[0])
	if reply = b.run("package", "ws1"); steps(reply) != "[package:1]" {
		t.Fatalf("the package once its stored output is gone: %v", reply)
	}
	results = b.drain(reply)
	all := results[0]["steps"].([]any)
	if results[0]["status"] != "pass" || all[len(all)-1].(map[string]any)["why"] != "its stored output is missing or no longer what was stored" || !exists(stored[0]) {
		t.Fatalf("the package made again: %v", results[0])
	}
}

func TestG2ASecondJobForABusyWorkspaceQueuesAndRunsAfterTheFirst(t *testing.T) {
	// 9 December 2026, G12: one job at a time per workspace, and a second job for it enters the queue. It was
	// refused as "busy" before.
	b := g2New(t)
	b.seedToy()
	first := b.run("build", "ws1")
	if first["status"] != "queued" {
		t.Fatalf("the first request: %v", first)
	}
	b.r.write("ws1/src.txt", "one, edited\n")
	b.r.commit()
	second := b.run("build", "ws1")
	if second["status"] != "queued" || len(g2Queue()) != 2 {
		t.Fatalf("a second commit of a busy workspace: %v; queue %v", second, g2Queue())
	}
	// the broker takes the oldest queued job, and none while that one runs
	next := nextJob(nil)
	if filepath.Base(next) != g2JobIDs(first)[0]+".json" {
		t.Fatalf("the broker's first choice: %q, want %s", next, g2JobIDs(first)[0])
	}
	if held := nextJob([]M{{"id": g2JobIDs(first)[0], "workspace": "ws1"}}); held != "" {
		t.Fatalf("the broker started a second job beside the first: %q", held)
	}
	one := b.runJobNamed(g2JobIDs(first)[0])
	if next = nextJob(nil); filepath.Base(next) != g2JobIDs(second)[0]+".json" {
		t.Fatalf("the broker's choice after the first: %q", next)
	}
	two := b.runJobNamed(g2JobIDs(second)[0])
	if one["status"] != "pass" || two["status"] != "pass" {
		t.Fatalf("the two jobs: %v %v", one, two)
	}
	if got, _ := os.ReadFile(filepath.Join(two["target"].(string), "ws1-build.out")); string(got) != "one, edited\n" {
		t.Fatalf("the workspace's product: %q", got)
	}
}

func TestG2ASecondOverlappingRunIsRefusedAndNamesTheFirst(t *testing.T) {
	// CHANGED FROM 0.4.0, which answered with the job already queued. Adrian, 5 Dec: a second run of the same
	// thing is rejected, so the agent can decide to cancel and run again. Contract line AA11.
	b := g2New(t)
	b.seedToy()
	first := b.run("build", "ws1")
	job := g2JobIDs(first)[0]
	second := b.run("build", "ws1")
	busy, _ := second["busy"].([]any)
	// gate run answers with exit code 2 for exactly this status (cmdRun: only the statuses it lists are 0, 1 or 4)
	if second["status"] != "busy" || len(second["jobs"].([]any)) != 0 || len(busy) != 1 || len(g2Queue()) != 1 {
		t.Fatalf("the same request again: %v", second)
	}
	if held := busy[0].(map[string]any); held["workspace"] != "ws1" || held["job"] != job || held["state"] != "queued" {
		t.Fatalf("what the refusal names: %v", held)
	}
	if out := g2Capture(t, func() { printRun(second) }); !strings.Contains(out, "already has job "+job+" queued") {
		t.Fatalf("the plain refusal: %s", out)
	}
	// a different stage of the same workspace, and another workspace, are not held
	if other := b.run("b", "ws1"); other["status"] != "queued" {
		t.Fatalf("another stage of the same workspace: %v", other)
	}
	if other := b.run("build", "ws2"); other["status"] != "queued" {
		t.Fatalf("another workspace: %v", other)
	}
	// one busy workspace refuses the whole request: nothing more is queued
	if both := b.run("build"); both["status"] != "busy" || len(both["jobs"].([]any)) != 0 || len(g2Queue()) != 3 {
		t.Fatalf("the whole repository while one workspace is busy: %v; queue %v", both, g2Queue())
	}
	var code int
	if out := g2Capture(t, func() { code = cmdCancel([]string{job}) }); code != 0 {
		t.Fatalf("gate cancel: %d %s", code, out)
	}
	if again := b.run("build", "ws1"); again["status"] != "queued" || g2JobIDs(again)[0] == job {
		t.Fatalf("after the cancel: %v", again)
	}
}

// -- loops_test.go ---------------------------------------------------------------------------------------------------

func TestG2LockFilesLeftOnDiskStopNothing(t *testing.T) {
	// SSOT 5.5: 11 runs stopped on a run lock. A lock here is held by the operating system for a live process,
	// so a file a dead one left means nothing and nobody clears one by hand.
	b := g2New(t)
	b.seedToy()
	for _, name := range []string{"state/gate.lock", "state/broker.lock", "state/runner.lock", "leases/" + strings.Repeat("ab", 16)} {
		path := filepath.Join(home(), filepath.FromSlash(name))
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte("left by a process that died\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// what the service and the broker do to start: take their lock; neither is read as running meanwhile
	if alive("gate") || alive("broker") {
		t.Fatal("a lock file left on disk was read as a running service")
	}
	for _, name := range []string{"gate.lock", "broker.lock", "runner.lock"} {
		lock := &OsLock{path: p("state", name)}
		if !lock.acquire() {
			t.Fatalf("%s left on disk could not be taken", name)
		}
		lock.release()
	}
	reply := b.run("b")
	if results := b.drain(reply); reply["status"] != "queued" || len(results) != 2 || results[0]["status"] != "pass" || results[1]["status"] != "pass" {
		t.Fatalf("with lock files and a lease left on disk: %v %v", reply["status"], results)
	}
}

func TestG2EveryResultSaysWhichKindItIs(t *testing.T) {
	// "Did not start", "the code failed" and "the machine failed" are treated differently downstream. The gate
	// says which, so nothing guesses from an exit code.
	b := g2New(t)
	b.seedToy()
	sha := b.r.git("rev-parse", "HEAD")
	reply := b.run("b")
	ids := g2JobIDs(reply)
	if len(ids) != 2 {
		t.Fatalf("two workspaces, so two jobs: %v", reply)
	}
	first, second := ids[0], ids[1]
	var code int
	if out := g2Capture(t, func() { code = cmdCancel([]string{second}) }); code != 0 {
		t.Fatalf("cancel of a queued job: %d %s", code, out)
	}
	if res := g2JSON(readJSON(p("jobs", second, "result.json"))); res["status"] != "cancelled" || res["outcome"] != "cancelled" || len(res["steps"].([]any)) != 0 {
		t.Fatalf("a cancelled queued job: %v", res)
	}
	if out := g2Capture(t, func() { code = cmdWait([]string{second, "--timeout", "5"}) }); code != 1 || !strings.Contains(out, "cancelled") { // never reported as a pass
		t.Fatalf("waiting on a cancelled job: %d %s", code, out)
	}
	if err := writeJSON(p("queue", "0000-forged.json"), M{"repo": b.r.dir, "commit": sha, "workspace": "ws1", "to": "b"}); err != nil {
		t.Fatal(err)
	}
	one, two := b.runJobNamed(first), b.runJobNamed("0000-forged")
	if one["outcome"] != "pass" || two["outcome"] != "refused" {
		t.Fatalf("a real job and a job file the gate did not write: %v and %v", one, two)
	}
	b.r.write("ws1/src.txt", "FAILB\n")
	b.r.commit()
	reply = b.run("b", "ws1")
	if results := b.drain(reply); results[0]["status"] != "fail" || results[0]["outcome"] != "code-failure" {
		t.Fatalf("a step of the code that fails: %v", results[0])
	}
	if out := g2Capture(t, func() { cmdStatus([]string{"no-such-job"}) }); !strings.Contains(out, "unknown") {
		t.Fatalf("a job that does not exist: %s", out)
	}
}
