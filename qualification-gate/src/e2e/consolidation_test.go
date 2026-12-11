package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// From acceptance/test_gate.py (Consolidation, SharedTokenPool), ported 11 December 2026. What was ported in on
// 5 December from GPT's RustRight 0.8.0 and Gemini's gate: a git folder for the copies, `gate ci`, and the
// Blueprint row with its refusals (GPT's nine bad answers, as recorded there). And two real builds on one pool.

type blueprintBox struct {
	*envBox
	dir      string // where the provider and the files that steer it are
	compiled string // a file the one build step would leave
}

// newBlueprintBox makes a repository whose step list names a Blueprint provider that looks at the folder it is
// pointed at. The provider's version file is one of its tool files: a changed tool is a changed answer.
func newBlueprintBox(t *testing.T) *blueprintBox {
	t.Helper()
	b := newBox(t)
	bp := &blueprintBox{envBox: b, dir: filepath.Join(b.tmp, "bp-bin"), compiled: filepath.Join(b.tmp, "compiled")}
	_ = os.MkdirAll(bp.dir, 0o755)
	provider := filepath.Join(bp.dir, "membrane"+exeExt)
	raw, err := os.ReadFile(testStepBin)
	if err != nil || os.WriteFile(provider, raw, 0o755) != nil {
		t.Fatalf("the provider: %v", err)
	}
	_ = os.WriteFile(bp.version(), []byte("1\n"), 0o644)
	bp.setMode("ok")
	b.write("app/a.ts", "export const a = 1;\n")
	b.write("README.md", "hello\n")
	b.writeConfig(map[string]any{
		"blueprint":  map[string]any{"argv": []string{provider, "blueprint"}, "tool_files": []string{provider, bp.version()}, "extensions": []string{".ts"}, "timeout_s": 20},
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("append", bp.compiled, "x")}}},
	})
	b.commit("blueprint fixture")
	return bp
}

func (bp *blueprintBox) version() string { return filepath.Join(bp.dir, "membrane.version") }

func (bp *blueprintBox) setMode(mode string) {
	_ = os.WriteFile(filepath.Join(bp.dir, "membrane.mode"), []byte(mode), 0o644)
}

// calls is what the provider was asked, and about which folder.
func (bp *blueprintBox) calls() (asked string, roots map[string]bool) {
	raw, _ := os.ReadFile(filepath.Join(bp.dir, "membrane.calls"))
	var words []string
	roots = map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if what, root, ok := strings.Cut(line, " "); ok {
			words = append(words, what)
			roots[root] = true
		}
	}
	return strings.Join(words, " "), roots
}

func blueprintRow(t *testing.T, reply map[string]any) map[string]any {
	t.Helper()
	checks, _ := classA(reply)
	for _, c := range checks {
		if c["id"] == "blueprint:structural" {
			return c
		}
	}
	t.Fatalf("no Blueprint row: %v", reply)
	return nil
}

func TestBlueprintPassesIsReusedAndIsAskedAgainWhenAFileChanges(t *testing.T) {
	bp := newBlueprintBox(t)
	sha := bp.git("rev-parse", "HEAD")
	bp.startService("serve")
	asked := func(times int, when string) {
		t.Helper()
		want := strings.TrimSpace(strings.Repeat("status findings ", times))
		if got, _ := bp.calls(); got != want {
			t.Fatalf("%s the provider had been asked: %q, wanted %q", when, got, want)
		}
	}
	code, reply := bp.runJSON("check")
	if code != 0 || blueprintRow(t, reply)["status"] != "pass" {
		t.Fatalf("the first check: %d %v", code, reply)
	}
	asked(1, "after the first check")
	if _, reply = bp.runJSON("check"); blueprintRow(t, reply)["status"] != "cached" {
		t.Fatalf("the same commit again: %v", reply)
	}
	asked(1, "after the same commit again") // not asked again
	_, out, _ := bp.gate("verdict-path", bp.repo)
	found := false
	for _, scan := range readJSONFile(t, strings.ReplaceAll(strings.TrimSpace(out), "{commit}", sha))["scans"].([]any) {
		found = found || (scan.(map[string]any)["id"] == "blueprint:structural" && scan.(map[string]any)["status"] == "pass")
	}
	if !found {
		t.Fatal("the verdict has no passing Blueprint scan")
	}
	// The review's finding: a changed tsconfig.json changes Blueprint's answer, so a stored pass must not
	// outlive it. Any change to the commit asks again, covered file or not.
	bp.write("tsconfig.json", "{\"compilerOptions\": {\"strict\": true}}\n")
	bp.commit("configuration")
	if _, reply = bp.runJSON("check"); blueprintRow(t, reply)["status"] != "pass" {
		t.Fatalf("after a configuration file changed: %v", reply)
	}
	asked(2, "after a configuration file changed")
	bp.write("app/a.ts", "export const a = 2;\n")
	bp.commit("a covered file")
	if _, reply = bp.runJSON("check"); blueprintRow(t, reply)["status"] != "pass" {
		t.Fatalf("after a covered file changed: %v", reply)
	}
	asked(3, "after a covered file changed")
}

