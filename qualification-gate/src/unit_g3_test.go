package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// Group 3 of the e2e-to-unit move: rules that were driven through a built gate and its services, checked here by
// calling the request (pipelineRun, dispatchRequest, cmdCI, ciDispatch, parseConfig) in process. The programs a step
// or a mock `gh` or a Blueprint provider runs are the e2e suite's own stand-in (e2e/testdata/teststep), built once.

var g3Step struct {
	once sync.Once
	path string
	err  error
}

func g3Exe() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

func g3StepBin(t *testing.T) string {
	t.Helper()
	g3Step.once.Do(func() {
		dir, err := os.MkdirTemp("", "gate-g3-step-")
		if err != nil {
			g3Step.err = err
			return
		}
		g3Step.path = filepath.Join(dir, "teststep"+g3Exe())
		c := exec.Command("go", "build", "-trimpath", "-o", g3Step.path, filepath.Join("e2e", "testdata", "teststep", "main.go"))
		c.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
		if raw, err := c.CombinedOutput(); err != nil {
			g3Step.err = fmt.Errorf("%v: %s", err, raw)
		}
	})
	if g3Step.err != nil {
		t.Fatalf("building the stand-in step program: %v", g3Step.err)
	}
	return g3Step.path
}

type g3Box struct {
	*testRepo
	step   string
	ledger string
}

