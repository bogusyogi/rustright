package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ssotDiagnosticsLeases is every lease the gate holds now: a lease names the one process that owns a step.
func ssotDiagnosticsLeases(b *envBox) map[string]map[string]any {
	found := map[string]map[string]any{}
	entries, _ := os.ReadDir(filepath.Join(b.home, "leases"))
	for _, e := range entries {
		var lease map[string]any
		if raw, err := os.ReadFile(filepath.Join(b.home, "leases", e.Name())); err == nil && !strings.Contains(e.Name(), ".") && json.Unmarshal(raw, &lease) == nil {
			found[e.Name()] = lease
		}
	}
	return found
}

// ssotDiagnosticsStatus is `gate status --json`: what the gate says is running, queued and recent.
func ssotDiagnosticsStatus(t *testing.T, b *envBox) map[string]any {
	t.Helper()
	code, out, errOut := b.gate("status", "--json")
	var st map[string]any
	if err := json.Unmarshal([]byte(out), &st); code != 0 || err != nil {
		t.Fatalf("gate status --json: exit %d: %v\n%s%s", code, err, out, errOut)
	}
	return st
}

// L27 (11.8, 24 to 25 November): the chat read three processes (`cargo clippy`, `cargo-clippy`, `cargo check`) as
// two jobs side by side; they were one job's own tree. The gate counts jobs by the job's lease and the one process
// that owns it, and traces every other process back to that owner by its parents: a child is never a second job,
// and a process that is not the owner's descendant is not part of the job.
func TestL27OneStepsProcessTreeIsOneRunningJobWithOneLeaseOwner(t *testing.T) {
	b := newBox(t)
	answers := filepath.Join(b.tmp, "answers.jsonl")
	deepest := filepath.Join(b.tmp, "deepest.pid")
	// The step is a tree of processes, as cargo -> cargo-clippy -> cargo check is: step -> run -> run -> program.
	nested := func(tail ...string) string {
		return stepCmd(append([]string{"run", testStepBin, "run", testStepBin}, tail...)...)
	}
	b.write("ws1/src.txt", "one\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{
			"id": "ws1", "dir": "ws1", "reads": []string{"ws1"},
			// b:1 asks the gate, from the bottom of a tree three processes deep, whose job it is; b:2 stays there.
			"b": []string{nested("ask", b.bin, "compile", answers), nested("child", deepest, "300")},
		}},
	})
	b.commit("one step, a tree of processes")
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "ws1")
	jobs := jobIDs(reply)
	if reply["status"] != "queued" || len(jobs) != 1 {
		t.Fatalf("the request: %v", reply)
	}
	job := jobs[0]

	// Good control: b:1 really ran, from the bottom of the tree, and the gate answered it as that one job's own.
	waitFor(t, "the process at the bottom of the tree", func() bool { _, err := os.Stat(deepest); return err == nil })
	raw, err := os.ReadFile(answers)
	var asked []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var row map[string]any
		if json.Unmarshal([]byte(line), &row) == nil {
			asked = append(asked, row)
		}
	}
	if err != nil || len(asked) != 1 {
		t.Fatalf("the process three levels down asked once: %q %v", raw, err)
	}
	if answer, _ := asked[0]["answer"].(map[string]any); answer["allowed"] != true || answer["job"] != job || answer["workspace"] != "ws1" {
		t.Fatalf("a descendant of the step was not traced to the step's own job %s: %q", job, raw)
	}

	// The tree is running now: more than one process, one lease owner, one job.
	// The gate writes the lease with the step's root, then the job's own record: wait for both to name b:2.
	var state map[string]any
	var root float64
	var leases map[string]map[string]any
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		state, leases = laneState(t, b, "running", job), ssotDiagnosticsLeases(b)
		root, _ = state["step_pid"].(float64)
		settled := len(leases) == 1
		for _, lease := range leases {
			settled = settled && lease["root"] == root
		}
		if settled || time.Now().After(deadline) {
			break
		}
	}
	bottom, perr := strconv.Atoi(strings.TrimSpace(func() string { r, _ := os.ReadFile(deepest); return string(r) }()))
	if perr != nil || bottom <= 0 || float64(bottom) == root || !pidAlive(bottom) {
		t.Fatalf("the bottom process %d is not a live process other than the step's root %v: %v", bottom, root, perr)
	}
	var leaseName string
	for name, lease := range leases {
		leaseName = name
		if lease["job"] != job || lease["root"] != root || lease["stage"] != "b" {
			t.Fatalf("the one lease does not name the job %s and the step's root %v: %v", job, root, lease)
		}
	}
	if len(leases) != 1 {
		t.Fatalf("%d leases for one job's tree of processes: %v", len(leases), leases)
	}
	status := ssotDiagnosticsStatus(t, b)
	if running, _ := status["running"].([]any); len(running) != 1 || running[0].(map[string]any)["id"] != job || running[0].(map[string]any)["step_pid"] != root {
		t.Fatalf("gate status --json counts more or other than the one running job %s: %v", job, status["running"])
	}
	_, text, _ := b.gate("status")
	if n := strings.Count(text, "running: job "); n != 1 || !strings.Contains(text, "running: job "+job) {
		t.Fatalf("gate status counts %d running jobs, not 1:\n%s", n, text)
	}

	// Defect arm: a process outside that tree is not part of the job, though it holds the lease's name.
	c := exec.Command(b.bin, "authorize", "--operation", "compile")
	c.Env, c.Dir = append(b.envList(), "GATE_LEASE="+leaseName), b.repo
	out, _ := c.Output()
	var refusal map[string]any
	if code := c.ProcessState.ExitCode(); code != 1 || json.Unmarshal(out, &refusal) != nil || refusal["allowed"] != false ||
		!strings.Contains(fmt.Sprint(refusal["reason"]), "not inside the process tree of the step this lease was given to") {
		t.Fatalf("an outsider that held the lease's name was not refused as outside the tree: %d %s", code, out)
	}

	// The tree ends with its job, and nothing of it is counted after.
	if code, out, _ := b.gate("cancel", job); code != 0 || !strings.Contains(out, "cancelled running job "+job) {
		t.Fatalf("cancel: %d %s", code, out)
	}
	if res := resultOf(t, b, job); res["status"] != "cancelled" {
		t.Fatalf("the job: %v", res)
	}
	waitFor(t, "the bottom process and the lease to be gone", func() bool {
		return !pidAlive(bottom) && len(ssotDiagnosticsLeases(b)) == 0 && len(ssotDiagnosticsStatus(t, b)["running"].([]any)) == 0
	})
}