func TestBlueprintRefusesEveryAnswerItCannotTrustAndNothingIsBuilt(t *testing.T) {
	bp := newBlueprintBox(t)
	bp.startServices()
	for _, mode := range []string{"wrong", "stale", "unobserved", "different", "omission", "missing", "partial", "garbage", "finding"} {
		bp.setMode(mode)
		bp.write("app/a.ts", "export const a = '"+mode+"';\n")
		bp.commit(mode)
		code, reply := bp.runJSON("b")
		row := blueprintRow(t, reply)
		if code != 1 || reply["status"] != "class-a-failed" || len(reply["jobs"].([]any)) != 0 || row["status"] != "fail" || !strings.Contains(row["tail"].(string), "Blueprint:") {
			t.Fatalf("an answer that is %s: %d %v", mode, code, reply)
		}
	}
	if exists(bp.compiled) || len(queued(t, bp.envBox)) != 0 {
		t.Fatalf("something was built or queued: %v %v", exists(bp.compiled), queued(t, bp.envBox))
	}
	// a changed tool is a changed answer: the stored pass is not reused
	bp.setMode("ok")
	if _, reply := bp.runJSON("check"); blueprintRow(t, reply)["status"] != "pass" {
		t.Fatalf("a good answer: %v", reply)
	}
	_ = os.WriteFile(bp.version(), []byte("2: a new version of the tool\n"), 0o644)
	if _, reply := bp.runJSON("check"); blueprintRow(t, reply)["status"] != "pass" { // asked again, not "cached"
		t.Fatalf("after the tool changed: %v", reply)
	}
}

func TestBlueprintReadsTheGatesCopyWhenTheFolderHasUnsavedEdits(t *testing.T) {
	bp := newBlueprintBox(t)
	bp.startService("serve")
	bp.write("app/a.ts", "an unsaved edit\n")
	code, reply := bp.runJSON("check")
	if code != 0 || blueprintRow(t, reply)["status"] != "pass" {
		t.Fatalf("the check: %d %v", code, reply)
	}
	_, roots := bp.calls()
	if len(roots) != 1 {
		t.Fatalf("the folders the provider was pointed at: %v", roots)
	}
	for root := range roots {
		asked, _ := filepath.EvalSymlinks(root)
		mine, _ := filepath.EvalSymlinks(bp.repo)
		if strings.EqualFold(asked, mine) {
			t.Fatalf("the provider was pointed at the developer's folder: %s", root)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(bp.repo, "app", "a.ts")); string(got) != "an unsaved edit\n" {
		t.Fatalf("the unsaved edit: %q", got)
	}
}

func TestConsolidationTheGatesCopyAnswersGitQuestionsAboutTheCommit(t *testing.T) {
	// Gemini's point: a build script that stamps a version asks git.
	b := newBox(t)
	b.write("ws/src.txt", "one\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"}, "b": []string{stepCmd("gitq")}}}})
	sha := b.commit("asks git")
	heads := func() string {
		entries, _ := os.ReadDir(filepath.Join(b.repo, ".git", "refs", "heads"))
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return fmt.Sprint(names)
	}
	before := heads()
	b.startServices()
	_, reply := b.runJSON("b")
	code, results := b.waitJobs(reply)
	if code != 0 {
		t.Fatalf("the build: %v", results)
	}
	if got := product(t, results[0], "git.txt"); got != sha+"||1" { // one tracked file in this folder
		t.Fatalf("what git said in the gate's copy: %q, wanted %q", got, sha+"||1")
	}
	if heads() != before || b.git("status", "--porcelain") != "" {
		t.Fatalf("the developer's repository changed: branches %s (were %s), status %q", heads(), before, b.git("status", "--porcelain"))
	}
}

