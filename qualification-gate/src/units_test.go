package main

// Unit tests. These are simple-gate 0.4.0's unit tests, written again in Go,
// plus tests for the rules this gate changed. The tests that drive the real
// program are in ../acceptance.

import (
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestTheKeyHasNoGateVersionHostOrTimeInIt(t *testing.T) {
	inputs := [][2]string{{"src", "abc"}, {"Cargo.lock", "def"}}
	first := cacheKey("build", "ws", "cargo build", inputs, nil)
	old := version
	version = "99.0"
	again := cacheKey("build", "ws", "cargo build", [][2]string{inputs[1], inputs[0]}, nil)
	version = old
	if first != again {
		t.Fatal("the key moved with the gate's version or the order of the inputs")
	}
	for name, other := range map[string]string{
		"command": cacheKey("build", "ws", "cargo build -q", inputs, nil),
		"input":   cacheKey("build", "ws", "cargo build", [][2]string{{"src", "abd"}, {"Cargo.lock", "def"}}, nil),
		"class":   cacheKey("b", "ws", "cargo build", inputs, nil),
	} {
		if other == first {
			t.Fatalf("a changed %s did not change the key", name)
		}
	}
}

func problemsOf(t *testing.T, text string) []string {
	t.Helper()
	_, err := parseConfig(text, "plan.json")
	bad, ok := err.(*ConfigError)
	if !ok {
		t.Fatalf("expected a ConfigError, got %v", err)
	}
	return bad.Problems
}

func TestConfigReportsEveryProblem(t *testing.T) {
	problems := problemsOf(t, `{"checks": [
		{"id": "a", "cmd": "x", "reads": ["/etc"]},
		{"id": "a", "cmd": "y", "dir": "../up"},
		{"cmd": "no id"}],
		"workspaces": [{"id": "w", "b": [{"nocmd": 1}], "timeout_s": -1}]}`)
	if len(problems) != 7 {
		t.Fatalf("got %d problems, want 7: %v", len(problems), problems)
	}
}

func TestConfigDefaults(t *testing.T) {
	cfg, err := parseConfig(`{"checks": [{"id": "a", "cmd": " x "}], "workspaces": `+
		`[{"id": "w", "b": ["cargo clippy --release"], "build": ["cargo build --release"]}]}`, "plan.json")
	if err != nil {
		t.Fatal(err)
	}
	want := Check{ID: "a", Cmd: "x", Dir: ".", Reads: []string{"."}, Files: nil, TimeoutS: 600}
	if !reflect.DeepEqual(cfg.Checks[0], want) {
		t.Fatalf("got %+v", cfg.Checks[0])
	}
	if got := cfg.Workspaces[0].Build; !reflect.DeepEqual(got, []Step{{Cmd: "cargo build --release", Outputs: []string{}}}) {
		t.Fatalf("got %+v", got)
	}
	if cfg.digest() == "" || cfg.digest() != cfg.digest() {
		t.Fatal("the step list's id is not stable")
	}
}

func TestClassAAndClassBAreNotOptional(t *testing.T) {
	for text, needle := range map[string]string{
		`{"checks": [], "workspaces": []}`:                                                             "Class A is not optional",
		`{"workspaces": [{"id": "w", "b": ["x"]}]}`:                                                    "Class A is not optional",
		`{"checks": [{"id": "a", "cmd": "x"}], "workspaces": [{"id": "w", "build": ["cargo build"]}]}`: "Class B is not optional",
	} {
		if joined := strings.Join(problemsOf(t, text), "; "); !strings.Contains(joined, needle) {
			t.Fatalf("%s: %q not in %q", text, needle, joined)
		}
	}
}

func writeLog(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "step.log")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func cratesOf(found []M) []string {
	var out []string
	for _, item := range found {
		out = append(out, item["crate"].(string))
	}
	return out
}

func TestAFailureReportLeavesOutCargoBookkeeping(t *testing.T) {
	text := logTail(writeLog(t,
		"       Fresh libc v0.2.1\n"+
			"       Dirty app v0.1.0 (/x): the file changed\n"+
			"   Compiling app v0.1.0 (/x)\n"+
			"     Running `rustc --crate-name app --edition=2021 src/main.rs`\n"+
			"error[E0308]: mismatched types\n"+
			" --> src/main.rs:2:5\n"+
			"  process didn't exit successfully: `rustc --crate-name app x`\n"))
	want := []string{"   Compiling app v0.1.0 (/x)", "error[E0308]: mismatched types", " --> src/main.rs:2:5"}
	if !reflect.DeepEqual(splitLines(text), want) {
		t.Fatalf("got %q", text)
	}
}

// -- tests that need git --------------------------------------------------------

type testRepo struct {
	t     *testing.T
	dir   string
	edits [][2]string // replacements made in the resolved step list before the standard reads it
}

func newRepo(t *testing.T) *testRepo {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed here")
	}
	r := &testRepo{t: t, dir: filepath.Join(t.TempDir(), "repo")}
	_ = os.MkdirAll(r.dir, 0o755)
	r.git("init", "-q")
	config, err := os.OpenFile(filepath.Join(r.dir, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0) // not three more git processes: slow on Windows
	if err != nil {
		t.Fatal(err)
	}
	defer config.Close()
	if _, err := config.WriteString("[user]\n\temail = t@example.com\n\tname = test\n[core]\n\tautocrlf = false\n"); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *testRepo) git(args ...string) string {
	r.t.Helper()
	out, err := git(r.dir, args...)
	if err != nil {
		r.t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(out)
}

func (r *testRepo) write(rel, text string) {
	path := filepath.Join(r.dir, filepath.FromSlash(rel))
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *testRepo) commit() string {
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "change")
	return r.git("rev-parse", "HEAD")
}

func TestRepoKeyIsStableAcrossPathAliases(t *testing.T) {
	r := newRepo(t)
	r.write("data.txt", "original\n")
	r.commit()
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(r.dir, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	want, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := repoKey(link)
	if err != nil || got != want {
		t.Fatalf("aliased repository key = %q, err = %v, want %q", got, err, want)
	}
}

func TestIdsComeFromGitAndAMissingPathIsAbsent(t *testing.T) {
	r := newRepo(t)
	r.write("a/f.txt", "x\n")
	sha := r.commit()
	pairs, err := objectIDs(r.dir, sha, []string{"a", "./a/f.txt", "nope", "."})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, pair := range pairs {
		ids[pair[0]] = pair[1]
	}
	tree, _ := treeOf(r.dir, sha)
	if ids["nope"] != "absent" || ids["."] != tree || len(ids["a"]) != 40 || !strings.HasPrefix(ids["a/f.txt"], "100644:") || len(ids["a/f.txt"]) != 47 {
		t.Fatalf("ids: %v", ids)
	}
}

// -- the rules this gate changed ---------------------------------------------------

func TestStepsGetAScrubbedEnvironment(t *testing.T) {
	t.Setenv("RUSTFLAGS", "--cfg shell")
	t.Setenv("MAKEFLAGS", "-j99")
	t.Setenv("GIT_DIR", "/nowhere")
	t.Setenv("GATE_TRIPWIRE", "abc")
	t.Setenv("CARGO_TARGET_DIR", "/nowhere/target")
	t.Setenv("GATE_TEST_OTHER", "not declared")
	t.Setenv("CARGO_PROFILE_RELEASE_OPT_LEVEL", "1")
	t.Setenv("CC", "some-compiler")
	env := stepEnv(nil)
	// Nothing of the caller's shell reaches a step but the machine's own variables.
	for _, name := range []string{"RUSTFLAGS", "MAKEFLAGS", "GIT_DIR", "GATE_TRIPWIRE", "CARGO_TARGET_DIR", "GATE_TEST_OTHER", "CARGO_PROFILE_RELEASE_OPT_LEVEL", "CC"} {
		if _, has := env[name]; has {
			t.Errorf("%s was passed on", name)
		}
	}
	if env["PATH"] == "" && env["Path"] == "" {
		t.Error("PATH was dropped")
	}
	if env = stepEnv([]string{"gate_test_other"}); env["GATE_TEST_OTHER"] != "not declared" {
		t.Error("a declared variable was dropped")
	}
	env = stepEnv([]string{"RUSTFLAGS", "GATE_TRIPWIRE", "CARGO_TARGET_DIR"})
	if env["RUSTFLAGS"] != "--cfg shell" {
		t.Error("a declared variable was dropped")
	}
	if _, has := env["GATE_TRIPWIRE"]; has {
		t.Error("declaring GATE_TRIPWIRE passed it on; the gate's own variables are never inherited")
	}
	if _, has := env["CARGO_TARGET_DIR"]; has {
		t.Error("declaring CARGO_TARGET_DIR passed it on")
	}
}

// SSOT L25: every compile run started 545 separate git processes to read
// file ids, three minutes on a busy machine. Planning Class A here asks git
// a fixed number of questions, however many checks the step list has.
func TestPlanningDoesNotStartAGitProcessPerCheck(t *testing.T) {
	r := newRepo(t)
	t.Setenv("GATE_HOME", t.TempDir())
	cfg := &Config{}
	for i := 0; i < 200; i++ {
		dir := "d" + string(rune('a'+i%20))
		r.write(dir+"/f.txt", "x\n")
		cfg.Checks = append(cfg.Checks, Check{ID: "whole" + dir + string(rune('a'+i/20)), Cmd: "true", Dir: ".", Reads: []string{dir}, TimeoutS: 60})
		cfg.Checks = append(cfg.Checks, Check{ID: "each" + dir + string(rune('a'+i/20)), Cmd: "true", Dir: ".", Reads: []string{dir}, Files: []string{"*.txt"}, TimeoutS: 60})
	}
	sha := r.commit()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("FINDER_SETUP_GIT_TRACE", calls)
	t.Setenv("FINDER_SETUP_GIT_REAL", real)
	t.Setenv("FINDER_SETUP_GIT_COUNT_ALL", "1")
	saved := gitProgram
	gitProgram = func() string { return self }
	t.Cleanup(func() { gitProgram = saved })
	planned, err := planChecks(r.dir, sha, cfg, nil, false)
	if err != nil || len(planned) != 400 {
		t.Fatalf("plan: %d items, %v", len(planned), err)
	}
	log, _ := os.ReadFile(calls)
	if used := strings.Count(string(log), "planning Git invocation"); used < 1 || used > 25 {
		t.Fatalf("planning 400 checks started %d git processes; it should be one for the whole checks and one per distinct folder listed", used)
	}
}

// The step list is the commit's own .gate.toml and native manifests, and nothing on the machine overrides it. Every
// list is held to the gate's standard check: the gate writes the row itself, and a plan that gives it a command or
// scope, or a second row, is refused.
func TestTheStandardCheckIsARowOfEveryStepList(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	resolve := func(body string) (*Config, string, error) {
		r.write(".gate.toml", body)
		return resolveConfig(r.dir, r.commit())
	}
	cfg, source, err := resolve("[[check]]\nid = \"custom\"\ncmd = \"check-custom\"\n")
	if err != nil || source != "commit: .gate.toml" || len(cfg.Checks) != 2 || !cfg.Checks[0].Standard || cfg.Checks[0].ID != "standard" || cfg.Checks[0].Cmd != "" {
		t.Fatalf("a list with no standard check was not given the row: %+v, %v", cfg, err)
	}
	if _, _, err = resolve("[[check]]\nid = \"standard\"\ncmd = \"echo ok\"\n"); err == nil {
		t.Fatal("a check of the app's own named standard was accepted")
	}
	for name, body := range map[string]string{
		"its own cmd":    `{"checks": [{"id": "standard", "standard": true, "cmd": "true"}]}`,
		"its own scope":  `{"checks": [{"id": "standard", "standard": true, "reads": ["docs"]}]}`,
		"its own folder": `{"checks": [{"id": "standard", "standard": true, "dir": "app"}]}`,
		"two rows":       `{"checks": [{"id": "standard", "standard": true}, {"id": "again", "standard": true}]}`,
	} {
		if _, err := parseConfig(body, "plan.json"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if cfg, err := parseConfig(`{"checks": [{"id": "custom", "cmd": "check-custom"}, `+standardCheck+`]}`, "plan.json"); err != nil || len(cfg.Checks) != 2 || !cfg.Checks[1].Standard {
		t.Fatalf("a list that names the standard check: %+v, %v", cfg, err)
	}
}

// gate.json is retired: a commit that holds one is refused, with or without a .gate.toml beside it.
func TestACommittedGateJSONIsRefused(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write("gate.json", `{"checks": [`+standardCheck+`, {"id": "a", "cmd": "true"}]}`)
	for _, toml := range []string{"", "[[check]]\nid = \"a\"\ncmd = \"true\"\n"} {
		if toml != "" {
			r.write(".gate.toml", toml)
		}
		sha := r.commit()
		if _, _, err := resolveConfig(r.dir, sha); err == nil || !strings.Contains(err.Error(), "gate.json is retired; move overrides to .gate.toml") {
			t.Fatalf("resolveConfig with a gate.json (.gate.toml %q): %v", toml, err)
		}
		if _, err := standardCommit(r.dir, sha); err == nil || !strings.Contains(err.Error(), "gate.json is retired") {
			t.Fatalf("standardCommit with a gate.json: %v", err)
		}
	}
}

func dispatchWorkflow(repo, sha string) (string, string, error) {
	cfg, _, err := resolveConfig(repo, sha)
	if err != nil {
		return "", "", err
	}
	run := &stageRun{repo: repo, sha: sha, cfg: cfg}
	if cfg.CI == nil {
		return "", "", fmt.Errorf("%s", run.ciStartable())
	}
	return cfg.CI.Workflow, run.dispatchRef(), nil
}

// The workflow `--to ci` starts is the one the commit's .gate.toml names, and only a plain file name is taken.
func TestTheCIWorkflowIsNamedByTheCommitsStepList(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	named := func(ci string) (string, string, error) {
		r.write(".gate.toml", "[[check]]\nid = \"a\"\ncmd = \"true\"\n"+ci)
		return dispatchWorkflow(r.dir, r.commit())
	}
	if _, _, err := named(""); err == nil || !strings.Contains(err.Error(), "names no CI workflow") {
		t.Fatalf("a list that names no workflow: %v", err)
	}
	if wf, ref, err := named("[ci]\nworkflow = \"release-qualify.yaml\"\n"); err != nil || wf != "release-qualify.yaml" || ref != "main" {
		t.Fatalf("a named workflow: %q on %q, %v", wf, ref, err)
	}
	if _, ref, err := named("[ci]\nworkflow = \"ci.yml\"\nref = \"qualification/claude\"\n"); err != nil || ref != "qualification/claude" {
		t.Fatalf("a named ref: %q, %v", ref, err)
	}
	for _, bad := range []string{"ci.yml; rm -rf /", "../evil.yml", "ci.sh", "ci.yml && echo x"} {
		if wf, _, err := named("[ci]\nworkflow = \"" + bad + "\"\n"); err == nil {
			t.Errorf("invalid workflow %q was accepted as %q", bad, wf)
		}
	}
}

// orthic #31, 9 December 2026: a step list had no way to say "Windows only"
// or "Mac only", so apps left their native code out of the gate. A check, a
// workspace or a step may now name its systems, and is left out elsewhere.
func TestAStepListLeavesOutWhatIsForAnotherSystem(t *testing.T) {
	here, other := strings.Replace(runtime.GOOS, "darwin", "macos", 1), "windows"
	if here == "windows" {
		other = "linux"
	}
	text := fmt.Sprintf(`{"checks": [{"id": "c", "cmd": "echo here", "systems": [%q, "linux"]}, {"id": "c", "cmd": "echo there", "systems": [%q]}],
		"workspaces": [{"id": "w", "b": ["echo b", {"cmd": "echo native", "systems": [%q]}]},
			{"id": "native", "systems": [%q], "b": ["echo b"]}]}`, here, other, other, other)
	cfg, err := parseConfig(text, "plan.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Checks) != 1 || cfg.Checks[0].Cmd != "echo here" || len(cfg.Workspaces) != 1 || len(cfg.Workspaces[0].B) != 1 {
		t.Fatalf("what is for %s was kept on %s: %+v", other, here, cfg)
	}
	for _, systems := range []string{`[]`, `["beos"]`, `"windows"`} {
		if _, err := parseConfig(`{"checks": [{"id": "a", "cmd": "echo"}, {"id": "c", "cmd": "echo", "systems": `+systems+`}]}`, "plan.json"); err == nil {
			t.Errorf("'systems': %s was taken", systems)
		}
	}
}

// (Owner-key signing removed per Rev 5 Section 5 / G10.)

func TestAFileSomeoneIsReadingIsStillRemoved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(path) // on Windows the file cannot be removed while this is open
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		reader.Close()
	}()
	if !remove(path) || exists(path) {
		t.Fatal("a file that was open for a moment was not removed")
	}
	// A file that is not there is not waited for: most removals are of those.
	started := time.Now()
	if remove(path) {
		t.Fatal("removing a missing file was reported as done")
	}
	if took := time.Since(started); took > 200*time.Millisecond {
		t.Fatalf("removing a missing file took %v", took)
	}
}

// Keep the old handle live so the writer must have delete sharing on Windows.
func TestStateReaderAllowsRenameAndReopensTheNewFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := writeJSON(path, M{"id": "old"}); err != nil {
		t.Fatal(err)
	}
	reader, err := openStateFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatalf("a state reader blocked rename: %v", err)
	}
	if err := writeJSON(path, M{"id": "new"}); err != nil {
		t.Fatal(err)
	}
	if got := readJSON(path); str(got, "id") != "new" {
		t.Fatalf("read stale state after rename: %v", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if got := readJSON(path); got != nil || time.Since(started) > 200*time.Millisecond {
		t.Fatalf("deleted state returned %v after %v", got, time.Since(started))
	}
}

// Found on Windows runners: for an instant while a file is replaced, Windows
// refuses to open it. A job whose runner was rewriting its state file was
// read as a job that does not exist, and gate wait gave up on it.
func TestAFileBeingReplacedIsStillRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := writeJSON(path, M{"n": 0}); err != nil {
		t.Fatal(err)
	}
	stop := time.Now().Add(time.Second)
	replaced := make(chan int)
	go func() { // stands for the runner, which is another process
		n := 0
		for ; time.Now().Before(stop); n++ {
			_ = os.WriteFile(path+".next", encodeJSON(M{"n": n}), 0o644)
			for os.Rename(path+".next", path) != nil && time.Now().Before(stop) {
				time.Sleep(time.Millisecond)
			}
		}
		replaced <- n
	}()
	for reads := 1; time.Now().Before(stop); reads++ {
		if readJSON(path) == nil {
			t.Fatalf("read %d found nothing in a file that was only being replaced", reads)
		}
	}
	if n := <-replaced; n < 10 {
		t.Fatalf("the file was replaced only %d times: this proved nothing", n)
	}
	// A file that is not there is not waited for.
	started := time.Now()
	if readJSON(path+".absent") != nil || time.Since(started) > 200*time.Millisecond {
		t.Fatalf("a missing file was read, or waited for (%v)", time.Since(started))
	}
}

// slowTool puts a program of this name first in PATH that does nothing for as long as SLOW_TOOL says.
func slowTool(t *testing.T, name string) {
	t.Helper()
	bin := t.TempDir()
	raw, err := os.ReadFile(os.Args[0])
	if err == nil {
		err = os.WriteFile(filepath.Join(bin, name+exeSuffix), raw, 0o755)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A runner started by a test that broke the gate on purpose must not run the
// tests again.
func TestMain(m *testing.M) {
	// Windows fixture executables launch their sibling command script. This
	// keeps native process lookup and exit status intact for Gate's probes.
	if runtime.GOOS == "windows" {
		if self, err := os.Executable(); err == nil {
			if script := self + ".gate-test-tool.cmd"; isFile(script) {
				cmd := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), append([]string{"/d", "/c", "call", script}, os.Args[1:]...)...)
				quiet(cmd)
				cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
				if err := cmd.Run(); err != nil {
					if exit, ok := err.(*exec.ExitError); ok {
						os.Exit(exit.ExitCode())
					}
					fmt.Fprintln(os.Stderr, err)
					os.Exit(127)
				}
				os.Exit(0)
			}
		}
	}
	if trace := os.Getenv("FINDER_SETUP_GIT_TRACE"); trace != "" && len(os.Args) > 3 && os.Args[1] == "-C" {
		if os.Getenv("FINDER_SETUP_GIT_COUNT_ALL") != "" {
			appendLine(trace, "planning Git invocation")
		}
		if slices.Equal(os.Args[3:], []string{"ls-files", "-o", "--directory", "-z"}) {
			appendLine(trace, "setup fallback inventory")
			if fail := os.Getenv("FINDER_SETUP_GIT_FAIL_CALL"); fail != "" && strconv.Itoa(strings.Count(readText(trace), "setup fallback inventory")) == fail {
				fmt.Fprintln(os.Stderr, "synthetic inventory read failure")
				os.Exit(19)
			}
		}
		cmd := fixtureCommand(os.Getenv("FINDER_SETUP_GIT_REAL"), os.Args[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if trace := os.Getenv("FINDER_TAG_QUERY_FAULT"); trace != "" && len(os.Args) >= 5 && os.Args[3] == "for-each-ref" && os.Args[len(os.Args)-1] == "refs/tags" {
		if err := os.WriteFile(trace, []byte("tag query started"), 0o644); err != nil {
			os.Exit(2)
		}
		fmt.Fprintln(os.Stderr, "synthetic ref read failure")
		os.Exit(23)
	}
	if fixture := os.Getenv("FINDER_INDEX_MEMO_FIXTURE"); fixture != "" && len(os.Args) > 4 && os.Args[1] == "-C" {
		switch {
		case os.Args[3] == "rev-parse" && os.Args[4] == "--absolute-git-dir":
			fmt.Println(fixture)
		case os.Args[3] == "rev-parse":
			fmt.Println("fixture-tree")
		case os.Args[3] == "ls-files":
			fmt.Print(either(readText(filepath.Join(fixture, "index")) == "B", "h", "H") + " fixture.input\x00")
		case slices.Contains(os.Args[3:], "status"):
			fmt.Print("# branch.oid fixture-commit\x00")
		default:
			os.Exit(2)
		}
		os.Exit(0)
	}
	if trace := os.Getenv("FINDER_PNPM_CWD_TRACE"); trace != "" && len(os.Args) == 2 && os.Args[1] == "fetch" {
		cwd, err := os.Getwd()
		if err != nil {
			os.Exit(2)
		}
		f, err := os.OpenFile(trace, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			os.Exit(2)
		}
		_, _ = fmt.Fprintf(f, "%s\t%s\n", strings.TrimSpace(readText("pnpm-lock.yaml")), cwd)
		_ = f.Close()
		os.Exit(0)
	}
	if trace := os.Getenv("FINDER_LOCK_RESULT_TRACE"); trace != "" && len(os.Args) > 1 && (os.Args[1] == "generate-lockfile" || os.Args[1] == "update") {
		f, err := os.OpenFile(trace, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			os.Exit(2)
		}
		_, _ = fmt.Fprintln(f, os.Args[1])
		_ = f.Close()
		if path := os.Getenv("FINDER_LOCK_OUTPUT"); path != "" {
			if err := os.WriteFile(path, []byte("synthetic regular lock"), 0o644); err != nil {
				os.Exit(2)
			}
		}
		os.Exit(0)
	}
	if fixture := os.Getenv("FINDER_STAGED_NATIVE"); fixture != "" && len(os.Args) > 1 && (os.Args[1] == "env" || os.Args[1] == "version") {
		os.Exit(stagedNativeGo(fixture))
	}
	if fixture := os.Getenv("FINDER_CI_CANCEL_MOCK"); fixture != "" && len(os.Args) > 1 && os.Args[1] == "api" {
		cancelDispatchMock(fixture)
		os.Exit(0)
	}
	if len(os.Args) > 1 && os.Args[1] == "_runner" {
		os.Exit(3)
	}
	if real := os.Getenv("FINDER_FETCH_POSTCHECK_GIT"); real != "" && len(os.Args) > 3 {
		if trace := os.Getenv("FINDER_FETCH_PRECHECK_TRACE"); trace != "" {
			phase := os.Getenv("FINDER_FETCH_PRECHECK_PHASE")
			matches := slices.Contains(os.Args[3:], "--porcelain=v2")
			switch phase {
			case "repository discovery":
				matches = slices.Contains(os.Args[3:], "--show-toplevel")
			case "explicit pin":
				matches = slices.Contains(os.Args[3:], "--verify") && strings.HasSuffix(os.Args[len(os.Args)-1], "^{commit}")
			case "plan blobs":
				matches = os.Args[3] == "cat-file" && slices.Contains(os.Args[4:], "--batch")
			}
			if matches && !exists(trace) {
				if err := os.WriteFile(trace, []byte(either(phase == "", "initial manifest scan", phase)), 0o644); err != nil {
					os.Exit(2)
				}
				if delay, err := time.ParseDuration(os.Getenv("FINDER_FETCH_PRECHECK_DELAY")); err == nil {
					time.Sleep(delay)
				}
			}
		} else if slices.Contains(os.Args[3:], "status") {
			if err := os.WriteFile(os.Getenv("FINDER_FETCH_POSTCHECK_TRACE"), []byte("post-check started"), 0o644); err != nil {
				os.Exit(2)
			}
			time.Sleep(8 * time.Second)
		}
		c := fixtureCommand(real, os.Args[1:]...)
		c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := c.Run(); err != nil {
			if status, ok := err.(*exec.ExitError); ok {
				os.Exit(status.ExitCode())
			}
			os.Exit(2)
		}
		os.Exit(0)
	}
	if trace := os.Getenv("FINDER_GO_LAZY_TRACE"); trace != "" && len(os.Args) == 3 && os.Args[1] == "env" {
		label, out := "native version", "go1.26.4"
		switch os.Args[2] {
		case "GOVERSION":
			if filepath.Base(filepath.Dir(os.Args[0])) == "bin" {
				label, out = "candidate version", "go1.27.5"
			}
		case "GOMODCACHE":
			label, out = "effective root", os.Getenv("FINDER_GO_LAZY_EFFECTIVE")
			if os.Getenv("GOMODCACHE") == "" {
				label, out = "default root", os.Getenv("FINDER_GO_LAZY_DEFAULT")
			}
		default:
			os.Exit(2)
		}
		f, err := os.OpenFile(trace, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			os.Exit(2)
		}
		fmt.Fprintln(f, label)
		f.Close()
		fmt.Println(out)
		os.Exit(0)
	}
	if trace := os.Getenv("FINDER_GO_CONTEXT_TRACE"); trace != "" && len(os.Args) > 1 &&
		(os.Args[1] == "env" || os.Args[1] == "version") {
		f, err := os.OpenFile(trace, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			os.Exit(2)
		}
		fmt.Fprintln(f, strings.Join(os.Args[1:], " "))
		f.Close()
		if delay, err := time.ParseDuration(os.Getenv("SLOW_TOOL")); err == nil {
			time.Sleep(delay)
		}
		if os.Args[1] == "env" {
			fmt.Println("go1.27.5")
		} else {
			fmt.Println("go version go1.27.5")
		}
		os.Exit(0)
	}
	if trace := os.Getenv("FINDER_GIT_COPY_TRACE"); trace != "" && len(os.Args) > 3 && os.Args[3] == "ls-tree" {
		if err := os.WriteFile(trace, []byte("copy started"), 0o644); err != nil {
			os.Exit(2)
		}
		time.Sleep(8 * time.Second)
		fmt.Print("pnpm-lock.yaml\x00")
		os.Exit(0)
	}
	if os.Getenv("FINDER_GIT_COPY_TRACE") != "" && len(os.Args) > 3 && os.Args[3] == "show" {
		fmt.Print("lockfileVersion: '9.0'\n")
		os.Exit(0)
	}
	if trace := os.Getenv("FINDER_GIT_TRACE"); trace != "" && len(os.Args) == 6 && os.Args[3] == "cat-file" {
		f, err := os.OpenFile(trace, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			os.Exit(2)
		}
		_, _ = fmt.Fprintln(f, os.Args[5])
		_ = f.Close()
		if problem := os.Getenv("FINDER_GIT_LOOKUP_ERROR"); problem != "" {
			fmt.Fprintln(os.Stderr, problem)
			os.Exit(128)
		}
		if os.Args[5] == "HEAD:child/leaf/pnpm-lock.yaml" {
			time.Sleep(8 * time.Second)
		}
		os.Exit(1)
	}
	if took, err := time.ParseDuration(os.Getenv("SLOW_TOOL")); err == nil { // the Cargo or Go of a test of time: it takes this long and finds nothing wrong
		time.Sleep(took)
		os.Exit(0)
	}
	if os.Getenv("RUNNER_ENVIRONMENT") != "github-hosted" || os.Getenv("GITHUB_REPOSITORY") != "bogusyogi/rustright" {
		fmt.Fprintln(os.Stderr, "Gate unit tests require hosted CI. Use gate remote")
		os.Exit(2)
	}
	// These tests may themselves run as a step of a gate (the gate builds itself through the gate): a compile a
	// test has refused on purpose is not a refusal in that step, and its lease and lane are not these tests'.
	for _, name := range []string{"GATE_REFUSAL_WITNESS", "GATE_TRIPWIRE", "GATE_LANE", "GATE_TOKENS", "GATE_JOBS", "GATE_TARGET_DIR"} {
		_ = os.Unsetenv(name)
	}
	os.Exit(m.Run())
}

// The same on every system: one read that fails for a reason other than
// "not there" is not an absent file.
func TestOneFailedReadIsNotAMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := writeJSON(path, M{"id": "j"}); err != nil {
		t.Fatal(err)
	}
	release := holdUnreadable(t, path) // for a moment, as another process holding it would
	go func() { time.Sleep(150 * time.Millisecond); release() }()
	if got := readJSON(path); str(got, "id") != "j" {
		t.Fatalf("one failed read made the file look absent: %v", got)
	}
}

// 6 December 2026, found on Windows by the killed-runner test failing once in
// five runs. A job's id starts with the time it was made, and the broker takes
// the queue in the order of the ids. The clock there stands still for up to
// some milliseconds, so the two jobs of one request got the same time and
// their order was left to the random end of the id: the broker could start
// the second before the first.
func TestIdsSortInTheOrderTheyWereMade(t *testing.T) {
	last := ""
	for n := 0; n < 20000; n++ {
		id := newID()
		if id[:20] <= last {
			t.Fatalf("id %d does not sort after the one made before it: %s then %s", n, last, id[:20])
		}
		last = id[:20]
	}
	// The same with a clock that has not moved, or has stepped back, since the last id.
	stood := time.Now().Add(time.Hour).UnixNano()
	lastStamp.Store(stood)
	defer lastStamp.Store(0)
	if first, second := newID()[:20], newID()[:20]; first <= last || second <= first || lastStamp.Load() != stood+2 {
		t.Fatalf("ids made while the clock stood still do not sort in order: %s, %s", first, second)
	}
}

// A step that signs runs without a shell, so its command must mean the same
// words to the gate as it would to a reader.
func TestASigningCommandIsPlainWords(t *testing.T) {
	for cmd, want := range map[string][]string{
		`/s/sign a b`:                  {"/s/sign", "a", "b"},
		`py "C:\Program Files\s.py" x`: {"py", `C:\Program Files\s.py`, "x"},
		`"/a b/sign"`:                  {"/a b/sign"},
		`sign a; evil`:                 nil,
		`sign $(evil)`:                 nil,
		`sign a"b c"`:                  nil,
		`sign "a`:                      nil,
		`sign a | tee x`:               nil,
		`   `:                          nil,
	} {
		if got := words(cmd); strings.Join(got, "\x00") != strings.Join(want, "\x00") || (got == nil) != (want == nil) {
			t.Errorf("words(%q) = %q, want %q", cmd, got, want)
		}
	}
}

// A submodule is not part of the commit's own files: the copy would hold an
// empty folder. Reads that take one in are refused with the reason.
func TestReadsThatTakeInASubmoduleAreRefused(t *testing.T) {
	r := newRepo(t)
	r.write("lib/a.rs", "a\n")
	r.write("other/b.rs", "b\n")
	sha := r.commit()
	r.git("update-index", "--add", "--cacheinfo", "160000,"+sha+",lib/vendored")
	r.git("commit", "-q", "-m", "a submodule")
	sha = r.git("rev-parse", "HEAD")
	for _, reads := range [][]string{{"lib"}, {"."}, {"lib/vendored"}} {
		if _, err := objectIDs(r.dir, sha, reads); err == nil || !strings.Contains(err.Error(), "lib/vendored is a submodule") {
			t.Fatalf("%v: %v", reads, err)
		}
	}
	if _, err := objectIDs(r.dir, sha, []string{"other", "lib/a.rs"}); err != nil {
		t.Fatal(err)
	}
}

// A stored output that lost its executable bit is not what was stored.
func TestAStoredOutputThatLostItsModeIsNotReused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no executable bit on Windows")
	}
	t.Setenv("GATE_HOME", t.TempDir())
	target := t.TempDir()
	_ = os.WriteFile(filepath.Join(target, "app"), []byte("binary"), 0o755)
	step := planStep{Key: "0123456789abcdef", Outputs: []string{"app"}}
	if problem := copyOutputs(target, step); problem != "" || !outputsStored(step.Key, step.Outputs) {
		t.Fatalf("not stored: %q", problem)
	}
	_ = os.Chmod(p("artifacts", step.Key, "app"), 0o644)
	if outputsStored(step.Key, step.Outputs) {
		t.Fatal("an output that can no longer be run is reused")
	}
}

// Links in a stored output stay links, to the same place (a macOS framework
// is made of them), and a changed link is not what was stored.
func TestLinksInAStoredOutputStayLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need privileges on Windows")
	}
	t.Setenv("GATE_HOME", t.TempDir())
	target := t.TempDir()
	fw := filepath.Join(target, "App.framework")
	_ = os.MkdirAll(filepath.Join(fw, "Versions", "A"), 0o755)
	_ = os.WriteFile(filepath.Join(fw, "Versions", "A", "App"), []byte("binary"), 0o755)
	_ = os.Symlink("A", filepath.Join(fw, "Versions", "Current"))
	_ = os.Symlink("Versions/Current/App", filepath.Join(fw, "App"))
	step := planStep{Key: "fedcba9876543210", Outputs: []string{"App.framework"}}
	if problem := copyOutputs(target, step); problem != "" || !outputsStored(step.Key, step.Outputs) {
		t.Fatalf("not stored: %q", problem)
	}
	stored := p("artifacts", step.Key, "App.framework")
	if link, err := os.Readlink(filepath.Join(stored, "App")); err != nil || link != "Versions/Current/App" {
		t.Fatalf("the link was not stored as a link: %q %v", link, err)
	}
	_ = os.Remove(filepath.Join(stored, "Versions", "Current"))
	_ = os.Symlink("B", filepath.Join(stored, "Versions", "Current"))
	if outputsStored(step.Key, step.Outputs) {
		t.Fatal("a changed link is reused")
	}
}

