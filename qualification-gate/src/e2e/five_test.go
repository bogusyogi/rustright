package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// From acceptance/test_gate.py (TheFiveTests), ported 11 December 2026: one test per requirement.

func readJSONFile(t *testing.T, path string) map[string]any {
	t.Helper()
	var m map[string]any
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &m) != nil {
		t.Fatalf("%s: %v\n%s", path, err, raw)
	}
	return m
}

// stepsDigest is the step list's id, as a real request carries it to the broker: taken from the job a passing
// request queued, not from the gate's reporting (D20).
func stepsDigest(t *testing.T, b *envBox, ws string) string {
	t.Helper()
	_, reply := b.runJSON("b", "--workspace", ws)
	b.waitJobs(reply)
	return readJSONFile(t, filepath.Join(b.home, "jobs", jobIDs(reply)[0], "job.json"))["steps_digest"].(string)
}

// forged puts a job straight into the broker's queue, as nothing but the gate should, and returns its result.
func forged(t *testing.T, b *envBox, job map[string]any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(job)
	if err := os.WriteFile(filepath.Join(b.home, "queue", "0000-forged.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	b.gate("wait", "0000-forged", "--timeout", "60")
	return readJSONFile(t, filepath.Join(b.home, "jobs", "0000-forged", "result.json"))
}

func stepLabels(b *envBox) string {
	var labels []string
	for _, e := range b.ledgerEvents("step") {
		labels = append(labels, e["label"].(string))
	}
	return fmt.Sprint(labels)
}

func checksRun(b *envBox) string {
	var names []string
	for _, e := range b.ledgerEvents("check") {
		names = append(names, e["name"].(string))
	}
	sort.Strings(names)
	return fmt.Sprint(names)
}

func toyPassed(t *testing.T, to string) *envBox {
	t.Helper()
	b := newBox(t)
	seedToyRepo(b)
	b.startServices()
	_, reply := b.runJSON(to)
	if code, results := b.waitJobs(reply); reply["status"] != "queued" || code != 0 {
		t.Fatalf("the first request: %v %v", reply, results)
	}
	return b
}

func emptied(b *envBox) { _ = os.WriteFile(b.ledger, nil, 0o644) }

func TestFive1TheBrokerRefusesAJobWhoseClassAHasNotPassed(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	b.startServices()
	digest := stepsDigest(t, b, "ws1") // the same step list, at a commit that passed
	b.write("ws1/src.txt", "BAD\n")
	sha := b.commit("bad")
	result := forged(t, b, map[string]any{"repo": b.repo, "commit": sha, "workspace": "ws1", "to": "build", "repo_key": "x",
		"steps_digest": digest, "cmd": "echo this field is ignored"})
	if reason, _ := result["reason"].(string); result["status"] != "refused" || !strings.Contains(reason, "class-a-not-passed") {
		t.Fatalf("a job whose Class A has not passed: %v", result)
	}
	if got := stepLabels(b); got != "[ws1-b]" { // only the real request's step ran
		t.Fatalf("the steps that ran: %s", got)
	}
}

func TestFive1bAForgedJobRunsOnlyWhatTheCommitDeclares(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	sha := b.git("rev-parse", "HEAD")
	b.startServices()
	if _, reply := b.runJSON("check"); reply["status"] != "pass" {
		t.Fatalf("the check: %v", reply)
	}
	result := forged(t, b, map[string]any{"repo": b.repo, "commit": sha, "workspace": "ws1", "to": "b", "cmd": "echo injected",
		"steps": []string{"echo injected"}, "steps_digest": stepsDigest(t, b, "ws2")})
	steps, _ := result["steps"].([]any)
	if result["status"] != "pass" || len(steps) != 1 || steps[0].(map[string]any)["name"] != "b:1" {
		t.Fatalf("the forged job: %v", result)
	}
	if got := stepLabels(b); got != "[ws2-b ws1-b]" { // the real request, then the forged job
		t.Fatalf("the steps that ran: %s", got)
	}
}

func TestFive1cNothingRunsWhenTheGateServiceIsDown(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	code, out, errOut := b.gate("run", "--to", "build")
	if code != 3 || !strings.Contains(out+errOut, "not running") || len(b.ledgerEvents("")) != 0 {
		t.Fatalf("gate run with no service: %d %s%s; ran: %v", code, out, errOut, b.ledgerEvents(""))
	}
}

func TestFive2ClassAFirstAndEveryFailureReported(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	b.write("ws1/src.txt", "BAD\n")
	b.write("docs/readme.txt", "BAD\n")
	sha := b.commit("two bad files")
	b.startServices()
	code, reply := b.runJSON("build")
	checks, _ := classA(reply)
	var failed []string
	for _, c := range checks {
		if c["status"] == "fail" {
			failed = append(failed, c["id"].(string))
		}
	}
	sort.Strings(failed)
	if code != 1 || reply["status"] != "class-a-failed" || fmt.Sprint(failed) != "[docs ws1-clean]" || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("two failing checks: %d %v", code, reply)
	}
	if queued, _ := os.ReadDir(filepath.Join(b.home, "queue")); len(queued) != 0 || stepLabels(b) != "[]" {
		t.Fatalf("a job was queued or a step ran: %v %s", queued, stepLabels(b))
	}
	if _, timed := reply["class_a"].(map[string]any)["seconds"]; !timed {
		t.Fatalf("the answer does not say how long Class A took: %v", reply["class_a"])
	}
	found, _ := filepath.Glob(filepath.Join(b.home, "verdicts", "*", sha+".json"))
	if len(found) != 1 {
		t.Fatalf("the verdict for the commit: %v", found)
	}
	verdict := readJSONFile(t, found[0])
	scans := map[string]any{}
	for _, s := range verdict["scans"].([]any) {
		scans[s.(map[string]any)["id"].(string)] = s.(map[string]any)["status"]
	}
	if verdict["status"] != "fail" || verdict["commit"] != sha || fmt.Sprint(scans) != "map[docs:fail standard:pass ws1-clean:fail ws2-clean:pass]" {
		t.Fatalf("the verdict: %v", verdict)
	}
}

func TestFive2bAPassingCheckIsNotRerunAfterAnotherIsFixed(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	b.write("ws1/src.txt", "BAD\n")
	b.commit("bad")
	b.startServices()
	b.runJSON("check")
	if got := checksRun(b); got != "[docs ws1-clean ws2-clean]" {
		t.Fatalf("the checks that ran: %s", got)
	}
	b.write("ws1/src.txt", "fixed\n")
	b.commit("fixed")
	if _, reply := b.runJSON("check"); reply["status"] != "pass" || checksRun(b) != "[docs ws1-clean ws1-clean ws2-clean]" {
		t.Fatalf("after the fix: %v; the checks that ran: %s", reply, checksRun(b))
	}
}

func TestFive3ClassBBeforeTheHeavyCompile(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	b.write("ws1/src.txt", "FAILB\n")
	b.commit("fails Class B")
	b.startServices()
	_, reply := b.runJSON("build", "--workspace", "ws1")
	code, results := b.waitJobs(reply)
	if reply["status"] != "queued" || code != 1 || stepNamed(results[0], "b:1")["status"] != "fail" || stepNamed(results[0], "build:1")["status"] != "not-run" ||
		len(results[0]["steps"].([]any)) != 2 || stepLabels(b) != "[ws1-b]" {
		t.Fatalf("a failing Class B step: %v %d %v; ran %s", reply, code, results, stepLabels(b))
	}
}

func TestFive4TheSameCommitTwiceRerunsNoCheck(t *testing.T) {
	b := toyPassed(t, "b")
	before := len(b.ledgerEvents(""))
	code, reply := b.runJSON("b")
	_, counts := classA(reply)
	cached := fmt.Sprint(reply["cached"])
	if code != 0 || reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 || (cached != "[ws1 ws2]" && cached != "[ws2 ws1]") ||
		counts["ran"].(float64) != 0 || len(b.ledgerEvents("")) != before {
		t.Fatalf("the same commit again: %d %v; %d ran before, %d now", code, reply, before, len(b.ledgerEvents("")))
	}
}

func TestFive4bEditingOneWorkspaceRerunsOnlyItsChecks(t *testing.T) {
	b := toyPassed(t, "b")
	emptied(b)
	b.write("ws1/src.txt", "one, edited\n")
	b.commit("an edit to ws1")
	_, reply := b.runJSON("b")
	jobs, _ := reply["jobs"].([]any)
	if len(jobs) != 1 || jobs[0].(map[string]any)["workspace"] != "ws1" || fmt.Sprint(reply["cached"]) != "[ws2]" {
		t.Fatalf("an edit to one workspace: %v", reply)
	}
	_, results := b.waitJobs(reply)
	if checksRun(b) != "[ws1-clean]" || stepLabels(b) != "[ws1-b]" || results[0]["steps"].([]any)[0].(map[string]any)["why"] != "changed: ws1" {
		t.Fatalf("what ran: checks %s, steps %s, %v", checksRun(b), stepLabels(b), results[0]["steps"])
	}
	checks, _ := classA(reply)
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

func TestFive4cACommitThatTouchesNoDeclaredFileRerunsNothing(t *testing.T) {
	b := toyPassed(t, "b")
	emptied(b)
	b.write("NOTES.md", "not read by any step\n")
	b.commit("notes")
	if _, reply := b.runJSON("b"); reply["status"] != "pass" || len(b.ledgerEvents("")) != 0 {
		t.Fatalf("a commit no step reads: %v; ran %v", reply, b.ledgerEvents(""))
	}
}

func TestFive4dChangingTheGateInvalidatesNothing(t *testing.T) {
	b := toyPassed(t, "b")
	b.stopServices()
	emptied(b)
	b.bin = gateAltBin // another build of the gate: a different program file and version
	b.startServices()
	if _, out, errOut := b.gate("doctor"); !strings.Contains(out+errOut, "9.9.9") {
		t.Fatalf("gate doctor of the other build: %s%s", out, errOut)
	}
	_, reply := b.runJSON("b")
	if _, counts := classA(reply); reply["status"] != "pass" || counts["ran"].(float64) != 0 || len(b.ledgerEvents("")) != 0 {
		t.Fatalf("another build of the gate ran something again: %v; %v", reply, b.ledgerEvents(""))
	}
}

func TestFive5WorkspacesCompileOneAtATimeInOneBuildFolder(t *testing.T) {
	// CHANGED again by Revision 3 (12 December 2026, RR-02/RR-03), which replaces the "token based" ruling of
	// 5 December: one compile at a time on the machine, with the whole budget, in one shared build folder; each
	// workspace keeps its own outputs folder; a job asked last does not wait behind another workspace's job.
	most := 0.8 // D41, Dell and Mac; a cloud machine may use every core (DECISIONS.md, 10 December)
	if everyCore() {
		most = 1.0
	}
	if int(float64(runtime.NumCPU())*most) < 2 {
		t.Skip("this machine's share of its cores is not a budget of two")
	}
	b := newBox(t)
	seedToyRepo(b)
	b.env["GATE_TEST_SLEEP"] = "1.0"
	b.env["GATE_CORE_SHARE"] = fmt.Sprint(2.01 / float64(runtime.NumCPU())) // a budget of two
	b.startServices()
	_, one := b.runJSON("build", "--workspace", "ws1")
	_, later := b.runJSON("package", "--workspace", "ws1") // the same workspace again
	_, two := b.runJSON("build", "--workspace", "ws2")     // asked last, must not wait for it
	for _, reply := range []map[string]any{one, later, two} {
		if reply["status"] != "queued" {
			t.Fatalf("a request was not queued: %v", reply)
		}
	}
	code1, first := b.waitJobs(one)
	code2, second := b.waitJobs(two)
	code3, after := b.waitJobs(later)
	if code1 != 0 || code2 != 0 || code3 != 0 {
		t.Fatalf("the three jobs: %v %v %v", first, second, after)
	}
	steps := b.ledgerEvents("step")
	span := func(match func(label string) bool, most int) (float64, float64, int, map[string]any) {
		lo, hi, n := 0.0, 0.0, 0
		var any map[string]any
		for _, s := range steps {
			if !match(s["label"].(string)) || n == most {
				continue
			}
			if start := s["start"].(float64); n == 0 || start < lo {
				lo = start
			}
			if end := s["end"].(float64); end > hi {
				hi = end
			}
			n, any = n+1, s
		}
		return lo, hi, n, any
	}
	aStart, aEnd, aN, a := span(func(l string) bool { return l == "ws1-b" || l == "ws1-build" }, 2)
	bStart, bEnd, bN, bb := span(func(l string) bool { return strings.HasPrefix(l, "ws2") }, 99)
	if aN != 2 || bN != 2 || (aStart < bEnd && bStart < aEnd) {
		t.Fatalf("the two workspaces compiled at the same time: ws1 %v-%v (%d steps), ws2 %v-%v (%d steps)", aStart, aEnd, aN, bStart, bEnd, bN)
	}
	// the same workspace's second job waited for its first, and reused what the first had passed
	count := func(label string) (n int) {
		for _, s := range steps {
			if s["label"] == label {
				n++
			}
		}
		return n
	}
	if after[0]["started"].(float64) < first[0]["ended"].(float64) || count("ws1-b") != 1 || count("ws1-pack") != 1 {
		t.Fatalf("the same workspace's second job: started %v, the first ended %v; ws1-b ran %d times, ws1-pack %d", after[0]["started"], first[0]["ended"], count("ws1-b"), count("ws1-pack"))
	}
	// every step has the whole budget, no token pool, the machine's one build folder, and its workspace's own outputs
	for _, s := range steps {
		if s["tokens"] != "" || s["jobs"] != "2" || s["build_dir"] != filepath.Join(b.home, "cargo-build") {
			t.Fatalf("a step's jobs, pool and build folder: %v", s)
		}
	}
	if a["target"] == bb["target"] {
		t.Fatalf("two workspaces share an outputs folder: %v", a["target"])
	}
}

// Gate boss, 12 December: a client and a running service that are not the same gate schedule nothing, in either
// direction, so a new client never feeds an old broker its layout. gate status --json names the service's identity.
func TestFive4eAClientAndAServiceOfDifferentGatesScheduleNothing(t *testing.T) {
	b := toyPassed(t, "b")
	b.write("ws1/src.txt", "changed\n")
	b.commit("something to build")
	before := len(b.ledgerEvents(""))
	b.bin = gateAltBin // the client is another build; the running service is not
	code, reply := b.runJSON("b")
	if code == 0 || reply["status"] != "refused" || !strings.Contains(fmt.Sprint(reply["error"]), "gate-mismatch") || len(b.ledgerEvents("")) != before {
		t.Fatalf("a client of another build against the running service: %d %v", code, reply)
	}
	_, out, _ := b.gate("status", "--json")
	var status map[string]any
	if json.Unmarshal([]byte(out), &status) != nil {
		t.Fatalf("gate status --json: %s", out)
	}
	service, _ := status["service"].(map[string]any)
	if hash, _ := service["program_sha256"].(string); service["gate_commit"] == nil || len(hash) != 64 || service["protocol"] == nil {
		t.Fatalf("gate status --json names no service identity: %v", status)
	}
	// The broker's own, as it started (IF-1, RightKit's door): the same program as the service here.
	broker, _ := status["broker_identity"].(map[string]any)
	if broker["program_sha256"] != service["program_sha256"] || broker["gate_commit"] != service["gate_commit"] || broker["pid"] == service["pid"] {
		t.Fatalf("gate status --json names no broker identity of its own: %v", status)
	}
}