func TestConsolidationGateCIRunsOneRequestToItsEndWithAGateOfItsOwn(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	code, out, errOut := b.gate("ci", b.repo, "--to", "build", "--workspace", "ws1")
	if code != 0 || !strings.Contains(out, "pass") || stepLabels(b) != "[ws1-b ws1-build]" {
		t.Fatalf("gate ci: %d %s%s; ran %s", code, out, errOut, stepLabels(b))
	}
	if !strings.Contains(out, "Class A: 3 checks, 0 cached, 3 ran, 0 failed") { // found 11 December: it counted none
		t.Fatalf("the plain answer does not count the checks that ran:\n%s", out)
	}
	for _, lock := range []string{"gate.lock", "broker.lock"} { // both stopped again
		release, free := holdLock(filepath.Join(b.home, "state", lock))
		if !free {
			t.Fatalf("%s is still held after gate ci ended", lock)
		}
		release()
	}
	// a failing scan: exit 1, and nothing is built
	emptied(b)
	b.write("ws1/src.txt", "BAD\n")
	b.commit("bad")
	if code, out, errOut = b.gate("ci", b.repo, "--to", "build", "--workspace", "ws1"); code != 1 || len(b.ledgerEvents("step")) != 0 {
		t.Fatalf("gate ci on a failing scan: %d %s%s; ran %v", code, out, errOut, b.ledgerEvents("step"))
	}
	// it will not start beside a gate that is already running there
	b.startServices()
	if code, out, errOut = b.gate("ci", b.repo, "--to", "check"); code != 3 || !strings.Contains(out+errOut, "already running") {
		t.Fatalf("gate ci beside a running gate: %d %s%s", code, out, errOut)
	}
}

func TestConsolidationTheThirdCommandSaysWhatItDidAboutCI(t *testing.T) {
	// Found 11 December: after `--to ci` the plain answer said nothing of CI, started or refused.
	b := newBox(t)
	ghDir, _ := b.installMockGH()
	b.write("app/a.txt", "1\n")
	b.writeConfig(map[string]any{
		"ci":         map[string]any{"workflow": "ci.yml"},
		"checks":     []map[string]any{{"id": "c1", "cmd": stepCmd("pass"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("pass")}}},
	})
	b.commit("green")
	b.git("remote", "add", "origin", "https://github.com/example/app.git") // a repository GitHub would know
	unpushed := filepath.Join(ghDir, "gh-unpushed")
	_ = os.WriteFile(unpushed, nil, 0o644)
	code, out, errOut := b.gate("ci", b.repo, "--to", "ci")
	if code == 0 || !strings.Contains(out, "CI: refused  ci.yml  (commit is not on GitHub yet") {
		t.Fatalf("gate ci --to ci for a commit that is not pushed: %d\n%s%s", code, out, errOut)
	}
	_ = os.Remove(unpushed)
	if code, out, errOut = b.gate("ci", b.repo, "--to", "ci"); code != 0 || !strings.Contains(out, "CI: dispatched  ci.yml") {
		t.Fatalf("gate ci --to ci: %d\n%s%s", code, out, errOut)
	}
	// the same through the services: `gate run --to ci`
	b.write("app/a.txt", "2\n")
	b.commit("another")
	b.startServices()
	if code, out, errOut = b.gate("run", "--to", "ci", "--timeout", "60"); !strings.Contains(out, "CI: dispatched  ci.yml") {
		t.Fatalf("gate run --to ci: %d\n%s%s", code, out, errOut)
	}
}