// G2: a workspace's setup outputs may be above its folder, never outside the repository; no other step's may.
func TestASetupOutputMayBeAboveItsFolderButNotOutsideTheRepository(t *testing.T) {
	list := func(out string) string {
		return `{"checks":[{"id":"c","cmd":"true","reads":["app"]}],"workspaces":[{"id":"w","dir":"app/src-tauri","reads":["app"],` +
			`"setup":[{"cmd":"true","reads":["app"],"outputs":["` + out + `"]}],"b":["true"]}]}`
	}
	if _, err := parseConfig(list("../dist"), "gate.json"); err != nil {
		t.Fatalf("an output above the folder was refused: %v", err)
	}
	for _, out := range []string{"../../../dist", "/tmp/dist", "C:/dist"} {
		if _, err := parseConfig(list(out), "gate.json"); err == nil {
			t.Errorf("%s was taken as a setup output", out)
		}
	}
	if _, err := parseConfig(`{"setup":[{"cmd":"true","reads":["x"],"outputs":["../x"]}],"checks":[{"id":"c","cmd":"true","reads":["x"]}],"workspaces":[{"id":"w","dir":".","reads":["x"],"b":["true"]}]}`, "gate.json"); err == nil {
		t.Error("the repository's own setup took an output above its root")
	}
}

