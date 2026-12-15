package e2e_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// ssot2DiagnosticsGitCalls reads the ledger of git programs started so far: one argument list per start.
func ssot2DiagnosticsGitCalls(t *testing.T, ledger string) [][]string {
	t.Helper()
	raw, err := os.ReadFile(ledger)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var calls [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var row struct {
			Args []string `json:"args"`
		}
		if json.Unmarshal([]byte(line), &row) == nil && row.Args != nil {
			calls = append(calls, row.Args)
		}
	}
	return calls
}

// ssot2DiagnosticsGitPurpose names what a git start was for, as the gate's callers use it.
func ssot2DiagnosticsGitPurpose(args []string) string {
	for len(args) >= 2 && (args[0] == "-C" || args[0] == "-c" || args[0] == "--git-dir" || args[0] == "--work-tree") {
		args = args[2:]
	}
	if len(args) == 0 {
		return "none"
	}
	return args[0]
}

// ssot2DiagnosticsObserveGit builds a program that stands in front of git on the gate's PATH and records every
// start; it returns the ledger it writes. Every service and every request of the box then goes through it.
func ssot2DiagnosticsObserveGit(t *testing.T, b *envBox) string {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("this test needs git: %v", err)
	}
	real, _ = filepath.Abs(real)
	dir := filepath.Join(b.tmp, "observed-git")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	wd, _ := os.Getwd()
	c := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(dir, "git"+exeExt), filepath.Join("testdata", "ssot2-diagnostics", "gitwrap", "main.go"))
	c.Dir, c.Env = wd, append(os.Environ(), "GOFLAGS=-buildvcs=false")
	if raw, err := c.CombinedOutput(); err != nil {
		t.Fatalf("building the git observer: %v\n%s", err, raw)
	}
	ledger := filepath.Join(b.tmp, "git-starts.jsonl")
	b.env["SSOT2_GIT_REAL"], b.env["SSOT2_GIT_LEDGER"] = real, ledger
	pathKey := "PATH" // Windows spells it Path: the one the box already has is the one to put the observer before
	for k := range b.env {
		if strings.EqualFold(k, "PATH") {
			pathKey = k
		}
	}
	b.env[pathKey] = dir + string(os.PathListSeparator) + b.env[pathKey]
	return ledger
}

// L196 (13 December, run 49132254660): 38 ordinary Windows edits launched 2,933 Git processes, and 38 repeats that
// ran no command another 835, against 76 in the reference: Git was asked about files one by one. Here the real gate
// is run with every git start recorded, on a declared set of 4 and then of 40 single-file checks, cold, warm
// (nothing changed) and after one file changed: the number of git starts for one request is small, does not grow
// with the number of declared files, and no start names one declared file. The same request through a wrapper that
// really does ask per file is counted too, so the count is shown to see it.
func TestL196GitProcessStartsPerRequestDoNotGrowWithDeclaredInputsOrRepeats(t *testing.T) {
	b := newBox(t)
	ledger := ssot2DiagnosticsObserveGit(t, b)
	small := map[string]map[string]int{}
	for _, size := range []struct {
		name string
		n    int
	}{{"small", 4}, {"large", 40}} {
		folder := "inputs-" + size.name
		checks := []map[string]any{}
		for i := 0; i < size.n; i++ {
			file := fmt.Sprintf("%s/file-%03d.txt", folder, i)
			b.write(file, "committed input\n")
			checks = append(checks, map[string]any{"id": fmt.Sprintf("%s-check-%03d", size.name, i), "cmd": stepCmd("pass"), "reads": []string{file}})
		}
		b.writeConfig(map[string]any{"checks": checks})
		b.commit("declare " + size.name)
		for _, state := range []string{"cold", "warm", "edit"} {
			if state == "edit" {
				b.write(folder+"/file-000.txt", "one committed input changed\n")
				b.commit("one input changed in " + size.name)
			}
			before := len(ssot2DiagnosticsGitCalls(t, ledger))
			code, reply := b.ciJSON("check")
			if code != 0 || reply["final"] != "pass" && reply["status"] != "pass" {
				t.Fatalf("%s %s: the request: %d %v", size.name, state, code, reply)
			}
			counts, _ := reply["class_a"].(map[string]any)["counts"].(map[string]any)
			wantRan := map[string]float64{"cold": float64(size.n), "warm": 0, "edit": 1}[state]
			if counts["ran"] != wantRan {
				t.Fatalf("%s %s: the good control: %v checks ran, want %v: %v", size.name, state, counts["ran"], wantRan, counts)
			}
			calls := ssot2DiagnosticsGitCalls(t, ledger)[before:]
			purposes := map[string]int{}
			for _, args := range calls {
				purposes[ssot2DiagnosticsGitPurpose(args)]++
				for _, arg := range args {
					if strings.Contains(arg, "file-0") {
						t.Fatalf("%s %s: a git start asked about one declared file: %v", size.name, state, args)
					}
				}
			}
			if len(calls) == 0 || len(calls) > 64 || purposes["ls-tree"] > 4 {
				t.Fatalf("%s %s: %d git starts for one request (%v), more than a request's own work", size.name, state, len(calls), purposes)
			}
			if size.name == "small" {
				small[state] = purposes
				continue
			}
			for purpose, n := range purposes {
				if n > small[state][purpose]+2 {
					t.Fatalf("%s: git starts of %q grew with the declared inputs: 4 inputs %v, 40 inputs %v", state, purpose, small[state], purposes)
				}
			}
		}
	}
}