// ssotDiagnosticsAge makes a file look as old as one the broker would leave alone for a minute.
func ssotDiagnosticsAge(t *testing.T, path string) {
	t.Helper()
	old := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

// L111 (3 December, 07:11): the measurement stopped on "24 broker receipt(s) could not be parsed as JSON" and did
// not say which. Here, a record of the gate's own that cannot be read: one a runner still holds is a job at work
// and is said to be unreadable by name, kept and left running; one that no runner holds is stale, and the gate
// sets it aside, says which record of which job and in which phase, and keeps the unreadable bytes as evidence.
func TestL111AnUnreadableRecordIsNamedByJobAndPhaseAndALiveOneIsNotTakenForStale(t *testing.T) {
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "release"))
	b.write("ws1/src.txt", "one\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws1", "dir": "ws1", "reads": []string{"ws1"}, "b": []string{stepCmd("hold", hold)}}},
	})
	b.commit("a step that is held")
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "ws1")
	live := jobIDs(reply)[0]
	laneState(t, b, "running", live) // its step is running: a runner holds the job

	// A runner's own record is damaged while it works, and is older than the minute the broker waits.
	liveFile := filepath.Join(b.home, "state", "running", live+".json")
	if err := os.WriteFile(liveFile, []byte("{not json, live"), 0o644); err != nil {
		t.Fatal(err)
	}
	ssotDiagnosticsAge(t, liveFile)
	// Two records that no runner holds, one of each phase, as a crashed runner leaves them.
	for ghost, lane := range map[string]string{"0000-ghost-running": "running", "0000-ghost-testing": "testing"} {
		raw, _ := json.Marshal(map[string]any{"id": ghost, "repo": b.repo, "repo_key": "k", "commit": "c", "workspace": "ws9", "to": "build"})
		for path, text := range map[string]string{
			filepath.Join(b.home, "jobs", ghost, "job.json"):    string(raw),
			filepath.Join(b.home, "state", lane, ghost+".json"): "{not json, " + lane,
		} {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil || os.WriteFile(path, []byte(text), 0o644) != nil {
				t.Fatalf("planting %s: %v", path, err)
			}
		}
		ssotDiagnosticsAge(t, filepath.Join(b.home, "state", lane, ghost+".json"))
	}

	// The broker goes through every record each time it looks: once it has set the stale ones aside, it has
	// looked at the live one too.
	for ghost, phase := range map[string]string{"0000-ghost-running": "running", "0000-ghost-testing": "tests"} {
		res := resultOf(t, b, ghost)
		reason, _ := res["reason"].(string)
		if res["status"] != "interrupted" || res["outcome"] != "infrastructure" || reason != "its "+phase+" record could not be read and no runner held it" {
			t.Fatalf("the stale %s record of %s: %v", phase, ghost, res)
		}
		if _, text, _ := b.gate("status", ghost); !strings.Contains(text, "job "+ghost+": interrupted") || !strings.Contains(text, reason) {
			t.Fatalf("gate status does not name the job and the record: %s", text)
		}
		kept, err := os.ReadFile(filepath.Join(b.home, "state", "damaged", phase+"-"+ghost+".json"))
		if err != nil || !strings.HasPrefix(string(kept), "{not json, ") {
			t.Fatalf("the unreadable %s record of %s was not kept as evidence: %q %v", phase, ghost, kept, err)
		}
		if log, _ := os.ReadFile(filepath.Join(b.home, "logs", "broker.log")); !strings.Contains(string(log), "set aside "+ghost+"'s unreadable "+phase+" record") {
			t.Fatalf("the broker's log does not name the record it set aside:\n%s", log)
		}
	}

	// The live record is still there, still unreadable, still named by its job, and no result was made for it.
	if raw, _ := os.ReadFile(liveFile); string(raw) != "{not json, live" {
		t.Fatalf("a record whose runner is alive was taken away: %q", raw)
	}
	if jobResult(b, live) != nil {
		t.Fatalf("a job whose runner is alive was ended because its record could not be read: %v", jobResult(b, live))
	}
	var seen map[string]any
	for _, row := range ssotDiagnosticsStatus(t, b)["running"].([]any) {
		if row.(map[string]any)["id"] == live {
			seen = row.(map[string]any)
		}
	}
	if seen == nil || seen["_unreadable"] != true {
		t.Fatalf("gate status does not say the running record of %s is unreadable: %v", live, ssotDiagnosticsStatus(t, b)["running"])
	}
	if _, err := os.Stat(filepath.Join(b.home, "state", "damaged", "running-"+live+".json")); err == nil {
		t.Fatal("the live job's record was set aside as damaged")
	}

	code, duplicate := b.runJSON("b", "--workspace", "ws1")
	busy, _ := duplicate["busy"].([]any)
	if code != 2 || duplicate["status"] != "busy" || len(busy) != 1 || busy[0].(map[string]any)["job"] != live || len(jobIDs(duplicate)) != 0 {
		t.Fatalf("the unreadable live job was hidden from admission: %d %v", code, duplicate)
	}

	// And the job it belongs to goes on to its end.
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	if _, results := b.waitJobs(reply); results[0]["status"] != "pass" {
		t.Fatalf("the job whose record was damaged: %v", results[0])
	}
}