// CI, 11 December: a folder not made yet under a linked folder (macOS's /var) resolves through the link.
func TestARealPathNotMadeYetResolvesThroughTheFoldersAboveIt(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if runtime.GOOS == "windows" { // a Claude profile's .cargo there is a junction, and one shared folder was taken for two (HeardRight, 22 December 2026)
		if out, err := fixtureCommand("cmd", "/c", "mklink", "/J", link, real).CombinedOutput(); err != nil {
			t.Fatalf("making a junction: %v %s", err, out)
		}
	} else if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	want := realPath(real)
	if got := realPath(link); got != want {
		t.Fatalf("a linked folder keeps a name of its own: %s, want %s", got, want)
	}
	if got, err := rustupLocation([]string{"RUSTUP_HOME=" + link}); err != nil || got != want {
		t.Fatalf("a linked rustup folder: %s %v, want %s", got, err, want)
	}
	if got := realPath(filepath.Join(link, "debug", "deps")); got != filepath.Join(want, "debug", "deps") {
		t.Fatalf("a folder not made yet under a link: %s", got)
	}
}

// Capacity is 80% of the cores, rounded down and never below one; a hosted Linux runner gives every core.
func TestCapacityIsEightyPercentOfTheCoresAndEveryCoreWhenHosted(t *testing.T) {
	for cores, want := range map[int]int{1: 1, 2: 1, 4: 3, 8: 6, 10: 8, 12: 9, 16: 12} {
		if got := jobsFor(cores, false); got != want {
			t.Errorf("%d cores: %d jobs, want %d", cores, got, want)
		}
		if got := jobsFor(cores, true); got != cores {
			t.Errorf("%d cores on a hosted runner: %d jobs, want every core", cores, got)
		}
	}
}

