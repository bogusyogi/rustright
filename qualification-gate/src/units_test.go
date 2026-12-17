package main

// Unit tests. These are simple-gate 0.4.0's unit tests, written again in Go,
// plus tests for the rules this gate changed. The tests that drive the real
// program are in ../acceptance.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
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

func TestJobsAreEightyPercentOfTheCores(t *testing.T) {
	var got []int
	for _, cores := range []int{1, 2, 4, 8, 10, 16, 32} {
		got = append(got, jobsFor(0.8, cores))
	}
	if want := []int{1, 1, 3, 6, 8, 12, 25}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func problemsOf(t *testing.T, text string) []string {
	t.Helper()
	_, err := parseConfig(text, configFile)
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
		`[{"id": "w", "b": ["cargo clippy --release"], "build": ["cargo build --release"]}]}`, configFile)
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

func TestTheBudgetIsAShareOfTheCoresAndNothingIsMeasured(t *testing.T) {
	t.Setenv("GATE_CORE_SHARE", "")
	var got []int
	for _, cores := range []int{1, 2, 8, 16, 32} {
		got = append(got, jobsFor(0.8, cores))
	}
	if want := []int{1, 1, 6, 12, 25}; !reflect.DeepEqual(got, want) {
		t.Fatalf("budget: got %v, want %v", got, want)
	}
	// 80% is for the Dell and the Mac; in the cloud every core is the gate's
	for _, c := range []struct {
		set   string
		cloud bool
		want  float64
	}{{"1", false, 0.8}, {"", false, 0.8}, {"1", true, 1}, {"", true, 1}, {"0.5", true, 0.5}, {"0.5", false, 0.5}, {"NaN", false, 0.8}} {
		t.Setenv("GATE_CORE_SHARE", c.set)
		if got := coreShareOn(c.cloud); got != c.want {
			t.Fatalf("GATE_CORE_SHARE=%q, cloud %v: a share of %v, want %v", c.set, c.cloud, got, c.want)
		}
	}
	t.Setenv("GATE_CORE_SHARE", "")
	budget := cargoBudget()
	if budget["jobs"] != budget["budget"] {
		t.Fatalf("the one build that runs is offered the whole budget: %v", budget)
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
	t   *testing.T
	dir string
}

func newRepo(t *testing.T) *testRepo {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed here")
	}
	r := &testRepo{t, filepath.Join(t.TempDir(), "repo")}
	_ = os.MkdirAll(r.dir, 0o755)
	r.git("init", "-q")
	r.git("config", "user.email", "t@example.com")
	r.git("config", "user.name", "test")
	r.git("config", "core.autocrlf", "false")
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

// A hosted cache restores the copy's files with their contents and their times to the second, as tar keeps them,
// but on a new machine: new inodes, new change times, no nanoseconds. git's index then takes every file as changed,
// and read-tree --reset would rewrite each one with a new time, so Cargo would build again what the cache holds.
func TestACopyRestoredFromAHostedCacheKeepsItsFilesAndTheirTimes(t *testing.T) {
	r := newRepo(t)
	r.write("src/main.rs", "fn main() {}\n")
	r.write("Cargo.toml", "[package]\nname = \"x\"\n")
	sha := r.commit()
	tmp := t.TempDir()
	dest, index := filepath.Join(tmp, "copy"), filepath.Join(tmp, "copy.index")
	if _, _, err := syncCopy(r.dir, sha, dest, index, nil); err != nil {
		t.Fatal(err)
	}
	// The cache is restored later, as new files: another inode and change time, the same content.
	time.Sleep(1100 * time.Millisecond)
	restored := map[string]time.Time{}
	for _, rel := range []string{"src/main.rs", "Cargo.toml"} {
		path := filepath.Join(dest, filepath.FromSlash(rel))
		st, _ := os.Stat(path)
		raw, _ := os.ReadFile(path)
		if err := os.WriteFile(path+".new", raw, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
		restored[rel] = st.ModTime().Truncate(time.Second)
		_ = os.Chtimes(path, restored[rel], restored[rel])
	}
	// The copy's index comes back the same way, its time to the second: no later than its files', so git
	// takes every entry as racily clean and read-tree would rewrite each file.
	raw, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(index)
	if err := os.WriteFile(index, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(index, restored["src/main.rs"], restored["src/main.rs"])
	// The repository is checked out afresh on the new machine, at the same path.
	moved := r.dir + ".old"
	if err := os.Rename(r.dir, moved); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "clone", "-q", "--no-hardlinks", moved, r.dir).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	// git's own stat checks, as a hosted runner has them, whatever this machine's global settings say.
	r.git("config", "core.checkStat", "default")
	r.git("config", "core.trustctime", "true")
	rewritten, known, err := syncCopy(r.dir, sha, dest, index, nil)
	if err != nil || !known || len(rewritten) != 0 {
		t.Fatalf("a restored copy of the same commit had files rewritten: %v %v %v", rewritten, known, err)
	}
	for rel, want := range restored {
		if st, _ := os.Stat(filepath.Join(dest, filepath.FromSlash(rel))); !st.ModTime().Equal(want) {
			t.Fatalf("%s was rewritten: its time moved from %v to %v", rel, want, st.ModTime())
		}
	}
}

func TestOnlyChangedFilesAreRewrittenAndTheRepoIsUntouched(t *testing.T) {
	r := newRepo(t)
	r.write("a/keep.txt", "keep\n")
	r.write("a/change.txt", "v1\n")
	first := r.commit()
	r.write("a/change.txt", "v2\n")
	r.write("a/new.txt", "new\n")
	second := r.commit()
	r.git("config", "core.autocrlf", "true")
	tmp := t.TempDir()
	dest, index := filepath.Join(tmp, "copy"), filepath.Join(tmp, "copy.index")
	sync := func(sha string) ([]string, bool) {
		rewritten, known, err := syncCopy(r.dir, sha, dest, index, nil)
		if err != nil {
			t.Fatal(err)
		}
		return rewritten, known
	}
	if _, known := sync(first); known {
		t.Fatal("a copy filled afresh should not claim to know what it rewrote")
	}
	keep := filepath.Join(dest, "a", "keep.txt")
	stamp := func() time.Time { st, _ := os.Stat(keep); return st.ModTime() }
	before := stamp()
	time.Sleep(50 * time.Millisecond)
	rewritten, known := sync(second)
	if !known || !reflect.DeepEqual(rewritten, []string{"a/change.txt", "a/new.txt"}) {
		t.Fatalf("rewritten: %v %v", rewritten, known)
	}
	if !stamp().Equal(before) {
		t.Fatal("an unchanged file was rewritten")
	}
	if readText(filepath.Join(dest, "a", "change.txt")) != "v2\n" || !exists(filepath.Join(dest, "a", "new.txt")) {
		t.Fatal("the copy is not at the second commit")
	}
	// A file whose time moved and whose content did not is not changed; one rewritten with other content,
	// or whose mode changed (Unix), is.
	later := time.Now().Add(time.Hour)
	_ = os.Chtimes(keep, later, later)
	if differs, _ := copyDiffers(r.dir, second, dest, index, true); len(differs) != 0 {
		t.Fatalf("a file only touched was taken as changed: %v", differs)
	}
	_ = os.Chtimes(keep, before, before)
	_, _ = copyDiffers(r.dir, second, dest, index, true) // the index learns the time back
	if runtime.GOOS != "windows" {
		_ = os.Chmod(keep, 0o755)
		if differs, _ := copyDiffers(r.dir, second, dest, index, true); !reflect.DeepEqual(differs, []string{"a/keep.txt"}) {
			t.Fatalf("a file made executable was not taken as changed: %v", differs)
		}
		_ = os.Chmod(keep, 0o644)
	}
	_ = os.WriteFile(filepath.Join(dest, "a", "change.txt"), []byte("tampered\n"), 0o644)
	if differs, _ := copyDiffers(r.dir, second, dest, index, true); !reflect.DeepEqual(differs, []string{"a/change.txt"}) {
		t.Fatalf("differs: %v", differs)
	}
	restoreFiles(r.dir, dest, index, []string{"a/change.txt"})
	if readText(filepath.Join(dest, "a", "change.txt")) != "v2\n" {
		t.Fatal("the tampered file was not put back")
	}
	_ = os.WriteFile(filepath.Join(dest, "a", "change.txt"), []byte("tampered\n"), 0o644)
	sync(first)
	if readText(filepath.Join(dest, "a", "change.txt")) != "v1\n" || exists(filepath.Join(dest, "a", "new.txt")) {
		t.Fatal("the copy is not back at the first commit")
	}
	if !stamp().Equal(before) {
		t.Fatal("an unchanged file was rewritten on the way back")
	}
	if head, _ := headOf(r.dir); head != second {
		t.Fatal("the repository's HEAD moved")
	}
	if changes, _ := dirty(r.dir); len(changes) != 0 {
		t.Fatalf("the repository was touched: %v", changes)
	}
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

func TestCoreShareRejectsNonFiniteAndCapsAtEightyPercent(t *testing.T) {
	for _, raw := range []string{"NaN", "Inf", "+Inf", "-Inf", "not-a-number"} {
		t.Setenv("GATE_CORE_SHARE", raw)
		if got := coreShareOn(false); got != 0.8 {
			t.Errorf("local GATE_CORE_SHARE=%q: got %v, want 0.8", raw, got)
		}
		if got := coreShareOn(true); got != 1.0 {
			t.Errorf("cloud GATE_CORE_SHARE=%q: got %v, want 1.0", raw, got)
		}
	}
	t.Setenv("GATE_CORE_SHARE", "1.0")
	if got := coreShareOn(false); got > 0.8 {
		t.Errorf("local GATE_CORE_SHARE=1.0 exceeded 0.8: %v", got)
	}
	if got := coreShareOn(true); got != 1.0 {
		t.Errorf("cloud GATE_CORE_SHARE=1.0: got %v, want 1.0", got)
	}
	t.Setenv("GATE_CORE_SHARE", "0.5")
	if got := coreShareOn(true); got != 0.5 {
		t.Errorf("cloud GATE_CORE_SHARE=0.5: got %v, want 0.5", got)
	}
}

func TestPatternsMatchAsTheStepListSays(t *testing.T) {
	for _, c := range []struct {
		path, pattern string
		want          bool
	}{
		{"src/a.rs", "*.rs", true}, {"src/deep/a.rs", "*.rs", true}, {"src/a.rs.bak", "*.rs", false},
		{"src/deep/a.rs", "src/*.rs", true}, {"other/a.rs", "src/*.rs", false},
		{"a.ts", "*.[jt]s", true}, {"a.cs", "*.[jt]s", false}, {"a.cs", "*.[!jt]s", true},
		{"Cargo.toml", "Cargo.toml", true}, {"x/Cargo.toml", "Cargo.toml", true}, {"a+b.rs", "a+b.rs", true},
	} {
		if got := matchesAny(c.path, []string{c.pattern}); got != c.want {
			t.Errorf("%s ~ %s: got %v", c.path, c.pattern, got)
		}
	}
}

func TestPerFileRecordKeepsSeveralVersions(t *testing.T) {
	rec := &fileRecord{Passed: map[string][]string{}}
	rec.add("a.rs", "v1")
	rec.add("a.rs", "v2")
	rec.add("a.rs", "v2")
	if !rec.has("a.rs", "v1") || !rec.has("a.rs", "v2") || len(rec.Passed["a.rs"]) != 2 {
		t.Fatalf("got %v", rec.Passed)
	}
	if rec.has("b.rs", "v1") {
		t.Fatal("a pass for one path answered for another")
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
	if runtime.GOOS == "windows" {
		t.Skip("counted through a shell script that stands in for git")
	}
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	script := fmt.Sprintf("#!/bin/sh\necho >> '%s'\nexec '%s' \"$@\"\n", calls, real)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	planned, err := planChecks(r.dir, sha, cfg)
	if err != nil || len(planned) != 400 {
		t.Fatalf("plan: %d items, %v", len(planned), err)
	}
	log, _ := os.ReadFile(calls)
	if used := strings.Count(string(log), "\n"); used > 25 {
		t.Fatalf("planning 400 checks started %d git processes; it should be one for the whole checks and one per distinct folder listed", used)
	}
}

// The step list is the commit's own gate.json, and nothing on the machine overrides it. Every list is held to the
// gate's standard check: one that names none is given the row, and one that gives it a command or scope is refused.
func TestTheStandardCheckIsARowOfEveryStepList(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	resolve := func(body string) (*Config, string, error) {
		r.write(configFile, body)
		return resolveConfig(r.dir, r.commit())
	}
	cfg, source, err := resolve(`{"checks": [{"id": "custom", "cmd": "check-custom"}]}`)
	if err != nil || source != "commit: "+configFile || len(cfg.Checks) != 2 || !cfg.Checks[0].Standard || cfg.Checks[0].ID != "standard" || cfg.Checks[0].Cmd != "" {
		t.Fatalf("a list with no standard check was not given the row: %+v, %v", cfg, err)
	}
	if cfg, _, err = resolve(`{"checks": [{"id": "custom", "cmd": "check-custom"}, ` + standardCheck + `]}`); err != nil || len(cfg.Checks) != 2 || !cfg.Checks[1].Standard {
		t.Fatalf("a list that names the standard check: %+v, %v", cfg, err)
	}
	if cfg, _, err = resolve(`{"checks": [{"id": "standard", "cmd": "echo ok"}]}`); err != nil || len(cfg.Checks) != 2 || cfg.Checks[0].ID != "gate-standard" || !cfg.Checks[0].Standard {
		t.Fatalf("a check of the app's own named standard: %+v, %v", cfg, err)
	}
	for name, body := range map[string]string{
		"its own cmd":    `{"checks": [{"id": "standard", "standard": true, "cmd": "true"}]}`,
		"its own scope":  `{"checks": [{"id": "standard", "standard": true, "reads": ["docs"]}]}`,
		"its own folder": `{"checks": [{"id": "standard", "standard": true, "dir": "app"}]}`,
		"two rows":       `{"checks": [{"id": "standard", "standard": true}, {"id": "again", "standard": true}]}`,
	} {
		if _, _, err := resolve(body); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The workflow `--to ci` starts is the one the commit's gate.json names, and only a plain file name is taken.
func TestTheCIWorkflowIsNamedByTheCommitsStepList(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	named := func(ci string) (string, string, error) {
		r.write(configFile, `{"checks": [`+standardCheck+`, {"id": "a", "cmd": "true"}]`+ci+`}`)
		return dispatchWorkflow(r.dir, r.commit())
	}
	if _, _, err := named(""); err == nil || !strings.Contains(err.Error(), "names no CI workflow") {
		t.Fatalf("a list that names no workflow: %v", err)
	}
	if wf, ref, err := named(`, "ci": {"workflow": "release-qualify.yaml"}`); err != nil || wf != "release-qualify.yaml" || ref != "main" {
		t.Fatalf("a named workflow: %q on %q, %v", wf, ref, err)
	}
	if _, ref, err := named(`, "ci": {"workflow": "ci.yml", "ref": "qualification/claude"}`); err != nil || ref != "qualification/claude" {
		t.Fatalf("a named ref: %q, %v", ref, err)
	}
	for _, bad := range []string{"ci.yml; rm -rf /", "../evil.yml", "ci.sh", "ci.yml && echo x"} {
		if wf, _, err := named(`, "ci": {"workflow": "` + bad + `"}`); err == nil {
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
	cfg, err := parseConfig(text, configFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Checks) != 1 || cfg.Checks[0].Cmd != "echo here" || len(cfg.Workspaces) != 1 || len(cfg.Workspaces[0].B) != 1 {
		t.Fatalf("what is for %s was kept on %s: %+v", other, here, cfg)
	}
	for _, systems := range []string{`[]`, `["beos"]`, `"windows"`} {
		if _, err := parseConfig(`{"checks": [{"id": "a", "cmd": "echo"}, {"id": "c", "cmd": "echo", "systems": `+systems+`}]}`, configFile); err == nil {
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

// A runner started by a test that broke the gate on purpose must not run the
// tests again.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "_runner" {
		os.Exit(3)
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

// The gate's copy is the whole commit whatever the developer's own checkout
// is set to (sparse), and git in the copy answers as in a real clone: tags
// are there, and a sync to the same commit leaves the git files alone, since
// build scripts watch them.
func TestTheCopyIsTheWholeCommitWithItsTagsAndItsGitFilesStayPut(t *testing.T) {
	r := newRepo(t)
	r.write("a/one.txt", "one\n")
	r.write("b/two.txt", "two\n")
	sha := r.commit()
	r.git("tag", "-a", "v1.2.3", "-m", "release")
	r.git("config", "core.sparseCheckout", "true")
	_ = os.WriteFile(filepath.Join(r.dir, ".git", "info", "sparse-checkout"), []byte("/a/\n"), 0o644)
	tmp := t.TempDir()
	dest, index := filepath.Join(tmp, "copy"), filepath.Join(tmp, "copy.index")
	if _, _, err := syncCopy(r.dir, sha, dest, index, nil); err != nil {
		t.Fatal(err)
	}
	if !isFile(filepath.Join(dest, "b", "two.txt")) {
		t.Fatal("the developer's sparse checkout made the gate's copy sparse too")
	}
	if out, err := git(dest, "describe", "--tags"); err != nil || strings.TrimSpace(out) != "v1.2.3" {
		t.Fatalf("git describe in the copy: %q %v", out, err)
	}
	head := filepath.Join(dest, ".git", "HEAD")
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(head, old, old)
	if _, _, err := syncCopy(r.dir, sha, dest, index, nil); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(head); err != nil || !st.ModTime().Equal(old) {
		t.Fatal("the same commit again rewrote the copy's HEAD")
	}
}

// Files the commit does not have, ignored ones included, do not survive a
// move to another commit, except what setup declared it leaves: setup's own
// marks decide whether that is reused. The same commit again keeps them.
func TestAMoveToAnotherCommitTakesAwayWhatTheCommitDoesNotHave(t *testing.T) {
	r := newRepo(t)
	r.write(".gitignore", "*.log\n")
	r.write("ws/src/lib.rs", "one\n")
	first := r.commit()
	r.write("ws/src/lib.rs", "two\n")
	second := r.commit()
	tmp := t.TempDir()
	dest, index := filepath.Join(tmp, "copy"), filepath.Join(tmp, "copy.index")
	keep := []string{"ws/vendor"}
	sync := func(sha string) {
		if _, _, err := syncCopy(r.dir, sha, dest, index, keep); err != nil {
			t.Fatal(err)
		}
	}
	sync(first)
	for _, rel := range []string{"ws/src/generated.rs", "ws/build.log", "ws/vendor/dep.rs", "stray/nested/x"} {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(dest, rel)), 0o755)
		_ = os.WriteFile(filepath.Join(dest, rel), []byte("x"), 0o644)
	}
	sync(first)
	if !isFile(filepath.Join(dest, "ws", "src", "generated.rs")) {
		t.Fatal("the same commit again removed a file")
	}
	sync(second)
	for _, rel := range []string{"ws/src/generated.rs", "ws/build.log", "stray"} {
		if exists(filepath.Join(dest, rel)) {
			t.Fatalf("%s survived the move to another commit", rel)
		}
	}
	if !isFile(filepath.Join(dest, "ws", "vendor", "dep.rs")) || readText(filepath.Join(dest, "ws", "src", "lib.rs")) != "two\n" {
		t.Fatal("the move took away what setup left, or the commit's own file")
	}
	if copyIdentity(second, dest) != "" {
		t.Fatal(copyIdentity(second, dest))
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

// The audit of 11 December, R5: "cloud" (every core) was Linux, or GITHUB_ACTIONS set. A self-hosted runner on the
// Dell or the Mac sets that too, and WSL on the Dell is Linux. Every core is for a GitHub-hosted runner, or Linux
// that is not WSL; anything else keeps the 80%.
func TestEveryCoreIsOnlyForAHostedRunnerOrLinuxThatIsNotWSL(t *testing.T) {
	saved := osRelease
	defer func() { osRelease = saved }()
	dir := t.TempDir()
	plain, wsl := filepath.Join(dir, "plain"), filepath.Join(dir, "wsl")
	_ = os.WriteFile(plain, []byte("6.8.0-1017-azure\n"), 0o644)
	_ = os.WriteFile(wsl, []byte("5.15.167.4-microsoft-standard-WSL2\n"), 0o644)
	for _, c := range []struct {
		actions, runner, release string
		want                     bool
	}{
		{"true", "github-hosted", plain, true},
		{"true", "self-hosted", plain, false},
		{"true", "", plain, false},
		{"", "", plain, runtime.GOOS == "linux"},
		{"", "", wsl, false},
	} {
		t.Setenv("GITHUB_ACTIONS", c.actions)
		t.Setenv("RUNNER_ENVIRONMENT", c.runner)
		osRelease = c.release
		if got := cloud(); got != c.want {
			t.Errorf("GITHUB_ACTIONS=%q RUNNER_ENVIRONMENT=%q on %s: every core %v, want %v", c.actions, c.runner, filepath.Base(c.release), got, c.want)
		}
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
	if err := os.Symlink(real, link); err != nil {
		t.Skip("no symbolic links here: ", err)
	}
	want, _ := filepath.EvalSymlinks(real)
	if got := realPath(filepath.Join(link, "debug", "deps")); got != filepath.Join(want, "debug", "deps") {
		t.Fatalf("a folder not made yet under a link: %s", got)
	}
}

// O5, 11 December: a per-file check's batches ran one after another in one slot. They run at once, each in a slot.
func TestAPerFileChecksBatchesRunAtOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the batch command is a POSIX shell's")
	}
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	if budgetNow() < 2 {
		t.Skip("a budget of one runs one batch at a time")
	}
	src := t.TempDir()
	var todo []string
	for n := 0; n < 250; n++ { // three batches of at most a hundred
		todo = append(todo, fmt.Sprintf("f%03d", n))
	}
	cmd := `touch r.$$; sleep 0.5; ls r.* | wc -l > c.$$; rm r.$$; true`
	item := &planItem{check: &Check{ID: "per-file", Cmd: cmd, TimeoutS: 60}, mode: "files", todo: todo}
	if got := runCheck(src, item, t.TempDir(), stepEnv(nil), now()+stepTimeoutS); got.code != 0 {
		t.Fatalf("the check: %+v", got)
	}
	counts, _ := filepath.Glob(filepath.Join(src, "c.*"))
	most := 0
	for _, c := range counts {
		n, _ := strconv.Atoi(strings.TrimSpace(readText(c)))
		most = max(most, n)
	}
	if len(counts) != 3 || most < 2 {
		t.Fatalf("%d batches, at most %d at once", len(counts), most)
	}
}