// ssot2DiagnosticsLongOutput is a file of 100 numbered lines, so that a tail that is bounded can be told from output kept whole.
func ssot2DiagnosticsLongOutput(b *envBox) string {
	var long []string
	for i := 0; i < 100; i++ {
		long = append(long, fmt.Sprintf("output line %03d", i))
	}
	b.write("ws1/long.txt", strings.Join(long, "\n")+"\n")
	return filepath.Join(b.repo, "ws1", "long.txt")
}

// L202 and L213, the timeout ending (14 December, #27 and #2379): a step that outlives its time is ended by the gate,
// and after a preflight that ran, and again after one answered from the gate's cache, the failed job still says it
// failed, in which workspace, which step, that the step was ended by its time (timed_out), the bounded last output and
// where the whole log is: in the one JSON document, in what a person reads, and in the job's retained result.
func TestL202L213AStepEndedByItsTimeIsReportedWithItsWorkspaceStepAndLastOutput(t *testing.T) {
	b := newBox(t)
	long := ssot2DiagnosticsLongOutput(b)
	b.write("ws1/src.txt", "one\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"ws1/src.txt"}}},
		"workspaces": []map[string]any{{"id": "ws1", "dir": "ws1", "reads": []string{"ws1"}, "timeout_s": 3,
			"b": []string{stepCmd("print", long) + " && " + stepCmd("sleep", "120")}}},
	})
	b.commit("a b step that prints and then outlives its time")
	// The step is `sleep 120`: nothing but its time can end it, so a failure of it is the time's.
	for round := 0; round < 2; round++ { // the first preflight runs its checks, the second is answered from the cache
		begun := time.Now()
		code, reply := b.ciJSON("b", "--workspace", "ws1")
		counts, _ := reply["class_a"].(map[string]any)["counts"].(map[string]any)
		if round == 0 && counts["ran"] == 0.0 || round == 1 && (counts["ran"] != 0.0 || counts["cached"] != counts["total"]) {
			t.Fatalf("round %d: the preflight was not %s: %v", round, []string{"run", "a cache hit"}[round], counts)
		}
		results, _ := reply["results"].([]any)
		if code != 1 || reply["final"] != "fail" || len(results) != 1 {
			t.Fatalf("round %d: %d %v", round, code, reply)
		}
		if took := time.Since(begun); took > 60*time.Second {
			t.Fatalf("round %d: a step capped at 3 s ran %s", round, took)
		}
		result := results[0].(map[string]any)
		step := stepNamed(result, "b:1")
		tail, _ := step["tail"].(string)
		if result["status"] != "fail" || result["workspace"] != "ws1" || result["outcome"] != "code-failure" || step == nil ||
			step["status"] != "fail" || step["timed_out"] != true {
			t.Fatalf("round %d: the timed-out step lost its workspace, name or the fact that its time ended it: %v", round, result)
		}
		if len(strings.Split(tail, "\n")) > 30 || len(tail) > 8000 || !strings.Contains(tail, "output line 099") || strings.Contains(tail, "output line 000") {
			t.Fatalf("round %d: the output is not the bounded last lines (%d bytes):\n%s", round, len(tail), tail)
		}
		full, err := os.ReadFile(fmt.Sprint(step["log"]))
		if err != nil || !strings.Contains(string(full), "output line 000") || !strings.Contains(string(full), "output line 099") {
			t.Fatalf("round %d: the step's log does not hold the whole output: %v", round, err)
		}
		retained := jobResult(b, fmt.Sprint(result["job"]))
		if retained == nil || stepNamed(retained, "b:1")["timed_out"] != true || stepNamed(retained, "b:1")["tail"] != tail {
			t.Fatalf("round %d: the job's retained result differs from the answer: %v", round, retained)
		}
		hcode, text, errOut := b.gate("ci", b.repo, "--to", "b", "--workspace", "ws1")
		if hcode != 1 || !strings.Contains(text, "fail     b:1") || !strings.Contains(text, "workspace ws1") || !strings.Contains(text, "01-b-1.log") || !strings.Contains(text, "output line 099") {
			t.Fatalf("round %d: what a person reads: %d\n%s%s", round, hcode, text, errOut)
		}
	}
}