// L143 (Legion, 9 December): the logs hid Cargo's Fresh and Compiling lines, so reuse could not be told from
// compiler runs. With real Cargo: a leaf edit recompiles one crate and reuses the other; the step's retained log
// still holds the Fresh line of the reused crate, the Compiling line and the one compiler command of the rebuilt
// crate, and the gate's counts and its printed summary say 1 compiled and 1 reused.
func TestL143TheRetainedLogAndSummarySeparateReusedUnitsFromCompilerRuns(t *testing.T) {
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Fatalf("this test needs cargo on the machine: %v", err)
	}
	b := newBox(t)
	makeCargoWorkspace(b)
	if code, reply := b.ciJSON("build"); code != 0 || reply["final"] != "pass" {
		t.Fatalf("cold build: %d %v", code, reply)
	}
	b.write("app/src/main.rs", "fn main() {\n    println!(\"{}\", core_lib::two() + 42);\n}\n")
	b.commit("leaf edit")
	code, reply := b.ciJSON("build")
	if code != 0 || reply["final"] != "pass" {
		t.Fatalf("leaf edit build: %d %v", code, reply)
	}
	step := reply["results"].([]any)[0].(map[string]any)["steps"].([]any)[0].(map[string]any)
	cache, _ := step["cache"].(map[string]any)
	if cache["compiled"] != 1.0 || cache["reused"] != 1.0 {
		t.Fatalf("the step's cache record: %v", step)
	}
	raw, err := os.ReadFile(fmt.Sprint(step["log"]))
	if err != nil {
		t.Fatal(err)
	}
	log := string(raw)
	runs := func(crate string) int { return strings.Count(log, "--crate-name "+crate+" ") }
	if !strings.Contains(log, "Fresh core_lib v0.1.0") || !strings.Contains(log, "Checking app v0.1.0") ||
		strings.Contains(log, "Checking core_lib") || runs("app") != 1 || runs("core_lib") != 0 {
		t.Fatalf("the retained log does not separate the reused unit (Fresh core_lib) from the compiler run (app: %d, core_lib: %d):\n%s", runs("app"), runs("core_lib"), log)
	}
	// What a person reads says the same.
	b.write("app/src/main.rs", "fn main() {\n    println!(\"{}\", core_lib::two() + 43);\n}\n")
	b.commit("second leaf edit")
	code, out, errOut := b.gate("ci", b.repo, "--to", "build")
	if code != 0 || !strings.Contains(out, "cache: 1 compiled, 1 reused") {
		t.Fatalf("the printed summary: %d\n%s%s", code, out, errOut)
	}
}

