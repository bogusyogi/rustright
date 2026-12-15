package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// L57: a clippy command that is refused must leave the invocation and the reason where the person can read them,
// and a supported clippy command runs without building the program.
func TestL57ARefusedClippyKeepsItsInvocationAndReason(t *testing.T) {
	s := newStandinBox(t)
	const supported = "cargo clippy --workspace --all-targets --locked --release -- -D warnings"
	const unsupported = "cargo clippy --workspace --all-targets --locked -- -D warnings"
	// good control: the supported form runs real clippy, keeps its invocation, and builds no program
	s.ws()["b"] = []any{supported}
	s.ws()["build"] = []any{"cargo build --workspace --locked --release"}
	s.recommit("a supported clippy")
	s.startServices()
	code, result := s.attempt(t, "b")
	step := stepNamed(result, "b:1")
	logPath, ok := step["log"].(string)
	if !ok {
		t.Fatalf("missing supported clippy log (exit %d), result %v", code, result)
	}
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 || result["status"] != "pass" || step["status"] != "pass" || !strings.HasPrefix(string(log), "$ "+supported+"\n") ||
		cacheOf(t, result, "b:1")["compiled"].(float64) < 1 {
		t.Fatalf("the supported clippy command: %d %v\n%s", code, step, log)
	}
	if exists(filepath.Join(result["target"].(string), "release", "app"+exeExt)) {
		t.Fatal("a clippy step built the program")
	}
	// defect arm 1: the unsupported form is refused before anything runs, naming the command and the reason
	s.ws()["b"] = []any{unsupported}
	s.recommit("clippy without --release")
	code, reply := s.runJSON("b")
	problems, _ := reply["problems"].([]any)
	want := `workspace "main": only the release profile is built: add --release: "` + unsupported + `"`
	if code != 2 || reply["status"] != "bad-config" || len(problems) != 1 || problems[0] != want || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("an unsupported clippy command: %d %v", code, reply)
	}
	hcode, out, _ := s.gate("run", "--to", "b")
	if hcode != 2 || !strings.Contains(out, "refused: the step list has problems:\n  "+want) {
		t.Fatalf("the refusal said to a person: %d\n%s", hcode, out)
	}
	// defect arm 2: the same command run by a script is refused at the compiler, and the step's log keeps both
	script := stepCmd("run", "cargo", "clippy", "--workspace", "--all-targets", "--locked", "--", "-D", "warnings")
	s.ws()["b"] = []any{script}
	s.recommit("clippy in a script")
	code, result = s.attempt(t, "b")
	step = stepNamed(result, "b:1")
	logPath, ok = step["log"].(string)
	if !ok {
		t.Fatalf("missing refused clippy log (exit %d), result %v", code, result)
	}
	log, err = os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if code != 1 || step["status"] != "fail" || !strings.HasPrefix(string(log), "$ "+script+"\n") ||
		!strings.Contains(string(log), "gate: refused: only the release profile is built, and this compile is in the 'debug' profile") ||
		!strings.Contains(step["tail"].(string), "only the release profile is built") {
		t.Fatalf("a refused clippy in a script: %d %v\n%s", code, step, log)
	}
}