// g3Repo is a repository on a machine of its own whose floor pins the stand-in program as the standard check.
func g3Repo(t *testing.T) *g3Box {
	t.Helper()
	step := g3StepBin(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	raw, err := os.ReadFile(step)
	if err != nil {
		t.Fatal(err)
	}
	_ = writeJSON(p("floor.json"), M{"cmd": []string{step, "pass"}, "sha256": []string{sha256Hex(raw)}})
	return &g3Box{testRepo: r, step: step, ledger: filepath.Join(t.TempDir(), "ledger.jsonl")}
}

func (b *g3Box) cmd(args ...string) string {
	parts := []string{fmt.Sprintf("%q", b.step)}
	for _, a := range args {
		parts = append(parts, fmt.Sprintf("%q", a))
	}
	return strings.Join(parts, " ")
}

// ran is what the steps of the stand-in wrote to the ledger: empty when nothing ran.
func (b *g3Box) ran() []string {
	raw, _ := os.ReadFile(b.ledger)
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

const g3StartableWorkflow = "run-name: ci ${{ inputs.request_id }}\non:\n  workflow_dispatch:\n    inputs:\n      expected_sha:\n        required: true\n      expected_tree:\n        required: true\n      request_id:\n        required: true\njobs:\n  run:\n    runs-on: ubuntu-latest\n    timeout-minutes: 5\n    steps: []\n"

// config writes gate.json with the machine's standard check first, unless the map says it has none, and a CI
// workflow the gate can start when the list names one that the test has not written.
func (b *g3Box) config(cfg map[string]any) {
	b.t.Helper()
	if _, without := cfg["_no_standard"]; without {
		delete(cfg, "_no_standard")
	} else if raw, _ := json.Marshal(cfg["checks"]); !strings.Contains(string(raw), `"standard":true`) {
		checks := []any{map[string]any{"id": "standard", "standard": true}}
		if list, ok := cfg["checks"].([]map[string]any); ok {
			for _, c := range list {
				checks = append(checks, c)
			}
		}
		cfg["checks"] = checks
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		b.t.Fatal(err)
	}
	b.write(configFile, string(raw))
	if ci, ok := cfg["ci"].(map[string]any); ok {
		if wf, _ := ci["workflow"].(string); wf != "" && !exists(filepath.Join(b.dir, ".github", "workflows", wf)) {
			b.write(".github/workflows/"+wf, g3StartableWorkflow)
		}
	}
}

// reply is a request's answer as the caller reads it: through JSON, as the service sends it.
func g3JSON(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func g3Row(t *testing.T, reply map[string]any, id string) map[string]any {
	t.Helper()
	ca, _ := reply["class_a"].(map[string]any)
	rows, _ := ca["checks"].([]any)
	for _, r := range rows {
		if row, _ := r.(map[string]any); row["id"] == id {
			return row
		}
	}
	t.Fatalf("no %s row: %v", id, reply)
	return nil
}

// g3Capture runs f with standard output taken, and gives its result and what it printed.
func g3Capture(f func() int) (int, string) {
	old := os.Stdout
	rd, wr, err := os.Pipe()
	if err != nil {
		panic(err)
	}
	os.Stdout = wr
	done := make(chan string, 1)
	go func() { raw, _ := io.ReadAll(rd); done <- string(raw) }()
	defer func() { os.Stdout = old }()
	code := f()
	_ = wr.Close()
	os.Stdout = old
	return code, <-done
}

// g3MockGH puts the stand-in first on PATH under the name gh, as the e2e suite's mock is.
func g3MockGH(t *testing.T, b *g3Box) (dir, log string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "mock-bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(b.step)
	if err != nil || os.WriteFile(filepath.Join(dir, "gh"+g3Exe()), raw, 0o755) != nil {
		t.Fatalf("the mock gh: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir, filepath.Join(dir, "gh-calls.log")
}

// -- Blueprint ----------------------------------------------------------------------------------------------------

type g3Blueprint struct {
	*g3Box
	dir      string // where the provider and the files that steer it are
	compiled string // a file the one build step would leave
}

// g3BlueprintBox is a repository whose step list names a Blueprint provider that looks at the folder it is pointed
// at. The provider's version file is one of its tool files: a changed tool is a changed answer.
func g3BlueprintBox(t *testing.T) *g3Blueprint {
	t.Helper()
	b := g3Repo(t)
	bp := &g3Blueprint{g3Box: b, dir: filepath.Join(t.TempDir(), "bp-bin"), compiled: filepath.Join(t.TempDir(), "compiled")}
	_ = os.MkdirAll(bp.dir, 0o755)
	provider := filepath.Join(bp.dir, "membrane"+g3Exe())
	raw, err := os.ReadFile(b.step)
	if err != nil || os.WriteFile(provider, raw, 0o755) != nil {
		t.Fatalf("the provider: %v", err)
	}
	_ = os.WriteFile(bp.version(), []byte("1\n"), 0o644)
	bp.setMode("ok")
	b.write("app/a.ts", "export const a = 1;\n")
	b.write("README.md", "hello\n")
	b.config(map[string]any{
		"blueprint":  map[string]any{"argv": []string{provider, "blueprint"}, "tool_files": []string{provider, bp.version()}, "extensions": []string{".ts"}, "timeout_s": 20},
		"checks":     []map[string]any{{"id": "ok", "cmd": b.cmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "app", "reads": []string{"app"}, "b": []string{b.cmd("append", bp.compiled, "x")}}},
	})
	b.commit()
	return bp
}

func (bp *g3Blueprint) version() string { return filepath.Join(bp.dir, "membrane.version") }

func (bp *g3Blueprint) setMode(mode string) {
	_ = os.WriteFile(filepath.Join(bp.dir, "membrane.mode"), []byte(mode), 0o644)
}

// calls is what the provider was asked, and about which folder.
func (bp *g3Blueprint) calls() (asked string, roots map[string]bool) {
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

func (bp *g3Blueprint) request(to string) map[string]any {
	bp.t.Helper()
	return g3JSON(bp.t, pipelineRun(bp.dir0(), to, nil, ""))
}

func (bp *g3Blueprint) dir0() string { return bp.testRepo.dir }

func TestG3BlueprintPassesIsReusedAndIsAskedAgainWhenAFileChanges(t *testing.T) {
	bp := g3BlueprintBox(t)
	sha := bp.git("rev-parse", "HEAD")
	asked := func(times int, when string) {
		t.Helper()
		want := strings.TrimSpace(strings.Repeat("status findings ", times))
		if got, _ := bp.calls(); got != want {
			t.Fatalf("%s the provider had been asked: %q, wanted %q", when, got, want)
		}
	}
	reply := bp.request("check")
	if reply["status"] != "pass" || g3Row(t, reply, "blueprint:structural")["status"] != "pass" {
		t.Fatalf("the first check: %v", reply)
	}
	asked(1, "after the first check")
	if reply = bp.request("check"); g3Row(t, reply, "blueprint:structural")["status"] != "cached" {
		t.Fatalf("the same commit again: %v", reply)
	}
	asked(1, "after the same commit again") // not asked again
	rkey, err := repoKey(bp.dir0())
	if err != nil {
		t.Fatal(err)
	}
	var verdict map[string]any
	if raw, err := os.ReadFile(p("verdicts", rkey, sha+".json")); err != nil || json.Unmarshal(raw, &verdict) != nil {
		t.Fatalf("the verdict: %v", err)
	}
	found := false
	for _, scan := range verdict["scans"].([]any) {
		found = found || (scan.(map[string]any)["id"] == "blueprint:structural" && scan.(map[string]any)["status"] == "pass")
	}
	if !found {
		t.Fatal("the verdict has no passing Blueprint scan")
	}
	// The review's finding: a changed tsconfig.json changes Blueprint's answer, so a stored pass must not
	// outlive it. Any change to the commit asks again, covered file or not.
	bp.write("tsconfig.json", "{\"compilerOptions\": {\"strict\": true}}\n")
	bp.commit()
	if reply = bp.request("check"); g3Row(t, reply, "blueprint:structural")["status"] != "pass" {
		t.Fatalf("after a configuration file changed: %v", reply)
	}
	asked(2, "after a configuration file changed")
	bp.write("app/a.ts", "export const a = 2;\n")
	bp.commit()
	if reply = bp.request("check"); g3Row(t, reply, "blueprint:structural")["status"] != "pass" {
		t.Fatalf("after a covered file changed: %v", reply)
	}
	asked(3, "after a covered file changed")
}

func TestG3BlueprintRefusesEveryAnswerItCannotTrustAndNothingIsBuilt(t *testing.T) {
	bp := g3BlueprintBox(t)
	for _, mode := range []string{"wrong", "stale", "unobserved", "different", "omission", "missing", "partial", "garbage", "finding"} {
		bp.setMode(mode)
		bp.write("app/a.ts", "export const a = '"+mode+"';\n")
		bp.commit()
		reply := bp.request("b")
		row := g3Row(t, reply, "blueprint:structural")
		if jobs, _ := reply["jobs"].([]any); reply["status"] != "class-a-failed" || len(jobs) != 0 || row["status"] != "fail" || !strings.Contains(fmt.Sprint(row["tail"]), "Blueprint:") {
			t.Fatalf("an answer that is %s: %v", mode, reply)
		}
	}
	if exists(bp.compiled) || len(namesIn(p("queue"), ".json")) != 0 {
		t.Fatalf("something was built or queued: %v %v", exists(bp.compiled), namesIn(p("queue"), ".json"))
	}
	// a changed tool is a changed answer: the stored pass is not reused
	bp.setMode("ok")
	if reply := bp.request("check"); g3Row(t, reply, "blueprint:structural")["status"] != "pass" {
		t.Fatalf("a good answer: %v", reply)
	}
	_ = os.WriteFile(bp.version(), []byte("2: a new version of the tool\n"), 0o644)
	if reply := bp.request("check"); g3Row(t, reply, "blueprint:structural")["status"] != "pass" { // asked again, not "cached"
		t.Fatalf("after the tool changed: %v", reply)
	}
}

func TestG3BlueprintReadsTheGatesCopyWhenTheFolderHasUnsavedEdits(t *testing.T) {
	bp := g3BlueprintBox(t)
	bp.write("app/a.ts", "an unsaved edit\n")
	reply := bp.request("check")
	if reply["status"] != "pass" || g3Row(t, reply, "blueprint:structural")["status"] != "pass" {
		t.Fatalf("the check: %v", reply)
	}
	_, roots := bp.calls()
	if len(roots) != 1 {
		t.Fatalf("the folders the provider was pointed at: %v", roots)
	}
	for root := range roots {
		asked, _ := filepath.EvalSymlinks(root)
		mine, _ := filepath.EvalSymlinks(bp.dir0())
		if strings.EqualFold(asked, mine) {
			t.Fatalf("the provider was pointed at the developer's folder: %s", root)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(bp.dir0(), "app", "a.ts")); string(got) != "an unsaved edit\n" {
		t.Fatalf("the unsaved edit: %q", got)
	}
}

// -- CI -----------------------------------------------------------------------------------------------------------

// g3CIRepo is a repository with a green step list that names a CI workflow, a GitHub origin, and a mock gh.
func g3CIRepo(t *testing.T, flag string) (b *g3Box, ghDir, ghLog, sha, tree string) {
	t.Helper()
	b = g3Repo(t)
	ghDir, ghLog = g3MockGH(t, b)
	if flag != "" && flag != "legacy" {
		if err := os.WriteFile(filepath.Join(ghDir, flag), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b.write("app/a.txt", flag+"\n")
	b.config(map[string]any{
		"ci":         map[string]any{"workflow": "ci.yml"},
		"checks":     []map[string]any{{"id": "c1", "cmd": b.cmd("pass"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{b.cmd("pass")}, "build": []string{b.cmd("pass")}}},
	})
	sha = b.commit()
	b.git("remote", "add", "origin", "https://github.com/example/app.git")
	return b, ghDir, ghLog, sha, b.git("rev-parse", "HEAD^{tree}")
}

func g3Dispatches(ghLog string) (lines []string) {
	raw, _ := os.ReadFile(ghLog)
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.Contains(line, "/dispatches") { // REST dispatch (B3), not `gh workflow run`
			lines = append(lines, line)
		}
	}
	return lines
}

func TestG3OneDoorToCIDispatchesOnceReusesItRefusesBlindRetryAndAPrivateRepository(t *testing.T) {
	// 3. A green commit dispatches ONCE with the exact SHA and tree, and the run is bound to the request.
	b, _, ghLog, sha, tree := g3CIRepo(t, "")
	disp := ciDispatch(b.dir, sha, "", nil, now()+600)
	if disp.Status != "dispatched" || disp.Commit != sha || disp.Tree != tree {
		t.Fatalf("unexpected dispatch record: %+v", disp)
	}
	ghCalls, _ := os.ReadFile(ghLog)
	lines := g3Dispatches(ghLog)
	if len(lines) != 1 || !strings.Contains(lines[0], "inputs[expected_sha]="+sha) || !strings.Contains(lines[0], "inputs[expected_tree]="+tree) ||
		!strings.Contains(lines[0], "X-GitHub-Api-Version: 2026-03-10") || !strings.Contains(lines[0], "inputs[request_id]="+disp.RunID) {
		t.Fatalf("unexpected gh calls: %q", string(ghCalls))
	}
	// B3: the run GitHub named is bound to this request by one create-only ref whose commit carries the record,
	// field for field as RightKit reads it.
	bound := "refs/rightkit-gate-starts/" + disp.RunID
	record := `{"schema":"rightkit.gate-start/1","repo":"example/app","workflow":".github/workflows/ci.yml","ref":"refs/heads/main","sha":"` + sha +
		`","tree":"` + tree + `","request_id":"` + disp.RunID + `","run":{"id":27100000001,"attempt":1}}`
	if disp.WorkflowRunID != 27100000001 || disp.Binding != bound || !strings.Contains(string(ghCalls), "git/commits -f message="+record+" -f tree="+tree) ||
		!strings.Contains(string(ghCalls), "git/refs -f ref="+bound+" -f sha=c0ffee0000000000000000000000000000000001") {
		t.Fatalf("the CI run is not bound to the request: %+v\n%s", disp, ghCalls)
	}
	// 4. Duplicate --to ci on the same commit/tree MUST NOT double-dispatch (reuses the recorded dispatch).
	disp2 := ciDispatch(b.dir, sha, "", nil, now()+600)
	if disp2.Status != "dispatched" || !disp2.Reused || disp2.RunID != disp.RunID {
		t.Fatalf("expected reused dispatch on duplicate --to ci, got %+v", disp2)
	}
	if got := g3Dispatches(ghLog); len(got) != 1 {
		t.Fatalf("duplicate --to ci double-dispatched gh: %q", got)
	}
	// 5. A pending (unknown outcome) dispatch refuses a blind retry.
	b.write("app/a.txt", "pending-test\n")
	sha2 := b.commit()
	tree2 := b.git("rev-parse", "HEAD^{tree}")
	rkey, err := repoKey(b.dir)
	if err != nil {
		t.Fatal(err)
	}
	pendPath := p("dispatches", rkey, sha2, tree2+"-ci.yml-0d6e4079.json") // the workflow, and the first of the SHA-256 of its ref, "main"
	_ = os.MkdirAll(filepath.Dir(pendPath), 0o755)
	_ = os.WriteFile(pendPath, []byte(`{"status":"pending","run_id":"prev-unknown","commit":"`+sha2+`","tree":"`+tree2+`","workflow":"ci.yml"}`), 0o644)
	if pend := ciDispatch(b.dir, sha2, "", nil, now()+600); pend.Status != "pending" {
		t.Fatalf("pending unknown dispatch must refuse blind retry, got %+v", pend)
	}
	if got := g3Dispatches(ghLog); len(got) != 1 {
		t.Fatalf("a pending dispatch was sent again: %q", got)
	}
	// 7. A private GitHub repository MUST be refused before anything is started.
	pb, _, privLog, _, _ := g3CIRepo(t, "gh-private")
	pb.git("remote", "set-url", "origin", "https://github.com/bogusyogi/private-app.git")
	privSha := pb.git("rev-parse", "HEAD")
	if priv := ciDispatch(pb.dir, privSha, "", nil, now()+600); priv.Status != "refused" {
		t.Fatalf("private repo must be refused for --to ci, got %+v", priv)
	}
	if raw, _ := os.ReadFile(privLog); strings.Contains(string(raw), "/dispatches") {
		t.Fatalf("private repo called gh workflow run: %q", string(raw))
	}
}

// B3 (orthic#36 7651955997; reviewer O24 7658170753): a CI run the gate cannot bind to its request is never
// answered as dispatched, and however often it is asked again, GitHub is asked to start a run once: an unknown
// outcome waits to be reconciled, a known run that is unbound has only its binding written again, and a record
// from before runs were bound is not taken as a pass.
func TestG3ACIRunThatCannotBeBoundIsNeverDispatchedTwice(t *testing.T) {
	for _, tc := range []struct{ flag, status, says string }{
		{"gh-ref-exists", "unbound", "was not created"},
		{"gh-no-run-id", "pending", "names no workflow run"},
		{"gh-dispatch-fails", "pending", "whether GitHub started a run is unknown"},
		{"legacy", "pending", "never bound to its request"},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			b, _, ghLog, sha, tree := g3CIRepo(t, tc.flag)
			starts := 0
			if tc.flag == "legacy" { // a dispatch recorded by a gate that did not bind runs
				rkey, err := repoKey(b.dir)
				if err != nil {
					t.Fatal(err)
				}
				old := p("dispatches", rkey, sha, tree+"-ci.yml-0d6e4079.json")
				_ = os.MkdirAll(filepath.Dir(old), 0o755)
				_ = os.WriteFile(old, []byte(`{"status":"dispatched","run_id":"old","commit":"`+sha+`","tree":"`+tree+`","workflow":"ci.yml"}`), 0o644)
			} else {
				starts = 1
			}
			for round := 0; round < 3; round++ {
				disp := ciDispatch(b.dir, sha, "", nil, now()+600)
				raw, _ := os.ReadFile(ghLog)
				if disp.Status == "dispatched" || disp.Status != tc.status || !strings.Contains(disp.Reason, tc.says) && round == 0 ||
					disp.Binding != "" || strings.Count(string(raw), "/dispatches") != starts {
					t.Fatalf("%s, round %d: %+v\n%s", tc.flag, round, disp, raw)
				}
				if tc.flag == "gh-ref-exists" && strings.Count(string(raw), "/git/refs") != round+1 { // only its binding, again
					t.Fatalf("%s, round %d: the binding was not written again: %s", tc.flag, round, raw)
				}
			}
		})
	}
}

// The desktop's matrix, 11 December: RightKit's ci.yml takes no expected_tree and SwiftRight's cannot be started
// on request; the gate found that out only after the whole local build. `--to ci` is refused before Class A now,
// with what the workflow lacks, and nothing runs.
func TestG3ACIWorkflowTheGateCannotStartIsRefusedBeforeAnythingRuns(t *testing.T) {
	b := g3Repo(t)
	g3MockGH(t, b)
	b.write("app/a.txt", "1\n")
	b.write(".github/workflows/ci.yml", "run-name: ci ${{ inputs.request_id }}\non:\n  push:\n  workflow_dispatch:\n    inputs:\n      expected_sha:\n        required: true\n      request_id:\n        required: true\njobs:\n  run:\n    runs-on: ubuntu-latest\n    timeout-minutes: 5\n    steps: []\n")
	b.config(map[string]any{
		"ci":         map[string]any{"workflow": "ci.yml"},
		"checks":     []map[string]any{{"id": "c1", "cmd": b.cmd("step", b.ledger, "c1", "app/a.txt", "0"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{b.cmd("step", b.ledger, "main-b", "app/a.txt", "0")}}},
	})
	b.commit()
	code, out := g3Capture(func() int { return cmdCI([]string{b.dir, "--to", "ci"}) })
	if code == 0 || !strings.Contains(out, "lacks the input expected_tree") {
		t.Fatalf("a workflow the gate cannot start: %d\n%s", code, out)
	}
	if ran := b.ran(); len(ran) != 0 {
		t.Fatalf("steps ran for a --to ci that could not start CI: %v", ran)
	}
	reply := g3JSON(t, dispatchRequest(M{"op": "run", "path": b.dir, "to": "ci"}))
	if reply["status"] != "refused" || !strings.Contains(fmt.Sprint(reply["error"]), "lacks the input expected_tree") || len(b.ran()) != 0 {
		t.Fatalf("through the service: %v", reply)
	}
}

// -- the step list --------------------------------------------------------------------------------------------------

func TestG3StandardFloorAndVerdictTelemetry(t *testing.T) {
	b := g3Repo(t)
	b.write("app/a.txt", "1\n")
	b.config(map[string]any{
		"_no_standard": true,
		"checks": []map[string]any{
			{"id": "custom-1", "cmd": b.cmd("pass"), "reads": []string{"app"}},
			{"id": "custom-2", "cmd": b.cmd("pass"), "reads": []string{"app"}},
		},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{b.cmd("pass")}}},
	})
	b.commit()
	// With a floor pinned on the machine (floor.json), a list without it MUST fail before compile (G10/F3).
	if reply := pipelineRun(b.dir, "b", nil, ""); reply["status"] != "bad-config" {
		t.Fatalf("missing standard floor must refuse as bad-config, got %v", reply)
	}
	// A floor entry that brings its own command (a no-op, a renamed or weakened check) MUST also refuse:
	// the list only names the floor, the gate gives its command.
	b.config(map[string]any{
		"_no_standard": true,
		"checks":       []map[string]any{{"id": "rightkit-standard-floor", "standard": true, "cmd": "echo ok"}},
		"workspaces":   []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{b.cmd("pass")}}},
	})
	b.commit()
	if reply := pipelineRun(b.dir, "b", nil, ""); reply["status"] != "bad-config" {
		t.Fatalf("no-op standard floor must refuse as bad-config, got %v", reply)
	}
	// A valid standard floor + repo-specific checks pass and emit Rev 5 verdict metadata.
	b.config(map[string]any{
		"_no_standard": true,
		"checks": []map[string]any{
			{"id": "rightkit-standard-floor", "standard": true},
			{"id": "extra-check", "cmd": b.cmd("pass"), "reads": []string{"app"}},
		},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{b.cmd("pass")}}},
	})
	sha := b.commit()
	reply := g3JSON(t, pipelineRun(b.dir, "check", nil, ""))
	if reply["status"] != "pass" {
		t.Fatalf("valid floor should pass: %v", reply)
	}
	ca, _ := reply["class_a"].(map[string]any)
	if ca["budget_s"] != 180.0 || ca["within_budget"] != true {
		t.Fatalf("missing 180s Class A budget telemetry: %v", ca)
	}
	if v, _ := ca["step_list_sha256"].(string); v == "" {
		t.Fatalf("missing step_list_sha256 in Class A result: %v", ca)
	}
	if slow, _ := ca["slowest"].([]any); len(slow) == 0 || len(slow) > 3 {
		t.Fatalf("expected 1..3 slowest checks, got %v", ca["slowest"])
	}
	// The verdict file persisted on disk carries rule_ids, step_list_sha256, and slowest checks.
	rkey, err := repoKey(b.dir)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(p("verdicts", rkey, sha+".json"))
	if err != nil {
		t.Fatalf("missing verdict file: %v", err)
	}
	var verdict map[string]any
	if err := json.Unmarshal(raw, &verdict); err != nil {
		t.Fatalf("invalid verdict json: %v", err)
	}
	if v, _ := verdict["step_list_sha256"].(string); v == "" || verdict["budget_s"] != 180.0 {
		t.Fatalf("verdict missing Rev 5 fields: %v", verdict)
	}
}

func TestG3SixtyMinuteCapG16AndFailedFingerprintProbe(t *testing.T) {
	b := g3Repo(t)
	b.write("app/a.txt", "1\n")
	// G16: no step may run longer than 60 minutes; a list that asks for more is refused, with no override.
	b.config(map[string]any{
		"checks": []map[string]any{{"id": "c1", "cmd": b.cmd("step", b.ledger, "c1", "app/a.txt", "0"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{
			"id": "main", "dir": "app", "reads": []string{"app"}, "timeout_s": 7200,
			"b": []string{b.cmd("pass")}, "build": []string{b.cmd("pass")},
		}},
	})
	b.commit()
	reply := pipelineRun(b.dir, "build", nil, "")
	if reply["status"] != "bad-config" || !strings.Contains(fmt.Sprint(reply["problems"]), "G16") {
		t.Fatalf("expected the step list refused for timeout_s=7200 (G16), got %v", reply)
	}
	if len(b.ran()) != 0 {
		t.Fatalf("a step ran under a list that asks for more than 60 minutes: %v", b.ran())
	}

	// A failing fingerprint probe MUST fail closed instead of caching under an error string.
	b2 := g3Repo(t)
	b2.write("app/a.txt", "1\n")
	b2.config(map[string]any{
		"fingerprints": []string{b2.cmd("fail", "1")},
		"checks":       []map[string]any{{"id": "c1", "cmd": b2.cmd("pass"), "reads": []string{"app"}}},
		"workspaces":   []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{b2.cmd("pass")}}},
	})
	b2.commit()
	reply = pipelineRun(b2.dir, "build", nil, "")
	if reply["status"] != "error" || !strings.Contains(fmt.Sprint(reply["error"]), "fingerprint") {
		t.Fatalf("expected fail-closed fingerprint error, got %v", reply)
	}
}

// RR-4: the caller is told what is wrong with a refused list; `gate ci` answers it with the problems, in words and as
// the one JSON document, and exits as a refusal (2).
func TestG3ARefusedListSaysWhatIsWrong(t *testing.T) {
	b := g3Repo(t)
	b.write("ws1/src.txt", "one\n")
	b.config(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": b.cmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws1", "dir": "ws1", "reads": []string{"ws1"}, "b": []string{"cargo clippy --workspace"}}}, // not the release profile
	})
	b.commit()
	code, out := g3Capture(func() int { return cmdCI([]string{b.dir, "--to", "b"}) })
	if code != 2 || !strings.Contains(out, "the step list has problems") || !strings.Contains(strings.SplitN(out, "the step list has problems", 2)[1], "release") {
		t.Fatalf("plain gate ci on a refused list: %d\n%s", code, out)
	}
	code, out = g3Capture(func() int { return cmdCI([]string{b.dir, "--to", "b", "--json"}) })
	var answer map[string]any
	if err := json.Unmarshal([]byte(out), &answer); err != nil {
		t.Fatalf("not one JSON document: %v\n%s", err, out)
	}
	if problems, _ := answer["problems"].([]any); code != 2 || answer["final"] != "refused" || len(problems) == 0 {
		t.Fatalf("gate ci --json on a refused list: %d %v", code, answer)
	}
}

