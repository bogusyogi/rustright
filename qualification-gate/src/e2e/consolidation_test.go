package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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
	if !strings.Contains(out, "Preflight: 4 checks, 1 cached, 3 ran, 0 failed") { // found 11 December: it counted none; the standard check is answered from admission's run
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

// Revision 3, 12 December 2026 (RR-02, RR-03), replacing Adrian's "token based" ruling of 5 December: real Cargo, two
// workspaces, one compile at a time on the machine with the whole budget, and one build folder for both: Cargo's
// intermediate files are in it, and each workspace's own folder has none of them.
func TestConsolidationTwoRealBuildsTakeTurnsInOneBuildFolder(t *testing.T) {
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
		for n := 0; n < 4; n++ {
			names = append(names, fmt.Sprintf("k%s%d", ws, n))
			quoted = append(quoted, fmt.Sprintf("%q", names[n]))
		}
		b.write(ws+"/Cargo.toml", "[workspace]\nmembers = ["+strings.Join(quoted, ", ")+"]\nresolver = \"2\"\n")
		for _, name := range names {
			b.write(ws+"/"+name+"/Cargo.toml", "[package]\nname = \""+name+"\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
			b.write(ws+"/"+name+"/src/lib.rs", "pub fn f() -> u32 {\n    1\n}\n")
		}
		workspaces = append(workspaces, map[string]any{"id": ws, "dir": ws, "reads": []string{ws}, "b": []string{"cargo check --workspace --offline --release"}})
	}
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}}, "workspaces": workspaces})
	b.commit("two workspaces of four crates each")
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
	s0, e0 := results[0]["started"].(float64), results[0]["ended"].(float64)
	s1, e1 := results[1]["started"].(float64), results[1]["ended"].(float64)
	if minFloat(e0, e1) > maxFloat(s0, s1) {
		t.Fatalf("the two jobs compiled at the same time: %v-%v and %v-%v", s0, e0, s1, e1)
	}
	if units, _ := filepath.Glob(filepath.Join(b.buildDir(), "*", "*")); len(units) == 0 {
		t.Fatal("nothing of Cargo's is in the machine's build folder")
	}
	for _, ws := range []string{"wa", "wb"} {
		for _, own := range []string{".fingerprint", "build", "deps"} {
			if found, _ := filepath.Glob(filepath.Join(b.home, "builds", "*", "out", ws, "release", own)); len(found) != 0 {
				t.Fatalf("Cargo's intermediate files are in %s's own folder: %v", ws, found)
			}
		}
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
	b.write(".github/workflows/ci.yml", "run-name: ci ${{ inputs.request_id }}\non:\n  push:\n  workflow_dispatch:\n    inputs:\n      expected_sha:\n        required: true\n      request_id:\n        required: true\njobs:\n  run:\n    runs-on: ubuntu-latest\n    timeout-minutes: 5\n    steps: []\n")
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
	if code == 0 || !strings.Contains(fmt.Sprint(reply["error"]), "gate-no-such-packager") || strings.Contains(stepLabels(b), "main-b") || len(ssotPreflightAJobFolders(b)) != 0 {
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
	hold := b.held(filepath.Join(b.tmp, "hold"))
	// Nine distinct requests (CI qualifies a whole commit, IF-1, so nine commits), each with one job that waits: more
	// waiting requests than the service has places (eight).
	b.write("w0/a.txt", "0\n")
	b.writeConfig(map[string]any{"ci": map[string]any{"workflow": "ci.yml"},
		"checks":     []map[string]any{{"id": "c1", "cmd": stepCmd("pass"), "reads": []string{"w0"}}},
		"workspaces": []map[string]any{{"id": "w0", "dir": "w0", "reads": []string{"w0"}, "b": []string{stepCmd("hold", hold)}}}})
	var shas []string
	for n := 0; n < 9; n++ {
		b.write("w0/a.txt", fmt.Sprintf("%d\n", n+1))
		shas = append(shas, b.commit(fmt.Sprintf("commit %d, whose build waits", n+1)))
	}
	b.git("remote", "add", "origin", "https://github.com/example/app.git")
	b.startServices()
	done := make(chan string, 9)
	for _, sha := range shas {
		go func(sha string) {
			// Each request's own time covers its turn behind the others' admissions under a loaded machine; what is
			// measured is the service answering, not how fast nine admissions run (a request past its time is refused).
			_, out, errOut := b.gate("run", "--to", "ci", "--commit", sha, "--timeout", "600")
			done <- out + errOut
		}(sha)
	}
	jobsNow := func() int { // a job per request, queued or running
		queued, _ := filepath.Glob(filepath.Join(b.home, "queue", "*.json"))
		started, _ := filepath.Glob(filepath.Join(b.home, "jobs", "*", "job.json"))
		return len(queued) + len(started)
	}
	began := time.Now()
	// Nine commits of one repository are checked one after another (its lock), each with its own admission: about
	// 3.5 s each here alone, measured 12 December. The bound is on the service, not on how fast Class A is.
	for end := time.Now().Add(3 * time.Minute); jobsNow() < 9; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(end) {
			_, status, _ := b.gate("status")
			var early []string
			for len(done) > 0 {
				early = append(early, <-done)
			}
			_ = os.Remove(hold)
			log, _ := os.ReadFile(filepath.Join(b.home, "logs", "gate.log"))
			t.Fatalf("%d of nine requests reached a job in three minutes\nanswered early: %q\nstatus: %s\nservice log:\n%s", jobsNow(), early, status, log)
		}
	}
	if len(done) != 0 {
		t.Fatalf("a request answered before its job ran: %q", <-done)
	}
	if took := time.Since(began); took > time.Minute {
		fmt.Fprintf(os.Stderr, "SLOW: %s: nine requests reached a job in %s, over a minute: to be investigated\n", t.Name(), took.Round(time.Millisecond)) // seen without -v
	} else {
		t.Logf("nine requests reached a job in %s", took.Round(time.Millisecond))
	}
	answered := make(chan int, 1)
	go func() { code, _, _ := b.gate("run", "--to", "check", "--commit", shas[8]); answered <- code }()
	select {
	case code := <-answered:
		if code != 0 {
			t.Fatalf("the check request beside nine waiting on CI: %d", code)
		}
	case <-time.After(30 * time.Second):
		_, status, _ := b.gate("status")
		_ = os.Remove(hold)
		log, _ := os.ReadFile(filepath.Join(b.home, "logs", "gate.log"))
		t.Fatalf("nine requests waiting on CI left the service answering nothing else\nstatus: %s\nservice log:\n%s", status, log)
	}
	if len(done) != 0 {
		t.Fatal("a waiting request answered before its job was released, so the check was not beside nine waiting")
	}
	_ = os.Remove(hold)
	for n := 0; n < 9; n++ { // every one answered with its own CI start
		if out := <-done; !strings.Contains(out, "CI: dispatched") && !strings.Contains(out, "CI: pending") {
			t.Fatalf("a request waiting on CI was not answered: %s", out)
		}
	}
}