func TestConsolidationTwoRealBuildsShareOnePoolOfCompileTokens(t *testing.T) {
	// Adrian, 5 December: jobs of different workspaces run together, "token based". Real cargo, two
	// workspaces, one pool.
	requireCargo(t)
	most := 0.8 // D41, Dell and Mac; a cloud machine may use every core (DECISIONS.md, 10 December)
	if everyCore() {
		most = 1.0
	}
	if int(float64(runtime.NumCPU())*most) < 2 {
		t.Skip("this machine's share of its cores is not a budget of two")
	}
	b := newBox(t)
	var workspaces []map[string]any
	for _, ws := range []string{"wa", "wb"} {
		var names, quoted []string
		for n := 0; n < 10; n++ { // a wide phase long enough that the two jobs' wide phases meet, on any machine
			names = append(names, fmt.Sprintf("k%s%d", ws, n))
			quoted = append(quoted, fmt.Sprintf("%q", names[n]))
		}
		b.write(ws+"/Cargo.toml", "[workspace]\nmembers = ["+strings.Join(quoted, ", ")+"]\nresolver = \"2\"\n")
		// One crate first and the other five on it. While a build has one crate ready it uses its own place
		// only, so the second job has a place whenever it arrives in that second. (Cargo keeps a token for as
		// long as it has a crate ready for it: a job that arrives while a wide build holds every place starts
		// when it narrows.)
		for _, name := range names {
			needs := ""
			if name != names[0] {
				needs = "\n[dependencies]\n" + names[0] + " = { path = \"../" + names[0] + "\" }\n"
			}
			b.write(ws+"/"+name+"/Cargo.toml", "[package]\nname = \""+name+"\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"+needs)
			b.write(ws+"/"+name+"/src/lib.rs", "pub fn f() -> u32 {\n    1\n}\n")
		}
		workspaces = append(workspaces, map[string]any{"id": ws, "dir": ws, "reads": []string{ws}, "b": []string{"cargo check --workspace --offline --release"}})
	}
	wrapper, log := filepath.Join(b.tmp, "wrap"+exeExt), filepath.Join(b.tmp, "wrap.log")
	raw, err := os.ReadFile(testStepBin)
	if err != nil || os.WriteFile(wrapper, raw, 0o755) != nil {
		t.Fatalf("the wrapper: %v", err)
	}
	b.writeConfig(map[string]any{"env": []string{"RUSTC_WRAPPER", "WRAPLOG"}, "checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}}, "workspaces": workspaces})
	b.commit("two workspaces of ten crates each")
	// a budget of two and two jobs: one compiler of its own for each, and no token to spare
	b.env["RUSTC_WRAPPER"], b.env["WRAPLOG"] = wrapper, log
	b.env["GATE_CORE_SHARE"] = fmt.Sprint(2.01 / float64(runtime.NumCPU()))
	b.startServices()
	_, reply := b.runJSON("b")
	if len(jobIDs(reply)) != 2 {
		t.Fatalf("the request: %v", reply)
	}
	code, results := b.waitJobs(reply)
	if code != 0 {
		t.Fatalf("the two jobs: %v", results)
	}
	for _, r := range results {
		if jobs, _ := r["budget"].(map[string]any)["jobs"].(float64); jobs != 2 {
			t.Fatalf("a job's budget: %v", r["budget"])
		}
	}
	type event struct {
		at     float64
		change int
	}
	var events []event
	said, _ := os.ReadFile(log)
	for _, line := range strings.Split(strings.TrimSpace(string(said)), "\n") {
		kind, at, _ := strings.Cut(line, " ")
		when, err := strconv.ParseFloat(at, 64)
		if err != nil {
			t.Fatalf("the wrapper's log: %q", line)
		}
		change := -1
		if kind == "start" {
			change = 1
		}
		events = append(events, event{when, change})
	}
	sort.Slice(events, func(i, j int) bool {
		return events[i].at < events[j].at || (events[i].at == events[j].at && events[i].change < events[j].change)
	})
	now, peak := 0, 0
	for _, e := range events {
		if now += e.change; now > peak {
			peak = now
		}
	}
	// Twenty crates, each compiled once. Without the pools each job would run two compilers: four at once.
	// With them: one each while both jobs run, two for the one that is left when the other has ended. Never
	// more than the budget (D41).
	if len(events) != 40 || peak != 2 {
		t.Fatalf("%d starts and ends, and at most %d compilers at once; wanted 40 and 2", len(events), peak)
	}
	// They build side by side for most of the time either of them takes.
	s0, e0 := results[0]["started"].(float64), results[0]["ended"].(float64)
	s1, e1 := results[1]["started"].(float64), results[1]["ended"].(float64)
	both, shorter := minFloat(e0, e1)-maxFloat(s0, s1), minFloat(e0-s0, e1-s1)
	if both <= 0.5*shorter {
		t.Fatalf("the two jobs did not build side by side: %v-%v and %v-%v", s0, e0, s1, e1)
	}
}

func minFloat(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

// The desktop's matrix, 11 December: RightKit's ci.yml takes no expected_tree and SwiftRight's cannot be started
// on request; the gate found that out only after the whole local build. `--to ci` is refused before Class A now,
// with what the workflow lacks, and nothing runs.
func TestConsolidationACIWorkflowTheGateCannotStartIsRefusedBeforeAnythingRuns(t *testing.T) {
	b := newBox(t)
	b.installMockGH()
	b.write("app/a.txt", "1\n")
	b.write(".github/workflows/ci.yml", "on:\n  push:\n  workflow_dispatch:\n    inputs:\n      expected_sha:\n        required: true\n      request_id:\n        required: true\njobs: {}\n")
	b.writeConfig(map[string]any{
		"ci":         map[string]any{"workflow": "ci.yml"},
		"checks":     []map[string]any{{"id": "c1", "cmd": stepCmd("step", b.ledger, "c1", "app/a.txt", "0"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("step", b.ledger, "main-b", "app/a.txt", "0")}}},
	})
	b.commit("a workflow without expected_tree")
	code, out, errOut := b.gate("ci", b.repo, "--to", "ci")
	if code == 0 || !strings.Contains(out, "lacks the input expected_tree") {
		t.Fatalf("a workflow the gate cannot start: %d\n%s%s", code, out, errOut)
	}
	if ran := b.ledgerEvents(""); len(ran) != 0 {
		t.Fatalf("steps ran for a --to ci that could not start CI: %v", ran)
	}
	b.startServices()
	if code, reply := b.runJSON("ci"); code == 0 || reply["status"] != "refused" || len(b.ledgerEvents("")) != 0 {
		t.Fatalf("through the services: %d %v", code, reply)
	}
}

// G3, 11 December: a step whose program the machine lacks (cargo-deny, ruff) failed when its turn came, after
// Class A and the compiles before it. Now nothing runs, the reply names the program, and gate doctor lists it.
func TestConsolidationAProgramTheMachineLacksIsNamedBeforeAnythingRuns(t *testing.T) {
	b := newBox(t)
	b.write("app/a.txt", "1\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "c1", "cmd": stepCmd("step", b.ledger, "c1", "app/a.txt", "0"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"},
			"b":       []string{stepCmd("step", b.ledger, "main-b", "a.txt", "0")},
			"package": []string{"gate-no-such-packager --release"}}},
	})
	b.commit("a package step whose program is not here")
	b.startServices()
	code, reply := b.runJSON("package")
	if code == 0 || !strings.Contains(fmt.Sprint(reply["error"]), "gate-no-such-packager") || len(b.ledgerEvents("")) != 0 {
		t.Fatalf("a request that needs a missing program: %d %v; ran: %v", code, reply, b.ledgerEvents(""))
	}
	if _, reply := b.runJSON("b"); reply["status"] == "error" {
		t.Fatalf("a request that does not reach the package step was refused: %v", reply)
	} else if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("to b: %v", results)
	}
	if code, out, _ := b.gate("doctor", b.repo); code == 0 || !strings.Contains(out, "missing: gate-no-such-packager") {
		t.Fatalf("gate doctor on the repository: %d\n%s", code, out)
	}
}