// L59 and L48: a step list names its systems; this host runs its own steps and tests and leaves out another
// system's, and a list that names no real system is refused.
func TestL59L48TheHostRunsItsOwnStepsAndTestsAndLeavesOutAnotherSystems(t *testing.T) {
	b := newBox(t)
	here, other := strings.Replace(runtime.GOOS, "darwin", "macos", 1), "windows"
	if here == "windows" {
		other = "linux"
	}
	b.write("src.txt", "ok\n")
	step := func(label string, systems ...string) map[string]any {
		m := map[string]any{"cmd": stepCmd("step", b.ledger, label, "src.txt", "0")}
		if systems != nil {
			m["systems"] = systems
		}
		return m
	}
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []any{
			map[string]any{"id": "w", "dir": ".", "reads": []string{"src.txt"},
				"b":     []any{step("b-here", here), step("b-there", other)},
				"tests": []any{step("test-here", here), step("test-there", other)}},
			map[string]any{"id": "elsewhere", "systems": []string{other}, "dir": ".", "b": []any{step("ws-there")}},
		},
	})
	b.commit("steps for two systems")
	b.startServices()
	_, reply := b.runJSON("build")
	jobs, _ := reply["jobs"].([]any)
	if reply["status"] != "queued" || len(jobs) != 1 || jobs[0].(map[string]any)["workspace"] != "w" {
		t.Fatalf("the request named another system's workspace: %v", reply)
	}
	code, results := b.waitJobs(reply)
	if code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the host's own steps: %d %v", code, results)
	}
	ran := map[string]string{}
	for _, kind := range []string{"step", "test"} {
		for _, e := range b.ledgerEvents(kind) {
			ran[e["label"].(string)] = kind
		}
	}
	if len(ran) != 2 || ran["b-here"] != "step" || ran["test-here"] != "test" {
		t.Fatalf("what ran on %s: %v", here, ran)
	}
	if stepNamed(results[0], "test:1")["status"] != "pass" {
		t.Fatalf("the host's test did not run as a test step: %v", results[0]["steps"])
	}
	// defect arm: a list naming a system that does not exist is refused with its reason and runs nothing
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}, {"id": "odd", "cmd": stepCmd("pass"), "systems": []string{"beos"}}}})
	b.commit("a system that is not one")
	before := len(b.ledgerEvents(""))
	code, bad := b.runJSON("check")
	problems, _ := bad["problems"].([]any)
	if code != 2 || bad["status"] != "bad-config" || len(problems) != 1 || !strings.Contains(problems[0].(string), `'systems' is a non-empty list of "windows", "macos" and "linux"`) || len(b.ledgerEvents("")) != before {
		t.Fatalf("an unknown system: %d %v", code, bad)
	}
}