// A test's builds come right after the run that tests, in the order they were started, whatever joined the line meanwhile.
func TestATestsBuildsKeepTheirRunsPlace(t *testing.T) {
	parent := time.Now().Add(-time.Hour)
	ns := strconv.FormatInt(parent.UnixNano(), 10)
	first, second, app := arrival(time.Now(), ns), arrival(time.Now().Add(time.Second), ns), parent.Add(time.Minute)
	if !first.After(parent) || !second.After(first) || !second.Before(app) {
		t.Errorf("parent %v, first %v, second %v, an app a minute later %v", parent, first, second, app)
	}
	for _, bad := range []string{"", "x", "1", strconv.FormatInt(time.Now().Add(time.Hour).UnixNano(), 10)} { // no place is given to a made-up time
		if now := time.Now(); !arrival(now, bad).Equal(now) {
			t.Errorf("%q moved a run in the line", bad)
		}
	}
}

// HeardRight on the Dell, 23 December 2026: 16 crates took over the 3600 s one request may work, and the crate that was never started
// was reported as "a fault of the machine".
func TestAWorkspaceTheRequestsTimeDidNotReachIsNoFaultOfTheMachine(t *testing.T) {
	late := M{"status": "fail", "steps": []M{{"name": "b:1", "status": "not-run", "reason": "over-deadline"}}}
	if got := outcomeOf(late); got != "over-limit" {
		t.Errorf("a workspace whose steps the request's time did not reach: %s, want over-limit", got)
	}
	if got := outcomeOf(M{"status": "fail", "steps": []M{{"name": "b:1", "status": "not-run"}}}); got != "infrastructure" {
		t.Errorf("a failure with no failed step and no limit: %s, want infrastructure", got)
	}
}