// L202 and L213, the interrupted ending: Class A passed, the job's runner is killed while its step is held. The
// terminal reason is kept and said: in the job's retained result, in `gate status <job>` (what a person reads and
// --json), and by `gate wait`, which the RightKit door relays; the answer of the request that queued it was
// machine-readable and complete; a running job's status shows it running until then.
func TestL202L213AnInterruptedJobKeepsItsTerminalReasonAndWorkspaceAfterGreenPreflight(t *testing.T) {
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "release"))
	b.write("ws1/src.txt", "one\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"ws1/src.txt"}}},
		"workspaces": []map[string]any{{"id": "ws1", "dir": "ws1", "reads": []string{"ws1"}, "b": []string{stepCmd("hold", hold)}}},
	})
	commit := b.commit("a step that is held")
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "ws1")
	if a, _ := reply["class_a"].(map[string]any); a["status"] != "pass" || reply["status"] != "queued" {
		t.Fatalf("the preflight was not green before the job: %v", reply)
	}
	job := jobIDs(reply)[0]
	marker := laneState(t, b, "running", job) // the step is held, and the gate says the job is running
	if st := ssotDiagnosticsStatus(t, b); len(st["running"].([]any)) != 1 || st["running"].([]any)[0].(map[string]any)["id"] != job {
		t.Fatalf("a held job is not shown as running: %v", st["running"])
	}
	kill(t, marker["runner_pid"])
	res := resultOf(t, b, job)
	reason, _ := res["reason"].(string)
	if res["status"] != "interrupted" || res["outcome"] != "infrastructure" || res["workspace"] != "ws1" || res["commit"] != commit ||
		!strings.HasPrefix(reason, "the runner stopped while this job was running") {
		t.Fatalf("the interrupted job lost its terminal reason, workspace or commit: %v", res)
	}
	// What a person reads, what a program reads, and what the door relays (`gate wait`) all carry the reason.
	_, text, _ := b.gate("status", job)
	if !strings.Contains(text, "job "+job+": interrupted") || !strings.Contains(text, "workspace ws1") || !strings.Contains(text, reason) {
		t.Fatalf("gate status for a person:\n%s", text)
	}
	code, out, _ := b.gate("status", job, "--json")
	var asked map[string]any
	if err := json.Unmarshal([]byte(out), &asked); err != nil || code != 0 || asked["status"] != "interrupted" || asked["reason"] != reason {
		t.Fatalf("gate status --json is not the one document with the reason: %d %v %s", code, err, out)
	}
	wcode, waited, _ := b.gate("wait", job, "--timeout", "30")
	if wcode != 1 || !strings.Contains(waited, "job "+job+": interrupted") || !strings.Contains(waited, reason) {
		t.Fatalf("gate wait does not carry the terminal reason: %d\n%s", wcode, waited)
	}
}