// L31: the gate was asked from a nested folder and a workspace sits below its Cargo root. The manifest that counts
// is the one in the workspace's own folder, and the root above it is guarded too: two sources of one local package
// at the same place under a root are not mixed in the shared build folder.
func TestL31ANestedCargoWorkspaceIsBuiltFromItsFolderAndGuardedByItsRoot(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	repos := []string{filepath.Join(b.tmp, "r-one"), filepath.Join(b.tmp, "r-two")}
	for i, dir := range repos {
		says := []string{"one", "two"}[i]
		_ = os.MkdirAll(dir, 0o755)
		b.gitIn(dir, "init", "-q")
		for k, v := range map[string]string{"user.email": "e2e@orthic.local", "user.name": "E2E", "core.autocrlf": "false", "commit.gpgsign": "false"} {
			b.gitIn(dir, "config", k, v)
		}
		for rel, text := range map[string]string{
			"Cargo.toml":             "[workspace]\nmembers = [\"crates/app\"]\nresolver = \"2\"\n",
			"crates/app/Cargo.toml":  "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
			"crates/app/src/main.rs": "fn main() {\n    println!(\"" + says + "\");\n}\n",
			".gitignore":             "target/\n",
		} {
			full := filepath.Join(dir, filepath.FromSlash(rel))
			_ = os.MkdirAll(filepath.Dir(full), 0o755)
			if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		cargoIn(b, dir, "generate-lockfile", "--offline")
		cfg, _ := json.Marshal(withStandard(map[string]any{
			"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
			"workspaces": []map[string]any{{"id": "app", "dir": "crates/app", "reads": []string{"crates/app", "Cargo.toml", "Cargo.lock"}, "b": []string{"cargo build --release --locked --offline"}}},
		}))
		if err := os.WriteFile(filepath.Join(dir, "gate.json"), cfg, 0o644); err != nil {
			t.Fatal(err)
		}
		b.gitIn(dir, "add", "-A")
		b.gitIn(dir, "commit", "-q", "-m", "app")
	}
	b.startServices()
	result := func(repo string) map[string]any {
		// asked from the nested folder itself, not from the repository's root
		reply := askIn(t, b, filepath.Join(repo, "crates", "app"), "b")
		ids := jobIDs(reply)
		if len(ids) != 1 {
			t.Fatalf("the request from %s: %v", repo, reply)
		}
		_, _, _ = b.gate(append([]string{"wait", "--timeout", "300"}, ids...)...)
		return jobResult(b, ids[0])
	}
	first := result(repos[0])
	exe := filepath.Join(first["target"].(string), "release", "app"+exeExt)
	if said, err := exec.Command(exe).Output(); first["status"] != "pass" || err != nil || strings.TrimSpace(string(said)) != "one" || first["workspace"] != "app" {
		t.Fatalf("the nested workspace's first build: %v; %q %v", first, said, err)
	}
	second := result(repos[1])
	refused := false
	for _, s := range second["steps"].([]any) {
		step := s.(map[string]any)
		refused = refused || (step["name"] == "identity" && step["reason"] == "local-identity" && strings.Contains(fmt.Sprint(step["tail"]), "app@0.1.0 at crates/app"))
	}
	if second["status"] != "fail" || !refused {
		t.Fatalf("the second source of app 0.1.0 under the same root was not refused: %v", second["steps"])
	}
}

// L23: the judge that says whether a test has teeth made mistakes of its own. Run the real selfcheck program on a
// tiny copy of the tree with one named failure per rule: only a mutation whose own test fails for the stated reason is
// a catch; a setup failure, a wrong reason, a test that passes, a test that does not exist and a text that is not
// in the source are each named for what they are.
func TestL23TheJudgeCountsOnlyTheNamedFailureAsACatchAndNeverASetupFailure(t *testing.T) {
	srcDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp("", "gate-l23-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	mini := filepath.Join(root, "qualification-gate", "src")
	put := func(rel, text string) {
		full := filepath.Join(mini, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// the real judge, as it is in the tree under test
	files, _ := filepath.Glob(filepath.Join(srcDir, "selfcheck", "*.go"))
	for _, f := range files {
		if !strings.HasSuffix(f, "_test.go") {
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			put("selfcheck/"+filepath.Base(f), string(raw))
		}
	}
	raw, err := os.ReadFile(filepath.Join(srcDir, "internal", "sourcecheck", "check.go"))
	if err != nil {
		t.Fatal(err)
	}
	put("internal/sourcecheck/check.go", string(raw))
	put("go.mod", "module gate\n\ngo 1.21\n")
	put("main.go", "package main\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n\nfunc main() {}\n")
	put("main_test.go", "package main\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 {\n\t\tt.Fatalf(\"add: got %d\", Add(2, 3))\n\t}\n}\n")
	if err := os.MkdirAll(filepath.Join(root, "qualification-gate", "sample-app"), 0o755); err != nil {
		t.Fatal(err)
	}
	type change struct{ Old, New string }
	mutation := func(name, expect, test string, old, new string) map[string]any {
		return map[string]any{"name": name, "file": "main.go", "changes": []change{{old, new}}, "where": "unit", "tests": []string{test}, "expect": expect, "why": name}
	}
	const add, wrong = "\treturn a + b", "\treturn a - b"
	list := []map[string]any{
		mutation("bites", "add: got", "TestAdd", add, wrong),
		mutation("setup-breaks-the-build", "add: got", "TestAdd", add, "\treturn a +"),
		mutation("fails-for-another-reason", "words the test never says", "TestAdd", add, wrong),
		mutation("the-test-passes", "add: got", "TestAdd", add, "\treturn b + a"),
		mutation("no-such-test", "add: got", "TestNothing", add, wrong),
		mutation("text-not-in-the-source", "add: got", "TestAdd", "\treturn a * b", wrong),
	}
	encoded, _ := json.Marshal(list)
	put("selfcheck/mutations.json", string(encoded))
	judge := func(names ...string) (int, string) {
		c := exec.Command("go", append([]string{"run", "./selfcheck", "mutations"}, names...)...)
		c.Dir = mini
		c.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
		out, err := c.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("selfcheck did not run: %v\n%s", err, out)
		}
		return code, string(out)
	}
	// good control: the named failure is a catch and the judge is satisfied
	if code, out := judge("bites"); code != 0 || !strings.HasPrefix(strings.Join(strings.Fields(out), " "), "caught bites every fix") || !strings.Contains(out, "every fix and ruling is held by its test") {
		t.Fatalf("a mutation whose test fails for its stated reason: %d\n%s", code, out)
	}
	// defect arms: each is named for what it is, none is a catch, and the judge fails
	for name, want := range map[string]string{
		"setup-breaks-the-build":   "NO BUILD setup-breaks-the-build",
		"fails-for-another-reason": "NOT CAUGHT fails-for-another-reason|the test failed, but not with: words the test never says",
		"the-test-passes":          "NOT CAUGHT the-test-passes|its tests passed: TestAdd",
		"no-such-test":             "NOT CAUGHT no-such-test|no test is named: TestNothing",
		"text-not-in-the-source":   "NOT APPLIED text-not-in-the-source|the source moved; update mutations.json",
	} {
		code, out := judge(name)
		lines := strings.SplitN(out, "\n", 3)
		verdict, detail, _ := strings.Cut(want, "|")
		if code != 1 || strings.Join(strings.Fields(lines[0]), " ") != strings.SplitN(verdict, "|", 2)[0] || !strings.Contains(strings.TrimSpace(lines[1]), detail) || !strings.Contains(out, "1 mutation(s) not caught") {
			t.Fatalf("%s: the judge answered %d\n%s", name, code, out)
		}
	}
}

// ssotNativeACargoCalls reads what the stand-in cargo was asked, in a step's lanes only.
func ssotNativeACargoCalls(t *testing.T, dir string) (calls [][]string) {
	t.Helper()
	raw, _ := os.ReadFile(filepath.Join(dir, "argv.jsonl"))
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var call struct {
			Args []string `json:"args"`
			Lane string   `json:"lane"`
		}
		if json.Unmarshal([]byte(line), &call) == nil && (call.Lane == "b" || call.Lane == "build" || call.Lane == "test") {
			calls = append(calls, call.Args)
		}
	}
	return calls
}

// L22: the commands a step list names are the commands the gate starts, with the very arguments written, each once.
// The expected lists below are written out here, not read from any planner of the gate's.
func TestL22TheGateStartsExactlyTheCargoCommandsTheStepListNamesEachOnce(t *testing.T) {
	b := newBox(t)
	real, err := exec.LookPath("cargo")
	if err != nil {
		t.Fatalf("cargo is required: the stand-in forwards the gate's own questions to it: %v", err)
	}
	stubDir := filepath.Join(b.tmp, "stub-bin")
	_ = os.MkdirAll(stubDir, 0o755)
	build := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(stubDir, "cargo"+exeExt), filepath.Join("testdata", "ssot-native-a", "cargostub", "main.go"))
	build.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the stand-in cargo: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(stubDir, "real.txt"), []byte(real), 0o644); err != nil {
		t.Fatal(err)
	}
	b.env["PATH"] = stubDir + string(os.PathListSeparator) + b.env["PATH"]
	b.write("src.txt", "one\n")
	cfg := map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "main", "dir": ".", "reads": []string{"src.txt"},
			"b":     []string{"cargo clippy --workspace --all-targets --locked --release -- -D warnings", "cargo test --workspace --locked --release --no-run"},
			"build": []string{"cargo build --workspace --locked --release"},
			"tests": []string{"cargo test --workspace --locked --release --lib --bins --tests"}}},
	}
	b.writeConfig(cfg)
	b.commit("the step list")
	b.startServices()
	want := [][]string{
		{"clippy", "--workspace", "--all-targets", "--locked", "--release", "--", "-D", "warnings"},
		{"test", "--workspace", "--locked", "--release", "--no-run"},
		{"build", "--workspace", "--locked", "--release"},
		{"test", "--workspace", "--locked", "--release", "--lib", "--bins", "--tests"},
	}
	_, reply := b.runJSON("build")
	if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the first request: %d %v", code, results)
	}
	if got := ssotNativeACargoCalls(t, stubDir); !reflect.DeepEqual(got, want) {
		t.Fatalf("the cargo commands the gate started:\n got %q\nwant %q", got, want)
	}
	if code, again := b.runJSON("build"); code != 0 || again["status"] != "pass" || len(again["jobs"].([]any)) != 0 || len(ssotNativeACargoCalls(t, stubDir)) != len(want) {
		t.Fatalf("the same request again: %d %v; commands %d", code, again, len(ssotNativeACargoCalls(t, stubDir)))
	}
	b.write("src.txt", "two\n")
	b.commit("an edit")
	_, reply = b.runJSON("build")
	if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("after an edit: %d %v", code, results)
	}
	if got := ssotNativeACargoCalls(t, stubDir); !reflect.DeepEqual(got, append(append([][]string{}, want...), want...)) {
		t.Fatalf("after an edit each command must have been started once more, and no other:\n got %q", got)
	}
	// defect arm: a command that picks its own toolchain is refused whole, naming it, and nothing is started
	cfg["workspaces"].([]map[string]any)[0]["b"] = []string{"cargo +nightly build --release"}
	b.writeConfig(cfg)
	b.commit("a command that picks its toolchain")
	code, refused := b.runJSON("b")
	problems, _ := refused["problems"].([]any)
	if code != 2 || refused["status"] != "bad-config" || len(problems) != 1 ||
		problems[0] != `workspace "main": a step must not pick its own toolchain: "cargo +nightly build --release"` || len(ssotNativeACargoCalls(t, stubDir)) != 2*len(want) {
		t.Fatalf("a command that picks its toolchain: %d %v; commands %d", code, refused, len(ssotNativeACargoCalls(t, stubDir)))
	}
}