// O7, 11 December: a `--to ci` request held its place in the service for as long as its jobs ran, and eight of
// them waiting left the service answering nothing else. A request that only waits gives its place back.
func TestConsolidationRequestsWaitingOnCILeaveTheServiceAnswering(t *testing.T) {
	b := newBox(t)
	b.installMockGH()
	hold := filepath.Join(b.tmp, "hold")
	_ = os.WriteFile(hold, nil, 0o644)
	var spaces []map[string]any
	for n := 0; n < 9; n++ {
		id := fmt.Sprintf("w%d", n)
		b.write(id+"/a.txt", "1\n")
		spaces = append(spaces, map[string]any{"id": id, "dir": id, "reads": []string{id}, "b": []string{stepCmd("hold", hold)}})
	}
	b.writeConfig(map[string]any{"ci": map[string]any{"workflow": "ci.yml"},
		"checks": []map[string]any{{"id": "c1", "cmd": stepCmd("pass"), "reads": []string{"w0"}}}, "workspaces": spaces})
	b.commit("nine workspaces whose builds wait")
	b.git("remote", "add", "origin", "https://github.com/example/app.git")
	b.startServices()
	done := make(chan string, 9)
	for n := 0; n < 9; n++ {
		go func(id string) {
			_, out, _ := b.gate("run", "--to", "ci", "--workspace", id, "--timeout", "120")
			done <- out
		}(fmt.Sprintf("w%d", n))
	}
	waitFor(t, "eight jobs queued or running", func() bool { // as many as the service has places
		queued, _ := filepath.Glob(filepath.Join(b.home, "queue", "*.json"))
		started, _ := filepath.Glob(filepath.Join(b.home, "jobs", "*", "job.json"))
		return len(queued)+len(started) >= 8
	})
	answered := make(chan int, 1)
	go func() { code, _, _ := b.gate("run", "--to", "check"); answered <- code }()
	select {
	case code := <-answered:
		if code != 0 {
			t.Fatalf("the check request beside nine waiting on CI: %d", code)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("nine requests waiting on CI left the service answering nothing else")
	}
	_ = os.Remove(hold)
	var outs []string
	for n := 0; n < 9; n++ { // every one answered: one CI start for the commit, the others told it is under way
		outs = append(outs, <-done)
	}
	for _, out := range outs {
		if !strings.Contains(out, "CI: dispatched") && !strings.Contains(out, "CI: pending") {
			t.Fatalf("a request waiting on CI was not answered: %s", out)
		}
	}
}