// L202 and L213 (14 December, #27 and #2379): after Class A passed, a failing job was reported with only a header
// or without its terminal reason. After a preflight that ran, and again after one answered from the gate's cache,
// the failing job's workspace, step, exit code and bounded last output are in the one JSON document, in what a
// person reads, and in the job's retained result, and the whole output is in the step's log.
func TestL202L213AFailureAfterGreenPreflightKeepsWorkspaceStepAndBoundedOutput(t *testing.T) {
	b := newBox(t)
	var long []string
	for i := 0; i < 100; i++ {
		long = append(long, fmt.Sprintf("output line %03d", i))
	}
	b.write("ws1/long.txt", strings.Join(long, "\n")+"\n")
	b.write("ws1/src.txt", "one\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"ws1/src.txt"}}},
		"workspaces": []map[string]any{{"id": "ws1", "dir": "ws1", "reads": []string{"ws1"},
			"b": []string{stepCmd("print", filepath.Join(b.repo, "ws1", "long.txt")) + " && " + stepCmd("fail", "7")}}},
	})
	b.commit("a b step that prints a lot and fails")
	for round, wantRan := range []float64{-1, 0} { // the first preflight runs its checks, the second is answered from the cache
		code, reply := b.ciJSON("b", "--workspace", "ws1")
		counts, _ := reply["class_a"].(map[string]any)["counts"].(map[string]any)
		if round == 0 && counts["ran"] == 0.0 || round == 1 && (counts["ran"] != wantRan || counts["cached"] != counts["total"]) {
			t.Fatalf("round %d: the preflight was not %s: %v", round, []string{"run", "a cache hit"}[round], counts)
		}
		results, _ := reply["results"].([]any)
		if code != 1 || reply["final"] != "fail" || len(results) != 1 {
			t.Fatalf("round %d: %d %v", round, code, reply)
		}
		result := results[0].(map[string]any)
		step := stepNamed(result, "b:1")
		tail, _ := step["tail"].(string)
		lines := strings.Split(tail, "\n")
		if result["status"] != "fail" || result["workspace"] != "ws1" || result["outcome"] != "code-failure" || step == nil ||
			step["status"] != "fail" || step["exit"] != 7.0 {
			t.Fatalf("round %d: the failure lost its workspace, step or exit code: %v", round, result)
		}
		if len(lines) > 30 || len(tail) > 8000 || !strings.HasSuffix(tail, "forced failure") && !strings.Contains(tail, "output line 099") ||
			strings.Contains(tail, "output line 000") {
			t.Fatalf("round %d: the output is not the bounded last lines (%d lines, %d bytes):\n%s", round, len(lines), len(tail), tail)
		}
		full, err := os.ReadFile(fmt.Sprint(step["log"]))
		if err != nil || !strings.Contains(string(full), "output line 000") || !strings.Contains(string(full), "forced failure") {
			t.Fatalf("round %d: the step's log does not hold the whole output: %v", round, err)
		}
		retained := jobResult(b, fmt.Sprint(result["job"]))
		if retained == nil || stepNamed(retained, "b:1")["tail"] != tail {
			t.Fatalf("round %d: the job's retained result differs from the answer: %v", round, retained)
		}
		// what a person reads
		hcode, text, errOut := b.gate("ci", b.repo, "--to", "b", "--workspace", "ws1")
		if hcode == 1 && !strings.Contains(text, "forced failure") {
			t.Fatalf("round %d: CLI lost the terminal reason while preserving failure: %s%s", round, text, errOut)
		}
		if hcode != 1 || !strings.Contains(text, "fail     b:1") || !strings.Contains(text, "workspace ws1") ||
			!strings.Contains(text, "log: ") || !strings.Contains(text, "01-b-1.log") || !strings.Contains(text, "output line 099") || strings.Contains(text, "output line 050") {
			t.Fatalf("round %d: what a person reads: %d\n%s%s", round, hcode, text, errOut)
		}
	}
}