// A setup command that fails is a fault of the code it prepares; one that could not fetch, or did not get to run, is the machine's.
func TestAFailedSetupIsNamedForWhatFailed(t *testing.T) {
	if got := outcomeOf(M{"status": "fail", "steps": []M{{"name": "lane", "status": "fail", "reason": "lock-fault: a lock's file cannot be opened"}}}); got != "infrastructure" {
		t.Errorf("a lock that cannot be opened: %s", got)
	}
	for want, steps := range map[string][]M{
		"code-failure": {{"cmd": "pnpm run prepare", "exit": 1, "tail": "error TS2305: no exported member"}},
		"infrastructure": {{"cmd": "pnpm install", "exit": 1, "tail": "request failed, reason: getaddrinfo ENOTFOUND registry.npmjs.org"},
			{"cmd": "pnpm install", "exit": 1, "tail": "", "timed_out": true}, {"cmd": "pnpm install", "reason": "over-deadline"},
			{"exit": 1, "tail": "another setup of this folder did not end"}},
	} {
		for _, step := range steps {
			step["name"], step["status"] = "setup:1", "fail"
			if got := outcomeOf(M{"status": "fail", "steps": []M{step}}); got != want {
				t.Errorf("%v: %s, want %s", step, got, want)
			}
		}
	}
}