// ssot2DiagnosticsTree is every path under dir with its size, modification time and content: what a folder holds.
func ssot2DiagnosticsTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	held := map[string]string{}
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		text := fmt.Sprintf("%v %d %d", info.IsDir(), info.Size(), info.ModTime().UnixNano())
		if !info.IsDir() {
			raw, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			text += " " + string(raw)
		}
		held[filepath.ToSlash(rel)] = text
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return held
}

// ssot2DiagnosticsGenerationFolders is every folder under dir that is named like a numbered generation of a cache
// (g/018): a folder called g that holds a folder of three digits.
func ssot2DiagnosticsGenerationFolders(t *testing.T, dir string) []string {
	t.Helper()
	var found []string
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err == nil && info.IsDir() && info.Name() == "g" {
			kids, _ := os.ReadDir(path)
			for _, kid := range kids {
				if len(kid.Name()) == 3 && strings.Trim(kid.Name(), "0123456789") == "" {
					found = append(found, filepath.Join(path, kid.Name()))
				}
			}
		}
		return nil
	})
	return found
}

// L81 (29 November): g/018 and g/024 in the sccache folder were read as the gate's cache generations. They were
// sccache's own. With the caller's RUSTC_WRAPPER and SCCACHE_DIR set to a wrapper that behaves as sccache does
// (numbered g/NNN folders of its own), a real Cargo build through the gate never runs the caller's wrapper and never
// touches that folder, `gate trim` leaves it as it is, and the gate's own cache folders are never numbered
// generations of that kind and never inside it: what is in g/NNN is the caller's, and the gate's owners are
// the repositories (the other L81 test).
func TestL81ACallersSccacheFoldersAreNotTouchedByTheGateAndTheGatesOwnAreNotNumberedGenerations(t *testing.T) {
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Fatalf("this test needs cargo on the machine: %v", err)
	}
	b := newBox(t)
	wd, _ := os.Getwd()
	wrapper := filepath.Join(b.tmp, "wrapper"+exeExt)
	c := exec.Command("go", "build", "-trimpath", "-o", wrapper, filepath.Join("testdata", "ssot2-diagnostics", "wrapper", "main.go"))
	c.Dir, c.Env = wd, append(os.Environ(), "GOFLAGS=-buildvcs=false")
	if raw, err := c.CombinedOutput(); err != nil {
		t.Fatalf("building the wrapper: %v\n%s", err, raw)
	}
	sccache := filepath.Join(b.tmp, "sccache")
	for _, gen := range []string{"018", "024"} {
		if err := os.MkdirAll(filepath.Join(sccache, "g", gen), 0o755); err != nil || os.WriteFile(filepath.Join(sccache, "g", gen, "entry"), []byte("sccache's own "+gen+"\n"), 0o644) != nil {
			t.Fatal(err)
		}
	}
	b.env["RUSTC_WRAPPER"], b.env["SCCACHE_DIR"] = wrapper, sccache
	makeCargoWorkspace(b)

	// Control: a build outside the gate does run the caller's wrapper, and the wrapper does write into its folder,
	// so a build that is run through the gate and leaves the folder alone has been seen to leave it alone.
	outside := exec.Command("cargo", "check", "--workspace", "--locked", "--offline")
	outside.Dir, outside.Env = b.repo, append(b.envList(), "CARGO_TARGET_DIR="+filepath.Join(b.tmp, "outside-target"))
	if out, err := outside.CombinedOutput(); err != nil {
		t.Fatalf("the control build outside the gate: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(sccache, "g", "099", "used")); err != nil {
		t.Fatalf("the control: the caller's wrapper was not run by Cargo outside the gate: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(sccache, "g", "099")); err != nil {
		t.Fatal(err)
	}
	// Old enough for `gate trim` to take anything of the gate's that age.
	for _, path := range []string{filepath.Join(sccache, "g", "018", "entry"), filepath.Join(sccache, "g", "024", "entry"), filepath.Join(sccache, "g", "018"), filepath.Join(sccache, "g", "024")} {
		old := time.Now().Add(-400 * 24 * time.Hour)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	before := ssot2DiagnosticsTree(t, sccache)

	code, reply := b.ciJSON("build")
	if code != 0 || reply["final"] != "pass" {
		t.Fatalf("the build through the gate: %d %v", code, reply)
	}
	step, _ := ssotDiagnosticsStep(t, reply)
	if cache, _ := step["cache"].(map[string]any); cache["compiled"] == nil || cache["compiled"] == 0.0 {
		t.Fatalf("the gate's build compiled nothing, so it shows nothing: %v", step)
	}
	if after := ssot2DiagnosticsTree(t, sccache); !reflect.DeepEqual(before, after) {
		t.Fatalf("the caller's sccache folder was changed by the gate's build:\nbefore %v\nafter  %v", before, after)
	}
	if code, out, errOut := b.gate("trim", "--days", "1"); code != 0 {
		t.Fatalf("gate trim: %d %s%s", code, out, errOut)
	}
	if after := ssot2DiagnosticsTree(t, sccache); !reflect.DeepEqual(before, after) {
		t.Fatalf("gate trim changed the caller's sccache folder:\nbefore %v\nafter  %v", before, after)
	}
	// The gate's own folders: named by owner, never as numbered generations, never inside the caller's.
	code, out, errOut := b.gate("paths", "--json")
	var layout map[string]string
	if code != 0 || json.Unmarshal([]byte(out), &layout) != nil {
		t.Fatalf("gate paths: %d %s%s", code, out, errOut)
	}
	roots := map[string]bool{}
	for _, key := range []string{"home", "build_dir", "shared_root", "cache_dir", "builds_dir"} {
		if layout[key] != "" {
			roots[layout[key]] = true
			if strings.HasPrefix(layout[key], sccache) {
				t.Fatalf("the gate's %s (%s) is inside the caller's sccache folder", key, layout[key])
			}
		}
	}
	if len(roots) < 3 {
		t.Fatalf("gate paths named too few folders to look in: %v", layout)
	}
	for root := range roots {
		if numbered := ssot2DiagnosticsGenerationFolders(t, root); len(numbered) > 0 {
			t.Fatalf("the gate's own folder %s holds numbered generation folders like sccache's: %v", root, numbered)
		}
	}
}

// L143 (Legion, 9 December): a check that cannot run must not read as a check that passed. The two tests here that
// need real Cargo are run again as a program of their own on a machine whose PATH holds no Cargo: each must fail
// (and say why), and neither may be skipped, since a skipped test is a pass nobody can tell from a real one.
func TestL143TheCargoTestsOfThisBatchFailRatherThanSkipWhenCargoIsMissing(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wd, _ := os.Getwd()
	nothing := filepath.Join(t.TempDir(), "no-programs")
	if err := os.MkdirAll(nothing, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"TestL143TheRetainedLogAndSummarySeparateReusedUnitsFromCompilerRuns",
		"TestL81ACallersSccacheFoldersAreNotTouchedByTheGateAndTheGatesOwnAreNotNumberedGenerations",
	} {
		c := exec.Command(self, "-test.run", "^"+name+"$", "-test.v", "-test.timeout", "2m")
		c.Dir = wd
		c.Env = append(os.Environ(), "PATH="+nothing, "GATE_E2E_BINS="+filepath.Dir(gateBin))
		raw, runErr := c.CombinedOutput()
		out := string(raw)
		ee, failed := runErr.(*exec.ExitError)
		if !failed || ee.ExitCode() != 1 || !strings.Contains(out, "--- FAIL: "+name) || !strings.Contains(out, "this test needs cargo on the machine") ||
			strings.Contains(out, "--- SKIP") || strings.Contains(out, "--- PASS: "+name) {
			t.Fatalf("%s on a machine with no cargo did not fail with its reason (error %v):\n%s", name, runErr, out)
		}
	}
}

// L212 (14 December, run 49200285212): main's Windows compile failed and a diagnostic branch's passed; nothing
// explained the failure. Here the native step is real Cargo: a commit that does not compile keeps its failing step,
// its exit code, the bounded last diagnostics of the compiler and the whole log. A later commit that does compile,
// and passes, neither clears the first commit's failure nor explains it: asked for the first commit again, the gate
// fails it again with the same diagnostics, and the failed job's retained result is exactly as it was.
func TestL212AFailedNativeCompileKeepsItsBoundedDiagnosticsAndALaterGreenCommitDoesNotClearIt(t *testing.T) {
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Fatalf("this test needs cargo on the machine: %v", err)
	}
	b := newBox(t)
	broken := "fn main() {\n"
	for i := 0; i < 40; i++ {
		broken += fmt.Sprintf("    let value_%02d: u32 = \"text %02d\";\n", i, i)
	}
	broken += "}\n"
	b.write("Cargo.toml", "[package]\nname = \"native_app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("src/main.rs", broken)
	c := exec.Command("cargo", "generate-lockfile", "--offline")
	c.Dir, c.Env = b.repo, b.envList()
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("cargo generate-lockfile: %v\n%s", err, out)
	}
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"Cargo.toml"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": ".", "reads": []string{"src", "Cargo.toml", "Cargo.lock"},
			"b": []string{"cargo check --locked --release"}}},
	})
	failedCommit := b.commit("main: does not compile")
	diagnose := func(reply map[string]any) (map[string]any, map[string]any, string) {
		t.Helper()
		results, _ := reply["results"].([]any)
		if len(results) != 1 {
			t.Fatalf("not one job: %v", reply)
		}
		result := results[0].(map[string]any)
		step := stepNamed(result, "b:1")
		tail, _ := step["tail"].(string)
		return result, step, tail
	}
	code, reply := b.ciJSON("b", "--workspace", "main")
	failed, step, tail := diagnose(reply)
	if code != 1 || reply["final"] != "fail" || failed["status"] != "fail" || failed["commit"] != failedCommit || failed["workspace"] != "main" ||
		step == nil || step["status"] != "fail" || step["exit"] != 101.0 {
		t.Fatalf("the commit that does not compile: %d %v", code, reply)
	}
	full, err := os.ReadFile(fmt.Sprint(step["log"]))
	if err != nil || strings.Count(string(full), "error[E0308]") < 40 {
		t.Fatalf("the step's log does not hold the compiler's whole output (%v):\n%.600s", err, full)
	}
	if lines := strings.Split(tail, "\n"); len(lines) > 30 || len(tail) > 8000 || !strings.Contains(tail, "could not compile `native_app`") ||
		strings.Count(tail, "error[E0308]") >= 40 {
		t.Fatalf("the diagnostics are not the bounded last lines of the compiler's output (%d lines, %d bytes):\n%s", len(lines), len(tail), tail)
	}
	retained := func() []byte {
		raw, err := os.ReadFile(filepath.Join(b.home, "jobs", fmt.Sprint(failed["job"]), "result.json"))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before := retained()

	// A different commit compiles and passes: the control, so that a green run really happened.
	b.write("src/main.rs", "fn main() {\n    println!(\"compiles\");\n}\n")
	greenCommit := b.commit("a diagnostic commit that compiles")
	if code, reply := b.ciJSON("b", "--workspace", "main"); code != 0 || reply["final"] != "pass" {
		t.Fatalf("the commit that compiles: %d %v", code, reply)
	} else if green, _, _ := diagnose(reply); green["commit"] != greenCommit || green["status"] != "pass" {
		t.Fatalf("the green run is not of the other commit: %v", green)
	}
	// The failed commit, asked for again, fails again with its own diagnostics.
	code, out, errOut := b.gate("ci", b.repo, "--to", "b", "--workspace", "main", "--commit", failedCommit, "--json")
	var again map[string]any
	if err := json.Unmarshal([]byte(out), &again); err != nil {
		t.Fatalf("the second ask for the failed commit: %d %v\n%s%s", code, err, out, errOut)
	}
	second, step2, tail2 := diagnose(again)
	if code != 1 || again["final"] != "fail" || second["commit"] != failedCommit || second["status"] != "fail" || step2["status"] != "fail" || step2["exit"] != 101.0 ||
		!strings.Contains(tail2, "could not compile `native_app`") {
		t.Fatalf("a later green commit cleared or explained the failed one: %d %v", code, again)
	}
	if !bytes.Equal(before, retained()) {
		t.Fatalf("the failed job's retained result changed after another commit passed")
	}
}