// ssotDiagnosticsStep is the b:1 step of the one job of a `gate ci --to b` answer, and the folder that owns its build.
func ssotDiagnosticsStep(t *testing.T, reply map[string]any) (map[string]any, string) {
	t.Helper()
	results, _ := reply["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("not one job: %v", reply)
	}
	result := results[0].(map[string]any)
	return stepNamed(result, "b:1"), filepath.Base(filepath.Dir(fmt.Sprint(result["snapshot"])))
}

// L81 (29 November): g/018 and g/024 in one cache folder were read as a cache's rotating generations; they were two
// repositories. Two repositories with the same step list and the same files, in one gate home, each have an owner
// (a folder named by the repository) and a key on every result; an edit in one invalidates that one's step, with the
// change named, and the other repository's stored pass, key and owner stay as they were.
func TestL81EachCacheEntryNamesItsRepositoryOwnerAndKeyBeforeAnInvalidationIsAttributed(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	repo2 := filepath.Join(b.tmp, "repo2")
	if err := os.MkdirAll(repo2, 0o755); err != nil {
		t.Fatal(err)
	}
	b.gitIn(repo2, "init", "-q")
	for _, kv := range [][]string{{"user.email", "e2e@orthic.local"}, {"user.name", "E2E"}, {"commit.gpgsign", "false"}, {"core.autocrlf", "false"}} {
		b.gitIn(repo2, "config", kv[0], kv[1])
	}
	for _, f := range []string{"gate.json", "ws1/src.txt", "ws2/src.txt", "shared/lib.txt", "docs/readme.txt"} {
		raw, err := os.ReadFile(filepath.Join(b.repo, filepath.FromSlash(f)))
		if err != nil || os.MkdirAll(filepath.Dir(filepath.Join(repo2, filepath.FromSlash(f))), 0o755) != nil ||
			os.WriteFile(filepath.Join(repo2, filepath.FromSlash(f)), raw, 0o644) != nil {
			t.Fatalf("copying %s: %v", f, err)
		}
	}
	b.gitIn(repo2, "add", "-A")
	b.gitIn(repo2, "commit", "-qm", "the same files in a second repository")
	ask := func(dir string) map[string]any {
		t.Helper()
		code, out, errOut := b.gateIn(dir, "ci", dir, "--to", "b", "--workspace", "ws1", "--json")
		var reply map[string]any
		if err := json.Unmarshal([]byte(out), &reply); err != nil || code != 0 {
			t.Fatalf("gate ci in %s: %d %v\n%s%s", dir, code, err, out, errOut)
		}
		return reply
	}
	stepA, ownerA := ssotDiagnosticsStep(t, ask(b.repo))
	stepB, ownerB := ssotDiagnosticsStep(t, ask(repo2))
	// Two repositories are two owners, whatever their files are, and each result names its owner and its key.
	if ownerA == "" || ownerB == "" || ownerA == ownerB || len(ownerA) != 16 {
		t.Fatalf("the two repositories were given owners %q and %q", ownerA, ownerB)
	}
	keyA, keyB := fmt.Sprint(stepA["key"]), fmt.Sprint(stepB["key"])
	if len(keyA) != 64 || len(keyB) != 64 || stepA["why"] != "first run of this step" || stepB["why"] != "first run of this step" {
		t.Fatalf("results without a key or a reason: %v %v", stepA, stepB)
	}
	// An edit in the first repository changes its key and says what changed; the second is not invalidated.
	b.write("ws1/src.txt", "ws1 edited\n")
	b.commit("edit in the first repository")
	editedA, ownerAgain := ssotDiagnosticsStep(t, ask(b.repo))
	if ownerAgain != ownerA || editedA["key"] == keyA || !strings.Contains(fmt.Sprint(editedA["why"]), "changed") {
		t.Fatalf("the edited repository's step: owner %s (was %s), %v (was key %s)", ownerAgain, ownerA, editedA, keyA)
	}
	if again := ask(repo2); len(again["jobs"].([]any)) != 0 || again["status"] != "pass" {
		t.Fatalf("an edit in another repository invalidated this one: %v", again)
	}
}