// The app build names the machine's triple; the gate reads the same one from rustc for its own steps (23 December 2026:
// two layouts in the build folder, the dependencies compiled once for each).
func TestHostTripleIsRustcsHost(t *testing.T) {
	said := "0:rustc 1.100.1 (abc 2026-11-01)\nbinary: rustc\nhost: aarch64-apple-darwin\nrelease: 1.100.1\nsha256:00"
	if got := hostTriple([]string{"1.100.1", said, "0:cargo 1.100.1"}); got != "aarch64-apple-darwin" {
		t.Errorf("host = %q", got)
	}
	for _, none := range [][]string{nil, {"1.100.1"}, {"1.100.1", "error:could not run", ""}} {
		if got := hostTriple(none); got != "" {
			t.Errorf("hostTriple(%v) = %q, want nothing", none, got)
		}
	}
}

// RightKit on 23 December 2026: its Go workspace ax reads ["ax"], release-package reads its own folder, HeardRight's crates read
// files inside tauri-app-next. A package's lint and type checks are asked only of a workspace that reads that package.
func TestAPackagesLintIsAskedOnlyOfAWorkspaceThatReadsIt(t *testing.T) {
	ax := Workspace{ID: "ax-go", Dir: "ax", Reads: []string{"ax"}}
	axGo := Workspace{ID: "ax-go", Dir: "ax", Kind: "go", Reads: []string{"ax"}} // a Go workspace that reads its own folder alone
	release := Workspace{ID: "release-package", Dir: "packages/release", Reads: []string{"package.json", "packages/ci", "packages/release", "pnpm-lock.yaml"}}
	crate := Workspace{ID: "heardright_core", Dir: "tauri-app-next", Reads: []string{"rust-toolchain.toml", "tauri-app-next/Cargo.toml", "tauri-app-next/heardright_core"}}
	for _, c := range []struct {
		ws   Workspace
		dir  string
		want bool
	}{{ax, "packages/agent-ui-web", false}, {ax, "packages/release", false}, {release, "packages/release", true}, {release, "packages/ci", true},
		{release, "packages/config", false}, {crate, "tauri-app-next", true}, {ax, ".", true}, {axGo, ".", false}, {crate, ".", true}} {
		if got := c.ws.touches(c.dir); got != c.want {
			t.Errorf("%s and %s: %v", c.ws.ID, c.dir, got)
		}
	}
	for id, want := range map[string]bool{"types-packages-config": true, "lint-tauri-app-next": true, "lint-rightkit": true, "fmt-ax": false} {
		if got := (&Check{ID: id, Lint: true}).ofOnePackage(); got != want {
			t.Errorf("%s: %v", id, got)
		}
	}
	cfg := &Config{Workspaces: []Workspace{ax, release}, Checks: []Check{
		{ID: "types-packages-config", Lint: true, Dir: "packages/config", Cmd: "x"}, {ID: "types-packages-release", Lint: true, Dir: "packages/release", Cmd: "x"}}}
	asked := func(named []string) (ids []string) {
		for i := range cfg.Checks {
			c := &cfg.Checks[i]
			if !(named != nil && c.ofOnePackage() && !cfg.asksPackage(c, named)) {
				ids = append(ids, c.ID)
			}
		}
		return ids
	}
	if got := asked([]string{"ax-go"}); len(got) != 0 {
		t.Errorf("ax was asked %v", got)
	}
	if got := asked([]string{"release-package"}); !slices.Equal(got, []string{"types-packages-release"}) {
		t.Errorf("release-package was asked %v", got)
	}
	if got := asked(nil); len(got) != 2 {
		t.Errorf("with no names: %v", got)
	}
}