// G3, 11 December: a step whose program the machine lacks (cargo-deny, ruff) failed when its turn came, after
// Class A and the compiles before it. Now nothing runs, the reply names the program, and gate doctor lists it.
func TestG3AProgramTheMachineLacksIsNamedBeforeAnythingRuns(t *testing.T) {
	b := g3Repo(t)
	b.write("app/a.txt", "1\n")
	b.config(map[string]any{
		"checks": []map[string]any{{"id": "c1", "cmd": b.cmd("step", b.ledger, "c1", "app/a.txt", "0"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"},
			"b":       []string{b.cmd("step", b.ledger, "main-b", "a.txt", "0")},
			"package": []string{"gate-no-such-packager --release"}}},
	})
	b.commit()
	reply := pipelineRun(b.dir, "package", nil, "")
	if reply["status"] != "error" || !strings.Contains(fmt.Sprint(reply["error"]), "gate-no-such-packager") || len(b.ran()) != 0 {
		t.Fatalf("a request that needs a missing program: %v; ran: %v", reply, b.ran())
	}
	if reply := pipelineRun(b.dir, "b", nil, ""); reply["status"] != "queued" && reply["status"] != "pass" {
		t.Fatalf("a request that does not reach the package step was refused: %v", reply)
	}
	if code, out := g3Capture(func() int { return doctorRepo(b.dir) }); code == 0 || !strings.Contains(out, "missing: gate-no-such-packager") {
		t.Fatalf("gate doctor on the repository: %d\n%s", code, out)
	}
}

// -- who may sign ---------------------------------------------------------------------------------------------------

// g3Words is a command as a step that signs must be written: words, each in plain double quotes, nothing for a
// shell to read.
func g3Words(words ...string) string { return `"` + strings.Join(words, `" "`) + `"` }

// g3Signs is a step list whose package step is the sealed signing program: an interpreter and the script it runs,
// both pinned.
func g3Signs(t *testing.T) (cfg map[string]any, interp, sealed string) {
	t.Helper()
	dir := t.TempDir()
	interp, sealed = filepath.Join(dir, "teststep"+g3Exe()), filepath.Join(dir, "sealed", "sign.sealed")
	gate := filepath.Join(dir, "gate"+g3Exe())
	pin := func(program, seed string) map[string]any {
		return map[string]any{"program": program, "sha256": sha256Hex([]byte(seed))}
	}
	cfg = map[string]any{
		"checks": []any{map[string]any{"id": "ok", "cmd": "echo ok"}},
		"workspaces": []any{map[string]any{"id": "ws1", "dir": "ws1", "reads": []any{"ws1"},
			"b":     []any{"echo b"},
			"build": []any{"echo build"},
			"package": []any{map[string]any{"cmd": g3Words(interp, sealed, gate, "sign", "answers.jsonl"),
				"signs": []any{pin(interp, "interpreter"), pin(sealed, "sealed")}}}}},
	}
	return cfg, interp, sealed
}

func g3Package(cfg map[string]any) map[string]any {
	return cfg["workspaces"].([]any)[0].(map[string]any)["package"].([]any)[0].(map[string]any)
}

// g3Parse parses the list as written, and gives what it was refused for.
func g3Parse(t *testing.T, cfg map[string]any) []string {
	t.Helper()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, err = parseConfig(string(raw), configFile)
	if err == nil {
		return nil
	}
	bad, ok := err.(*ConfigError)
	if !ok {
		t.Fatalf("expected a ConfigError, got %v", err)
	}
	return bad.Problems
}

func TestG3AuthorityASigningStepIsPlainWordsNamingTheSealedProgram(t *testing.T) {
	cfg, interp, _ := g3Signs(t)
	if problems := g3Parse(t, cfg); len(problems) != 0 {
		t.Fatalf("the signing step as it should be written was refused: %v", problems)
	}
	signer := g3Package(cfg)["cmd"].(string)
	for _, cmd := range []string{
		signer + " && " + g3Words(interp, "ask", "x", "sign", "y"),  // a shell would run a second program
		g3Words(interp) + " ask " + signer[len(g3Words(interp))+1:], // not the sealed program that is run
	} {
		g3Package(cfg)["cmd"] = cmd
		if joined := strings.Join(g3Parse(t, cfg), " "); !strings.Contains(joined, "run without a shell") {
			t.Fatalf("%s\nwas taken as a signing step: %q", cmd, joined)
		}
	}
}

func TestG3AuthorityAnInterpreterThatIsNotPinnedIsRefused(t *testing.T) {
	// A script's interpreter is the process the gate starts and lets sign, so 'signs' must pin it too, not
	// leave it to whatever is first on PATH.
	cfg, _, _ := g3Signs(t)
	if problems := g3Parse(t, cfg); len(problems) != 0 {
		t.Fatalf("the signing step as it should be written was refused: %v", problems)
	}
	g3Package(cfg)["signs"] = g3Package(cfg)["signs"].([]any)[1]
	if joined := strings.Join(g3Parse(t, cfg), " "); !strings.Contains(joined, "the programs 'signs' pins as its first words") {
		t.Fatalf("an interpreter that is not pinned: %q", joined)
	}
}

func TestG3AuthoritySignsIsOnlyForAPackageStepWithAnAbsoluteProgram(t *testing.T) {
	cfg, _, _ := g3Signs(t)
	var inBuild map[string]any
	raw, _ := json.Marshal(g3Package(cfg))
	_ = json.Unmarshal(raw, &inBuild)
	cfg["workspaces"].([]any)[0].(map[string]any)["build"] = []any{inBuild}
	g3Package(cfg)["signs"].([]any)[1].(map[string]any)["program"] = "sealed/sign.sealed"
	problems := g3Parse(t, cfg)
	if len(problems) == 0 {
		t.Fatal("signs in the wrong places was taken")
	}
	refused := map[string]bool{}
	for _, problem := range problems {
		if strings.Contains(problem, "'signs'") {
			refused[strings.SplitN(problem, ":", 2)[0]] = true
		}
	}
	if len(refused) != 2 || !refused["workspaces[0].build[0]"] || !refused["workspaces[0].package[0]"] {
		t.Fatalf("where 'signs' was refused: %v\n%v", refused, problems)
	}
}