// L337: every crate of a Cargo workspace at the repository's root has that root as its folder, so each of RightKit's 300 crates was asked the lint and
// types of all 21 web packages, and refused for an error in any. A package that nobody reads is still asked: else its lint never ran.
func TestACrateIsAskedOnlyTheLintsOfThePackagesItReads(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	r := newRepo(t)
	for _, name := range []string{"package.json", "packages/ui/package.json", "packages/alone/package.json", "crates/logs/src/lib.rs", "src-tauri/src/main.rs"} {
		r.write(name, "{}\n")
	}
	sha := r.commit()
	lint := func(id, dir string) Check { return Check{ID: id, Lint: true, Dir: dir, Cmd: "x", Reads: []string{"."}} }
	cfg := &Config{repo: r.dir, sha: sha, probeOnly: true, Checks: []Check{lint("lint-root", ""), lint("lint-packages-ui", "packages/ui"), lint("lint-rightkit", "packages/ui"), lint("types-packages-alone", "packages/alone")},
		Workspaces: []Workspace{{ID: "logs", Dir: ".", Reads: []string{"Cargo.toml", "crates/logs"}}, {ID: "shell", Dir: ".", Reads: []string{"package.json", "src-tauri"}},
			{ID: "ui", Dir: "packages/ui", Kind: "node", Reads: []string{"packages/ui"}}}}
	for id, want := range map[string]string{"logs": "lint-rightkit types-packages-alone", "shell": "lint-root lint-rightkit types-packages-alone", "ui": "lint-packages-ui lint-rightkit"} {
		planned, err := planChecks(r.dir, sha, cfg, []string{id}, true)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, item := range planned {
			got = append(got, item.check.ID)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s was asked %v, want %s", id, got, want)
		}
	}
	// What each is installed from: the lockfiles at or above it, and none beside it.
	for _, at := range []string{".", "packages/ui", "packages/alone"} {
		cfg.LintSetup = append(cfg.LintSetup, Step{Cmd: at, Reads: []string{path.Join(at, "package.json"), path.Join(at, "pnpm-lock.yaml")}})
	}
	for i, want := range []string{".", ". packages/ui"} {
		steps, _ := cfg.setupOfChecks(true, []*Check{&cfg.Checks[i]})
		var got []string
		for _, step := range steps {
			got = append(got, step.Cmd)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s is installed from %v, want %s", cfg.Checks[i].ID, got, want)
		}
	}
}

// Two programs that print at the same time mix their lines (RightKit's logs, 23 December 2026): the numbers still find the one that quit.
func TestARustTestProgramThatQuitIsNamed(t *testing.T) {
	const one, two = "     Running unittests src/lib.rs (a)\nrunning 6 tests\ntest a ... running 1 test\n", "     Running tests/b.rs (b)\nrunning 59 tests\ntest c ... ok\n"
	const results = "test result: ok. 1 passed; 0 failed; 0 ignored; 0 measured; 5 filtered out\ntest result: ok. 4 passed; 0 failed; 2 ignored; 0 measured; 0 filtered out\n"
	if said := quitTests(one + results); said != "" {
		t.Errorf("programs that all gave a result: %s", said)
	}
	if said := quitTests(one + two + results); !strings.HasPrefix(said, "Running tests/b.rs (b): 59 tests") {
		t.Errorf("the program that quit: %q", said)
	}
	// a program Gate starts itself, and a test in it that starts the program again and ends that on purpose (rightkit-crash)
	const own, child, end = "$ /x/crash-1f\nrunning 5 tests\n", "running 1 test\n", "test result: ok. 5 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out\n"
	if said := quitTests(own + child + end); said != "" {
		t.Errorf("a child that a test ended: %s", said)
	}
	if said := quitTests(own + child); !strings.HasPrefix(said, "/x/crash-1f: 5 tests") {
		t.Errorf("the program that quit, by its path: %q", said)
	}
}

// A compile of tests lets everyone go first, and not for ever.
func TestACompileOfTestsWaitsNoLongerThanItsLimit(t *testing.T) {
	was := testsWaitAtMost
	defer func() { testsWaitAtMost = was }()
	testsWaitAtMost = 300 * time.Millisecond
	path := filepath.Join(t.TempDir(), "lane.lock")
	later := &OsLock{path: filepath.Join(path+".queue", fmt.Sprintf("%020d-1", time.Now().UnixNano()))} // a build that came after this run and before its tests
	if !later.acquire() {
		t.Fatal("no ticket")
	}
	defer later.release()
	time.Sleep(2 * time.Millisecond)
	tests := &OsLock{path: path, last: true}
	try, leave := tests.inTurn("the lane")
	defer leave()
	if try() {
		t.Fatal("a compile of tests went before a build that waits")
	}
	time.Sleep(350 * time.Millisecond)
	if !try() {
		t.Error("a compile of tests still waits after its limit")
	}
	tests.release()
}

// `gate ci` and a build of one Go workspace share its outputs folder; two workspaces do not.
func TestAGoWorkspaceIsBuiltByOneRunAtATime(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	a, b := &Workspace{ID: "a", Kind: "go"}, &Workspace{ID: "b", Kind: "go"}
	r := &stageRun{rkey: "k"}
	free, err := r.lockBuilds([]*Workspace{a, {ID: "rust", Kind: "cargo"}})
	if err != nil {
		t.Fatal(err)
	}
	other, err := r.lockBuilds([]*Workspace{b})
	if err != nil {
		t.Fatal(err)
	}
	other()
	second := make(chan bool)
	go func() {
		if again, err := r.lockBuilds([]*Workspace{a}); err == nil {
			again()
		}
		close(second)
	}()
	select {
	case <-second:
		t.Error("two runs built one Go workspace at once")
	case <-time.After(300 * time.Millisecond):
	}
	free()
	<-second
}

func TestTruthy(t *testing.T) {
	for _, v := range []any{nil, false, "", 0.0, 0} {
		if truthy(v) {
			t.Errorf("%#v is no yes", v)
		}
	}
	for _, v := range []any{true, "x", 0.5, -1, M{}, []any{}, []string{"a"}, int64(0)} {
		if !truthy(v) {
			t.Errorf("%#v is no no", v)
		}
	}
}
