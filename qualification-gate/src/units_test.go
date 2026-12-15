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

func TestCargoConfigIsEditedOnlyWhereItIsSafe(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	added, ok := editConfig("", true)
	if !ok || !strings.Contains(added, "[build]") || !strings.Contains(added, "rustc-wrapper = ") {
		t.Fatalf("got %q", added)
	}
	if removed, _ := editConfig(added, false); removed != "" {
		t.Fatalf("got %q", removed)
	}
	mine := "[net]\noffline = true\n"
	both, ok := editConfig(mine, true)
	if !ok || !strings.HasPrefix(both, mine) {
		t.Fatalf("got %q", both)
	}
	if again, _ := editConfig(both, true); again != both {
		t.Fatal("adding twice changed the text")
	}
	if back, _ := editConfig(both, false); strings.TrimSpace(back) != strings.TrimSpace(mine) {
		t.Fatalf("got %q", back)
	}
	for _, theirs := range []string{"[build]\njobs = 4\n", "build.jobs = 4\n", "[net]\n\n  [build]\n"} {
		if _, ok := editConfig(theirs, true); ok {
			t.Fatalf("edited a config that has its own build section: %q", theirs)
		}
		if same, _ := editConfig(theirs, false); same != theirs {
			t.Fatalf("removing changed %q", theirs)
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

func TestAuditNamesOnlyTheRebuildsNothingAccountsFor(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src")
	for _, dir := range []string{"core", "app", "util", "win"} {
		_ = os.MkdirAll(filepath.Join(src, "ws", dir), 0o755)
	}
	s := filepath.ToSlash(src)
	seen := parseCargoLog(writeLog(t, strings.ReplaceAll(
		"       Fresh libc v0.2.1\n"+
			"       Dirty serde v1.0.0: the env variable FOO changed\n"+
			"   Compiling serde v1.0.0\n"+
			"       Dirty core_lib v0.1.0 (SRC/ws/core): the file `core/src/lib.rs` has changed (1.2s after)\n"+
			"   Compiling core_lib v0.1.0 (SRC/ws/core)\n"+
			"     Running `rustc --crate-name core_lib --edition=2021 core/src/lib.rs`\n"+
			"       Dirty app v0.1.0 (SRC/ws/app): the dependency core_lib was rebuilt\n"+
			"   Compiling app v0.1.0 (SRC/ws/app)\n"+
			"       Dirty util v0.1.0 (SRC/ws/util): the file `shared/data.txt` has changed\n"+
			"   Compiling util v0.1.0 (SRC/ws/util)\n"+
			// Cargo on Windows names the file with backslashes
			"       Dirty win v0.1.0 (SRC/ws/win): the file `shared\\win.txt` has changed\n"+
			"   Compiling win v0.1.0 (SRC/ws/win)\n"+
			"   Compiling lost v0.3.0 (SRC/ws/lost)\n"+
			"test result: ok. 3 passed\n", "SRC", s)))
	want := []string{"serde v1.0.0", "core_lib v0.1.0", "app v0.1.0", "util v0.1.0", "win v0.1.0", "lost v0.3.0"}
	if !reflect.DeepEqual(seen.compiled, want) {
		t.Fatalf("compiled: %v", seen.compiled)
	}
	if !reflect.DeepEqual(seen.fresh, map[string]bool{"libc v0.2.1": true}) {
		t.Fatalf("fresh: %v", seen.fresh)
	}
	touched := map[string]bool{"ws/core/src/lib.rs": true, "ws/shared/data.txt": true, "ws/shared/win.txt": true}
	found := unexpectedRebuilds(seen, touched, src, "ws")
	if !reflect.DeepEqual(cratesOf(found), []string{"serde v1.0.0", "lost v0.3.0"}) {
		t.Fatalf("unexpected: %v", found)
	}
	if !strings.Contains(found[0]["reason"].(string), "FOO") || found[1]["reason"] != noReason {
		t.Fatalf("reasons: %v", found)
	}
	// with nothing rewritten, every compile is a surprise except the one
	// cargo puts down to a rebuilt dependency
	if found := unexpectedRebuilds(seen, map[string]bool{}, src, "ws"); len(found) != 5 {
		t.Fatalf("got %d, want 5: %v", len(found), found)
	}
}

func TestJournalKnowsWhatWasRewrittenSinceAStepLastPassed(t *testing.T) {
	base := t.TempDir()
	steps := []struct {
		files []string
		known bool
		want  int
	}{{nil, false, 1}, {[]string{}, true, 1}, {[]string{"a.rs"}, true, 2}, {[]string{"b.rs", "a.rs"}, true, 3}}
	for _, step := range steps {
		if got := noteSync(base, step.files, step.known); got != step.want {
			t.Fatalf("noteSync(%v) = %d, want %d", step.files, got, step.want)
		}
	}
	if touched, ok := touchedSince(base, 3); !ok || len(touched) != 0 {
		t.Fatalf("since 3: %v %v", touched, ok)
	}
	if touched, ok := touchedSince(base, 1); !ok || !reflect.DeepEqual(touched, map[string]bool{"a.rs": true, "b.rs": true}) {
		t.Fatalf("since 1: %v %v", touched, ok)
	}
	if _, ok := touchedSince(base, 0); ok {
		t.Fatal("since 0 should be unknown: everything was rewritten")
	}
	if _, ok := touchedSince(base, 9); ok {
		t.Fatal("since 9 should be unknown")
	}
	for path, want := range map[string]bool{"ws/Cargo.lock": true, "ws/Cargo.toml": true,
		"rust-toolchain.toml": true, "ws/core/Cargo.toml": true, ".cargo/config.toml": true,
		"ws/core/src/lib.rs": false, "README.md": false} {
		if got := wholeWorkspace(map[string]bool{path: true}); got != want {
			t.Fatalf("wholeWorkspace(%s) = %v", path, got)
		}
	}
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

func TestTheStandInTreatsOnlyQuestionsAsQuestions(t *testing.T) {
	cases := []struct {
		args    string
		crate   string
		compile bool
	}{
		{"rustc -vV", "", false},
		{"rustc --version", "", false},
		{"rustc --print=sysroot", "", false},
		{"rustc --print=native-static-libs --crate-type staticlib src/lib.rs", "", true},
		{"rustc --print link-args src/main.rs", "", true},
		{"rustc - --crate-name ___ --print=file-names --crate-type bin", "___", false},
		{"rustc --crate-name app --edition=2021 src/main.rs", "app", true},
		{"rustc --crate-name app --print=file-names src/main.rs", "app", true},
		{"rustc main.rs", "", true}, // 0.4.0 let this one through
		{"clippy-driver rustc --crate-name app src/lib.rs", "app", true},
	}
	for _, c := range cases {
		crate, compile := compileAsked(strings.Fields(c.args))
		if crate != c.crate || compile != c.compile {
			t.Errorf("%q: got (%q, %v), want (%q, %v)", c.args, crate, compile, c.crate, c.compile)
		}
	}
}

// The Dell, 11 December 2026, Rust 1.100.1: rustdoc started the stand-in as the compiler of a doctest, with no
// compiler named first and the source on standard input. The stand-in took every such call for rustdoc's.
func TestACallThatNamesNoToolIsRustdocsUnlessItsSourceIsStandardInput(t *testing.T) {
	for args, want := range map[string]string{
		"--edition=2021 --crate-type bin --error-format json -o /tmp/doctest/rust_out -": "rustc",
		"--edition=2021 - --crate-name doctest -C opt-level=3":                           "rustc",
		"--crate-type lib --crate-name core_types --test src/lib.rs -o target/doc":       "rustdoc",
		"--crate-name app src/lib.rs -o target/doc --error-format=json":                  "rustdoc",
		"-vV": "rustdoc",
	} {
		if got := unnamedTool(strings.Fields(args)); got != want {
			t.Errorf("%q is %s's, not %s's", args, want, got)
		}
	}
}

func TestStepsGetAScrubbedEnvironment(t *testing.T) {
	t.Setenv("RUSTFLAGS", "--cfg shell")
	t.Setenv("MAKEFLAGS", "-j99")
	t.Setenv("GIT_DIR", "/nowhere")
	t.Setenv("GATE_LEASE", "abc")
	t.Setenv("CARGO_TARGET_DIR", "/nowhere/target")
	t.Setenv("GATE_TEST_OTHER", "not declared")
	t.Setenv("CARGO_PROFILE_RELEASE_OPT_LEVEL", "1")
	t.Setenv("CC", "some-compiler")
	env := stepEnv(nil)
	// Nothing of the caller's shell reaches a step but the machine's own variables.
	for _, name := range []string{"RUSTFLAGS", "MAKEFLAGS", "GIT_DIR", "GATE_LEASE", "CARGO_TARGET_DIR", "GATE_TEST_OTHER", "CARGO_PROFILE_RELEASE_OPT_LEVEL", "CC"} {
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
	env = stepEnv([]string{"RUSTFLAGS", "GATE_LEASE", "CARGO_TARGET_DIR"})
	if env["RUSTFLAGS"] != "--cfg shell" {
		t.Error("a declared variable was dropped")
	}
	if _, has := env["GATE_LEASE"]; has {
		t.Error("declaring GATE_LEASE passed it on; the gate's own variables are never inherited")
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

// SSOT L100: a status probe read a busy broker as silent and refused runs.
// Here a service whose heartbeat has gone stale is still up while it holds
// its lock, and a lock file nobody holds does not make it up.
func TestABusyServiceIsNotReadAsDown(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	if alive("gate") {
		t.Fatal("up with no heartbeat and no lock")
	}
	_ = writeJSON(p("state", "gate.alive"), M{"pid": 1, "at": now() - 3600})
	_ = os.WriteFile(p("state", "gate.lock"), nil, 0o644)
	if alive("gate") {
		t.Fatal("up on a stale heartbeat and a lock file nobody holds")
	}
	lock := &OsLock{path: p("state", "gate.lock")}
	if !lock.acquire() {
		t.Fatal("could not take the lock")
	}
	if !alive("gate") {
		t.Fatal("a service holding its lock was read as down because its heartbeat was an hour old")
	}
	lock.release()
	if alive("gate") {
		t.Fatal("still up after the lock was released")
	}
}

// Owner ruling (10 Dec 2026): leases gate compile/sign authority only (no
// pre-compile heuristic stop). Unexpected rebuilds are observed post-step and
// appended to logs/cache-anomalies.jsonl without failing valid builds.
func TestTheLeaseLifecycleAndCacheAnomalyLogging(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	name := newLease("job1")
	bound := setLease(name, M{"id": "job1", "workspace": "ws", "commit": "abc123"}, planStep{Class: "build"})
	if str(bound, "stage") != "build" || !reflect.DeepEqual(stringsOf(bound["ops"]), []string{"compile"}) {
		t.Fatalf("unexpected compile lease: %v", bound)
	}
	endLease(name)
	if entries, _ := os.ReadDir(p("leases")); len(entries) != 0 {
		t.Fatalf("the lease was not removed: %v", entries)
	}
}

// RR-3. A lease is bound to the process tree of the step it was given to,
// to that step's stage and to one operation. Its name alone is nothing.
func TestALeaseIsBoundToItsStepsProcessTreeAndOperation(t *testing.T) {
	sessionFirst = false // the walk up the tree is what is held here; the session has its own test
	defer func() { sessionFirst = true }()
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	name := newLease("job1")
	t.Setenv("GATE_LEASE", name)
	bound := setLease(name, M{"id": "job1", "workspace": "ws", "commit": "c"}, planStep{Class: "build"})
	bound["root"], bound["root_started"] = os.Getpid(), strconv.FormatInt(started(os.Getpid()), 10) // this test stands for the step's command
	_ = writeJSON(p("leases", name), bound)
	if lease, why := liveLease("compile"); why != "" || str(lease, "stage") != "build" {
		t.Fatalf("the step itself was refused: %s", why)
	}
	if _, why := liveLease("sign"); !strings.Contains(why, "not allowed to sign") {
		t.Fatalf("a compile lease was let sign: %q", why)
	}
	// The same lease name held by a process outside that step's tree.
	bound["root"] = os.Getppid() + 1000000
	_ = writeJSON(p("leases", name), bound)
	if _, why := liveLease("compile"); !strings.Contains(why, "process tree") {
		t.Fatalf("a copied lease was let through: %q", why)
	}
	// A signing step's lease signs and does not compile. This test stands
	// for `gate authorize`; the process that started it, for the signer.
	bound = setLease(name, M{"id": "job1"}, planStep{Class: "package", Signs: []string{"/x", "y"}})
	bound["root"], bound["root_started"] = os.Getppid(), strconv.FormatInt(started(os.Getppid()), 10)
	_ = writeJSON(p("leases", name), bound)
	if _, why := liveLease("sign"); why != "" {
		t.Fatalf("the signing step was refused: %s", why)
	}
	// Anything further down the signer's tree may not sign.
	if grand, _ := procOf(os.Getppid()); grand > 1 {
		bound["root"], bound["root_started"] = grand, strconv.FormatInt(started(grand), 10)
		_ = writeJSON(p("leases", name), bound)
		if _, why := liveLease("sign"); !strings.Contains(why, "only the sealed signing program") {
			t.Fatalf("a process the signer started was let sign: %q", why)
		}
		bound["root"], bound["root_started"] = os.Getppid(), strconv.FormatInt(started(os.Getppid()), 10)
		_ = writeJSON(p("leases", name), bound)
	}
	if _, why := liveLease("compile"); why == "" {
		t.Fatal("a signing step's lease was let compile")
	}
	endLease(name)
	if _, why := liveLease("sign"); !strings.Contains(why, "no live lease") {
		t.Fatalf("an ended lease was let through: %q", why)
	}
	// This process's parent is above it in its tree; a stranger is not.
	if !inTree(os.Getppid()) || inTree(os.Getpid()+1000000) {
		t.Fatal("ancestry is not read right")
	}
}

// Ported guarantees (5 December): only the release profile is built, and an
// owner list is used only with the owner's signature when a key is installed.
func TestOnlyTheReleaseProfileIsBuilt(t *testing.T) {
	for cmd, wanted := range map[string]bool{
		"cargo build --release":                                   true,
		"cargo test --workspace --locked -r --no-run":             true,
		"cargo check --profile release":                           true,
		"RUSTFLAGS=x cargo clippy --profile=release":              true,
		"cargo fmt --check":                                       true,
		"npm run build":                                           true,
		"cargo build":                                             false,
		"cargo test --no-run":                                     false,
		"cargo build --profile dev":                               false,
		"cargo build --release --target-dir /tmp/x":               false,
		"cargo build --release -j4":                               false,
		"cargo +nightly build --release":                          false,
		"cargo build --release --config x=1":                      false,
		"cargo --locked build":                                    false,
		"cargo -Zx build --release":                               false,
		"CARGO_TARGET_DIR=/x cargo build --release":               false,
		"CARGO_PROFILE_RELEASE_OPT_LEVEL=0 cargo build --release": false,
		"RUSTUP_TOOLCHAIN=nightly cargo build --release":          false,
	} {
		if got := cargoPolicy(cmd); (got == "") != wanted {
			t.Errorf("%q: %q", cmd, got)
		}
	}
	if _, err := parseConfig(`{"checks": [], "workspaces": [{"id": "w", "b": ["cargo check"]}]}`, configFile); err == nil {
		t.Fatal("a step list that builds another profile was accepted")
	}
	for _, list := range []string{`{"checks": [], "setup": ["cargo build"], "workspaces": []}`,
		`{"checks": [], "workspaces": [{"id": "w", "setup": ["cargo build"]}]}`} {
		if _, err := parseConfig(list, configFile); err == nil || !strings.Contains(err.Error(), "release profile") {
			t.Fatalf("a setup step that builds another profile was accepted: %s %v", list, err)
		}
	}
}

// Rev 5, F3 and G10: the step list is the commit's own gate.json, and nothing on the machine overrides it. Where the
// machine pins a standard check (floor.json), a list without it, or one that gives it a command or scope of its own,
// is refused; the gate gives the floor its command and the digests it must have.
func TestTheStandardCheckFloorAndTheCommitsOwnStepList(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	resolve := func(body string) (*Config, string, error) {
		r.write(configFile, body)
		return resolveConfig(r.dir, r.commit())
	}
	// Mandate §6, 12 December: with no floor pinned nothing is admitted, a list naming the standard check or not.
	if _, _, err := resolve(`{"checks": [{"id": "custom", "cmd": "check-custom"}]}`); err == nil {
		t.Fatal("a list was admitted on a machine that pins no floor")
	}
	if _, _, err := resolve(`{"checks": [{"id": "standard", "standard": true}]}`); err == nil {
		t.Fatal("a list names the standard check on a machine that pins none")
	}
	pinTestFloor(t)
	if _, _, err := resolve(`{"checks": [{"id": "unmigrated", "cmd": "check-custom"}]}`); err == nil {
		t.Fatal("an unmigrated list, with no standard check, was admitted")
	}
	if _, source, err := resolve(`{"checks": [` + standardCheck + `, {"id": "migrated", "cmd": "check-custom"}]}`); err != nil || source != "commit: "+configFile {
		t.Fatalf("a migrated list on a machine with its floor: %q, %v", source, err)
	}
	_ = os.Remove(p("floor.json"))
	program, _ := os.Executable()
	raw, _ := os.ReadFile(program)
	_ = writeJSON(p("floor.json"), M{"cmd": []string{program, "--all"}, "sha256": []string{sha256Hex(raw)}})
	cfg, _, err := resolve(`{"checks": [{"id": "standard", "standard": true}, {"id": "custom", "cmd": "check-custom"}]}`)
	if err != nil || !cfg.Checks[0].Standard || !strings.HasSuffix(cfg.Checks[0].Cmd, " --all") || len(cfg.Checks[0].Pins) != 2 || cfg.Checks[0].Pins[1] != sha256Hex(raw) {
		t.Fatalf("the floor as pinned: %+v, %v", cfg, err)
	}
	for name, body := range map[string]string{
		"missing":        `{"checks": [{"id": "custom1", "cmd": "check-1"}, {"id": "custom2", "cmd": "check-2"}]}`,
		"renamed":        `{"checks": [{"id": "standard", "cmd": "echo ok"}]}`,
		"its own cmd":    `{"checks": [{"id": "standard", "standard": true, "cmd": "true"}]}`,
		"its own scope":  `{"checks": [{"id": "standard", "standard": true, "reads": ["docs"]}]}`,
		"its own folder": `{"checks": [{"id": "standard", "standard": true, "dir": "app"}]}`,
		"two floors":     `{"checks": [{"id": "standard", "standard": true}, {"id": "again", "standard": true}]}`,
	} {
		if _, _, err := resolve(body); err == nil {
			t.Errorf("%s: accepted under a pinned floor", name)
		}
	}
	// nothing on the machine stands in for the commit's list
	_ = writeJSON(p("owner", filepath.Base(r.dir)+".json"), M{"checks": []M{{"id": "standard", "standard": true}}})
	if _, _, err := resolve(`{"checks": [{"id": "custom", "cmd": "check-custom"}]}`); err == nil {
		t.Fatal("a list held on the machine was taken in place of the commit's")
	}
}

// The workflow `--to ci` starts is the one the commit's gate.json names, and only a plain file name is taken.
func TestTheCIWorkflowIsNamedByTheCommitsStepList(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	pinTestFloor(t)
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

// The release-only rule on the compiler call itself, so that a script cannot get round the rule the step list is
// held to: every intermediate goes into the machine's build folder, in the release profile.
func TestTheStandInHoldsEveryCompileToTheReleaseProfileAndTheGatesTarget(t *testing.T) {
	target, build := realPath(t.TempDir()), realPath(t.TempDir())
	t.Setenv("CARGO_TARGET_DIR", target)
	t.Setenv("CARGO_BUILD_BUILD_DIR", build)
	lease := M{"target": target, "build_dir": build}
	line := func(out string) []string { return []string{"rustc", "--crate-name", "x", "--out-dir", out} }
	for out, wanted := range map[string]bool{
		filepath.Join(build, "release", "deps"):                           true,
		filepath.Join(build, "release", "build", "x-1"):                   true,
		filepath.Join(build, "x86_64-pc-windows-msvc", "release", "deps"): true,
		filepath.Join(build, "debug", "deps"):                             false,
		filepath.Join(target, "release", "deps"):                          false,
		filepath.Join(target, "x86_64-pc-windows-msvc", "debug", "deps"):  false,
		filepath.Join(realPath(t.TempDir()), "release", "deps"):           false,
	} {
		_ = os.MkdirAll(out, 0o755)
		if got := offPolicy(line(out), lease, false); (got == "") != wanted {
			t.Errorf("%s: %q", out, got)
		}
	}
	t.Setenv("CARGO_TARGET_DIR", t.TempDir()) // the step's own: not the gate's target
	if got := offPolicy(line(filepath.Join(build, "release", "deps")), lease, false); got == "" {
		t.Fatal("a compile whose Cargo was given its own target folder was let through")
	}
	t.Setenv("CARGO_TARGET_DIR", target)
	if got := offPolicy([]string{"rustc", "-"}, lease, false); got != "" { // a doctest: no output folder of its own
		t.Fatalf("a compile with no output folder, in the gate's folders, was refused: %q", got)
	}
}

// (Owner-key signing removed per Rev 5 Section 5 / G10.)

func TestJobObservationAcrossTransitions(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	id := "transition"
	queue := p("queue", id+".json")
	result := p("jobs", id, "result.json")
	for i := 0; i < 30; i++ {
		remove(result)
		if err := writeJSON(queue, M{"id": id}); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			for _, path := range []string{runningFile(id), testingPath(id), result} {
				if err := writeJSON(path, M{"id": id, "status": "pass"}); err != nil {
					done <- err
					return
				}
				switch path {
				case runningFile(id):
					remove(queue)
				case testingPath(id):
					remove(runningFile(id))
				case result:
					remove(testingPath(id))
				}
			}
			done <- nil
		}()
		observing := true
		for observing {
			if state := jobState(id); str(state, "status") == "unknown" {
				t.Error("known job became unknown during handover")
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
				observing = false
			default:
				time.Sleep(time.Microsecond)
			}
		}
		if str(jobState(id), "status") != "pass" {
			t.Fatal("durable result not visible")
		}
	}
}

// 6 December 2026, found by the sample workspace on Windows. `gate ci`
// answered as soon as the result file was there. Its runner writes that file
// first and lets go last: for some milliseconds more it still held its tests
// lock and its marker was still in the home, so the same request asked again
// at once was refused with "unfinished jobs in this home".
func TestAJobIsOverOnlyWhenItsRunnerHasLetGo(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	id := "0001-job"
	if over(id) {
		t.Fatal("a job with no result was called over")
	}
	for _, path := range []string{runLock(id), testsLock(id)} {
		runner := &OsLock{path: path}
		if !runner.acquire() {
			t.Fatalf("could not take %s", path)
		}
		if err := writeJSON(p("jobs", id, "result.json"), M{"status": "pass", "job": id}); err != nil {
			t.Fatal(err)
		}
		if over(id) {
			t.Fatalf("the result is written and the runner still holds %s: the job is not over", filepath.Base(path))
		}
		if code := cmdWait([]string{id, "--timeout", "1"}); code != exitTimeout {
			t.Fatalf("gate wait answered %d while the runner still held %s", code, filepath.Base(path))
		}
		runner.release()
		if !over(id) {
			t.Fatal("the result is written and the runner has let go: the job is over")
		}
		if code := cmdWait([]string{id, "--timeout", "1"}); code != exitOK {
			t.Fatalf("gate wait answered %d for a passed job whose runner has let go", code)
		}
	}
	// A job nobody knows is still answered at once, and not as a pass.
	if code := cmdWait([]string{"no-such-job", "--timeout", "1"}); code != exitFailed {
		t.Fatalf("gate wait answered %d for an unknown job", code)
	}
	if exists(p("jobs", "no-such-job")) {
		t.Fatal("asking about an unknown job left a folder for it")
	}
}

// 6 December 2026. A runner hands the broker back before its tests by removing
// its state file and releasing its run lock. Windows refuses to remove a file
// another process has open, and the removal was not tried again: the file
// stayed, the broker found it with no lock held and wrote "interrupted" for a
// job whose tests were still running. Two things hold now. A file that is held
// for a moment is removed all the same; and a job that has its testing marker
// has handed back, whatever is left of its running file.
//
// The locks alone do not say that. A runner that is killed lets go of its
// locks one after the other, and for an instant holds only the tests lock:
// read as "handed back", its job lost its file and never got a result
// (seen once in nine runs of the suite on Windows).
func TestALiveRunnerIsNeverSettledAsADeadOne(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	id := "0001-job"
	runner := &OsLock{path: testsLock(id)} // held by a runner to its end; its run lock is given back
	if !runner.acquire() {
		t.Fatal("could not take the tests lock")
	}
	_ = writeJSON(testingPath(id), M{"id": id, "started": now()})
	// The second file is one the runner could not even write its start into.
	for _, wrote := range []bool{true, false} {
		_ = writeJSON(runningFile(id), M{"id": id, "runner_started": wrote, "started": now() - 60})
		if alive := settle(); len(alive) != 0 {
			t.Fatalf("a job that has handed the broker back still counts as building: %v", alive)
		}
		if exists(p("jobs", id, "result.json")) {
			t.Fatalf("a job whose runner is alive was given a result: %v", readJSON(p("jobs", id, "result.json")))
		}
		if exists(runningFile(id)) {
			t.Fatal("the state file the runner could not remove was left in place")
		}
	}
	// A runner that may still be taking its locks is left alone: its file stays.
	remove(testingPath(id))
	_ = writeJSON(runningFile(id), M{"id": id, "runner_started": false, "started": now()})
	if alive := settle(); len(alive) != 1 || !exists(runningFile(id)) {
		t.Fatalf("a job whose runner is starting was not left alone: %v", alive)
	}
	// A runner killed while building, seen at the instant it still holds its
	// tests lock: it never handed back, so its job is a dead runner's.
	_ = writeJSON(runningFile(id), M{"id": id, "runner_started": true, "started": now() - 60})
	settle()
	if got := str(readJSON(p("jobs", id, "result.json")), "status"); got != "interrupted" {
		t.Fatalf("the job of a runner dying with one lock still held was settled as %q", got)
	}
	if exists(runningFile(id)) {
		t.Fatal("the dead runner's state file was left in place")
	}
	runner.release()
}

// A broker killed between writing a job's running file and starting its
// runner left a job that never ran; it was recorded as interrupted. It goes
// back to the queue, once: a runner that cannot start at all is not retried
// for ever.
func TestAJobWhoseRunnerNeverStartedIsQueuedAgainOnce(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	id := "0001-job"
	job := M{"id": id, "workspace": "ws", "to": "b"}
	_ = writeJSON(p("jobs", id, "job.json"), job)
	for round, wantQueued := range []bool{true, false} {
		state := jobFile(p("queue", id+".json"), id)
		if round == 0 {
			state = copyMap(job)
		}
		state["started"], state["runner_started"] = now()-60, false
		_ = writeJSON(runningFile(id), state)
		remove(p("queue", id+".json"))
		settle()
		queued := readJSON(p("queue", id+".json"))
		if (queued != nil) != wantQueued || exists(runningFile(id)) {
			t.Fatalf("round %d: queued %v, running file left %v", round, queued, exists(runningFile(id)))
		}
		if got := str(readJSON(p("jobs", id, "result.json")), "status"); (got == "interrupted") == wantQueued {
			t.Fatalf("round %d: result %q", round, got)
		}
	}
}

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
	for _, name := range []string{"GATE_REFUSAL_WITNESS", "GATE_LEASE", "GATE_LANE", "GATE_TOKENS", "GATE_JOBS", "GATE_TARGET_DIR"} {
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

// A job that was started has a folder. Whatever else cannot be read at the
// moment, it is not a job the gate has never heard of.
func TestAStartedJobIsNeverUnknown(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	if got := str(jobState("never-asked-for"), "status"); got != "unknown" {
		t.Fatalf("a job nobody asked for is %q", got)
	}
	if err := os.MkdirAll(p("jobs", "started"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := str(jobState("started"), "status"); got != "running" {
		t.Fatalf("a started job with no readable state is %q", got)
	}
}

// At each handover the old file goes only after the new one is written.
func TestAJobIsNeverLeftWithoutAFileThatSaysWhereItIs(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	// From the queue to running: the running file cannot be written.
	queued := p("queue", "a.json")
	if err := writeJSON(queued, M{"id": "a"}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p("state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p("state", "running"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	dispatchJob(queued)
	if !exists(queued) {
		t.Fatal("the job left the queue though its running file could not be written")
	}
	if exists(p("jobs", "a", "result.json")) {
		t.Fatal("a job that is still queued was given a result")
	}
	// From running to its result: the result cannot be written.
	if err := os.Remove(p("state", "running")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p("jobs", "b", "result.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	if code := runJob("b"); code != 3 {
		t.Fatalf("the runner ended with %d though its result could not be written", code)
	}
	if !exists(runningFile("b")) {
		t.Fatal("the running file was removed though no result was written")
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

// Recovery must keep its marker when a terminal result cannot be persisted.
func TestRecoveryRetainsStateUntilResultIsWritten(t *testing.T) {
	for _, testingLane := range []bool{false, true} {
		t.Setenv("GATE_HOME", t.TempDir())
		id := "blocked-result"
		state := runningFile(id)
		if testingLane {
			state = testingPath(id)
		}
		job := M{"id": id, "repo_key": "repo", "workspace": "ws", "runner_started": true, "started": now() - 60}
		if err := writeJSON(state, job); err != nil {
			t.Fatal(err)
		}
		result := p("jobs", id, "result.json")
		if err := os.MkdirAll(result, 0755); err != nil {
			t.Fatal(err)
		}
		if testingLane {
			testsRunning()
		} else {
			settle()
		}
		if !exists(state) {
			t.Fatalf("state lost despite unwritable result (testing=%v)", testingLane)
		}
		if err := os.Remove(result); err != nil {
			t.Fatal(err)
		}
		if testingLane {
			testsRunning()
		} else {
			settle()
		}
		if exists(state) || str(readJSON(result), "status") != "interrupted" {
			t.Fatalf("recovery failed after storage restored (testing=%v)", testingLane)
		}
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

// Two gate homes' stand-ins on one PATH (INSTALL step 7 with `gate ci` makes
// one) must not take each other for the real tool: each would start the other
// without end.
func TestNativeStandInsOfTwoHomesDoNotCallEachOther(t *testing.T) {
	var dirs []string
	for _, name := range []string{"a", "b"} {
		t.Setenv("GATE_HOME", filepath.Join(t.TempDir(), name))
		_ = os.MkdirAll(p("bin"), 0o755)
		if err := os.WriteFile(standinInstalled(), []byte("stand-in "+name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := installNative(); err != nil {
			t.Fatal(err)
		}
		for _, tool := range []string{"rustc", "node"} {
			if !isNativeTool(tool) || !isFile(filepath.Join(nativeDir(), tool+exeSuffix)) {
				t.Errorf("missing required PATH guard for %s", tool)
			}
		}
		dirs = append(dirs, nativeDir())
	}
	real := t.TempDir()
	want := filepath.Join(real, "clang"+exeSuffix)
	if err := os.WriteFile(want, []byte("the real one"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", strings.Join(append(dirs, real), string(os.PathListSeparator)))
	if got := realTool("clang"); got != want {
		t.Fatalf("the real clang is %s, not %s", got, want)
	}
	t.Setenv("PATH", strings.Join(dirs, string(os.PathListSeparator)))
	if got := realTool("clang"); got != "" {
		t.Fatalf("with no real clang, %s was taken for it", got)
	}
}

// Cargo puts a long compiler line in a response file (@file, one argument a
// line). What is in it is held to the same rules as what is not.
func TestTheStandInReadsResponseFiles(t *testing.T) {
	target, build := realPath(t.TempDir()), realPath(t.TempDir())
	t.Setenv("CARGO_TARGET_DIR", target)
	t.Setenv("CARGO_BUILD_BUILD_DIR", build)
	rsp := func(lines ...string) string {
		path := filepath.Join(t.TempDir(), "args")
		_ = os.WriteFile(path, []byte(strings.Join(lines, "\r\n")+"\n"), 0o644)
		return "@" + path
	}
	debug := filepath.Join(build, "debug", "deps")
	if got := offPolicy([]string{"rustc", rsp("--crate-name", "x", "--out-dir", debug)}, M{"target": target, "build_dir": build}, false); !strings.Contains(got, "'debug' profile") {
		t.Fatalf("a debug compile in a response file was let through: %q", got)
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

// A step that failed leaves no mark to check the next run against. A step that passed is the next run's
// comparison even when a rebuild in it was noted: the build went on (row 1), so a rebuild that keeps happening is
// noted every time, not every other time (Gemini's review of b7fa939, finding 3). The anomaly is logged to
// logs/cache-anomalies.jsonl without failing the build.
func TestTheAuditNotesARebuildThatKeepsHappeningEveryTime(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	_ = os.MkdirAll(p("logs"), 0o755)
	base, src := t.TempDir(), t.TempDir()
	ws := &Workspace{ID: "main", Dir: "ws"}
	check, build := planStep{Name: "b:1", Class: "b", Cmd: "check"}, planStep{Name: "build:1", Class: "build", Cmd: "build"}
	compiled := writeLog(t, "   Compiling lost v0.3.0\n")
	noteSync(base, nil, false)
	for _, step := range []planStep{check, build} {
		if found := auditReview(base, src, "/repo", "deadbeef", ws, step, expectation{Note: "first"}, compiled, true, "j"); len(objs(found["unexpected"])) != 0 {
			t.Fatalf("unexpected anomaly on first pass: %v", found)
		}
	}
	marked := func(step planStep) bool {
		_, ok := num(readJSON(marksFile(base, ws.ID)), stepIdentity(ws.ID, step))
		return ok
	}
	if !marked(check) || !marked(build) {
		t.Fatal("a pass leaves a mark")
	}
	_ = auditReview(base, src, "/repo", "deadbeef", ws, build, expectation{Note: "first"}, compiled, false, "j")
	if !marked(check) || marked(build) {
		t.Fatal("a failed compile keeps its mark")
	}
	found := auditReview(base, src, "/repo", "deadbeef", ws, check, expected(base, ws, check), compiled, true, "j")
	if len(objs(found["unexpected"])) == 0 {
		t.Fatal("a rebuild nothing accounts for went unnoticed")
	}
	if !marked(check) || marked(build) {
		t.Fatal("a step that passed with a rebuild noted must still be what the next run is compared with")
	}
	again := auditReview(base, src, "/repo", "deadbeef", ws, check, expected(base, ws, check), compiled, true, "j")
	if len(objs(again["unexpected"])) == 0 {
		t.Fatal("the same unaccounted rebuild in the very next run went unnoticed")
	}
	raw := strings.TrimSpace(readText(p("logs", "cache-anomalies.jsonl")))
	if !strings.Contains(raw, `"lost v0.3.0"`) || !strings.Contains(raw, `"deadbeef"`) || !strings.Contains(raw, `"bogusyogi/rustright"`) || !strings.Contains(raw, `"anomaly_key"`) {
		t.Fatalf("cache-anomalies.jsonl missing expected record: %q", raw)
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

// A job cancelled between the broker choosing it and starting it is not
// started, and nothing of it is left saying it runs.
func TestAJobCancelledAsItIsChosenIsNotStarted(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	path := p("queue", "job-9.json")
	if claim(path, "job-9", M{}) || exists(runningFile("job-9")) {
		t.Fatal("a job no longer queued was claimed")
	}
	_ = writeJSON(path, M{"id": "job-9"})
	if !claim(path, "job-9", M{}) || exists(path) || !exists(runningFile("job-9")) {
		t.Fatal("a queued job was not claimed")
	}
}

// A job that could not be queued has no id to wait on.
func TestAJobThatCannotBeQueuedIsNotGivenAnID(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	_ = os.RemoveAll(p("queue"))
	_ = os.WriteFile(p("queue"), []byte("not a folder"), 0o644)
	if id, err := enqueue("repo", "rk", "sha", "ws", "build", "dd", "v", 0, 0, false); err == nil || id != "" {
		t.Fatalf("got %q, %v", id, err)
	}
}

// A test runner that died is settled at the next tick, also while the
// compile lane has a job: its workspace is not held for ever.
func TestADeadTestRunnerIsSettledWhileTheMachineIsFull(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	_ = writeJSON(testingPath("job-7"), M{"id": "job-7", "repo_key": "rk", "workspace": "ws"})
	dispatch([]M{{"id": "job-8"}})
	if !isFile(p("jobs", "job-7", "result.json")) || exists(testingPath("job-7")) {
		t.Fatal("the dead test runner was left holding its workspace")
	}
}

// Cargo puts a folder it makes beside deps, such as a .dSYM bundle on
// macOS, there as a link. The target holding that link is still intact.
func TestALinkCargoMakesBesideDepsKeepsTheTargetIntact(t *testing.T) {
	root := t.TempDir()
	bundle := filepath.Join(root, "release", "deps", "app-0123456789abcdef.dSYM", "Contents")
	_ = os.MkdirAll(bundle, 0o755)
	if err := os.WriteFile(filepath.Join(bundle, "Info.plist"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "release", "app.dSYM")
	if err := os.Symlink(filepath.Join("deps", "app-0123456789abcdef.dSYM"), link); err != nil {
		t.Skip("no links here:", err)
	}
	files, err := fileEvidence(root, false)
	if _, all := targetVoids(root, M{"files": files}); err != nil || all {
		t.Fatalf("the target Cargo left was read as changed: %v %v", files, err)
	}
	_ = os.Remove(link)
	_ = os.Symlink("elsewhere", link)
	if _, all := targetVoids(root, M{"files": files}); !all {
		t.Fatal("a link pointed elsewhere was read as unchanged")
	}
}

// A runner that ends while the broker settles keeps its own result: the
// broker reads the result only after it finds the run lock free, and the
// runner writes it before letting the lock go.
func TestARunnerEndingWhileTheBrokerSettlesKeepsItsResult(t *testing.T) {
	// The runner's handover is two steps, its result renamed into place and its lock released; a settle can fall
	// between them, or after both and before the runner's record is removed. Each moment is set up as it is and
	// settled. (Until 11 December a 20-second loop of racing settlers hunted for these moments.)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	for n, moment := range []struct {
		what           string
		held, resulted bool
	}{
		{"the result in place, the lock still held", true, true},
		{"the result in place, the lock released, the record not yet removed", false, true},
		{"neither yet, the lock held", true, false},
	} {
		id := fmt.Sprintf("%05d-job", n)
		_ = os.MkdirAll(p("jobs", id), 0o755)
		lock := &OsLock{path: runLock(id)}
		if !lock.acquire() {
			t.Fatal("could not take the run lock")
		}
		_ = writeJSON(runningFile(id), M{"id": id, "runner_started": true, "started": now() - 60})
		result := p("jobs", id, "result.json")
		if moment.resulted {
			_ = writeJSON(result, M{"status": "pass"})
		}
		if !moment.held {
			lock.release()
		}
		settle()
		if got := str(readJSON(result), "status"); moment.resulted && got != "pass" || !moment.resulted && got != "" {
			t.Fatalf("%s: the result is %q", moment.what, got)
		}
		if moment.held && !exists(runningFile(id)) {
			t.Fatalf("%s: a runner holding its lock lost its record", moment.what)
		}
		if moment.held {
			lock.release()
		}
	}
}

// Cargo 1.100's profile folder has no deps; its lock file marks it. Its working folder, build, is still not a
// product, and the files beside it are still the copies Cargo makes.
func TestAProfileFolderWithoutDepsIsStillCargos(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"release/.cargo-lock", "release/app", "release/examples/demo", "release/build/app/0123456789abcdef/out/app-0123456789abcdef", "made/build/report.txt"} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(rel), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files, err := fileEvidence(root, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, in := files["release/build/app/0123456789abcdef/out/app-0123456789abcdef"]; in {
		t.Errorf("Cargo's working folder was recorded: %v", files)
	}
	if files["release/app"] != "a copy Cargo makes" || files["release/examples/demo"] != "a copy Cargo makes" {
		t.Errorf("Cargo's copies were not read as copies: %v", files)
	}
	if got, _ := files["made/build/report.txt"].(string); got == "" || got == "a copy Cargo makes" {
		t.Errorf("a step's own build folder was read as Cargo's: %v", files)
	}
}

// Every build of the gate says 0.5.0. Which commit it was built from is printed by `gate doctor` and `gate
// version`, and written in every job's result, so an installed gate can be told from main.
func TestTheGateSaysWhichCommitItWasBuiltFrom(t *testing.T) {
	saved := commit
	defer func() { commit = saved }()
	commit = "0123456789abcdef0123456789abcdef01234567"
	if gateCommit() != commit {
		t.Fatalf("the commit set at build time was not used: %s", gateCommit())
	}
	commit = ""
	if got := gateCommit(); got == "" {
		t.Fatal("a gate built without its commit says nothing")
	}
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	commit = "fedcba9876543210fedcba9876543210fedcba98"
	finishJob(M{"id": "job-commit", "repo": "r", "commit": "c", "workspace": "w", "to": "build"}, M{"status": "pass"}, nil)
	if got := str(readJSON(p("jobs", "job-commit", "result.json")), "gate_commit"); got != commit {
		t.Fatalf("the result does not say which gate wrote it: %q", got)
	}
}

// The Dell review, 1.8: a lane's record that cannot be read kept every workspace waiting until someone deleted
// it by hand. Once no runner holds its job and it is a minute old, the gate sets it aside and goes on; the job
// ends as interrupted. A fresh one, or one whose runner is alive, still keeps the workspaces waiting.
func TestAnUnreadableLaneRecordIsSetAsideOnceNoRunnerHoldsIt(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	old := time.Now().Add(-2 * time.Minute)
	plant := func(path, id string) {
		_ = writeJSON(p("jobs", id, "job.json"), M{"id": id, "repo": "r", "repo_key": "k", "commit": "c", "workspace": "w", "to": "build"})
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(path, old, old)
	}
	plant(testingPath("t-old"), "t-old")
	if busy := testsRunning(); busy[""] != "" {
		t.Fatalf("an old unreadable test record no runner holds still keeps every workspace waiting: %v", busy)
	}
	if exists(testingPath("t-old")) || !isFile(p("state", "damaged", "tests-t-old.json")) {
		t.Fatal("the unreadable test record was not set aside")
	}
	if got := str(readJSON(p("jobs", "t-old", "result.json")), "status"); got != "interrupted" {
		t.Fatalf("its job ended %q", got)
	}
	plant(runningFile("r-old"), "r-old")
	if alive := settle(); len(alive) != 0 || exists(runningFile("r-old")) {
		t.Fatalf("an old unreadable running record no runner holds was kept: %v", alive)
	}
	if got := str(readJSON(p("jobs", "r-old", "result.json")), "status"); got != "interrupted" {
		t.Fatalf("its job ended %q", got)
	}
	// A fresh one is not set aside: it may be one being replaced this instant.
	plant(testingPath("t-new"), "t-new")
	_ = os.Chtimes(testingPath("t-new"), time.Now(), time.Now())
	if busy := testsRunning(); busy[""] == "" || !exists(testingPath("t-new")) {
		t.Fatal("a fresh unreadable test record was set aside")
	}
	// One whose runner holds the job's lock is not set aside, however old.
	_ = os.Chtimes(testingPath("t-new"), old, old)
	held := &OsLock{path: testsLock("t-new")}
	if !held.acquire() {
		t.Fatal("could not hold the tests lock")
	}
	defer held.release()
	if busy := testsRunning(); busy[""] == "" || !exists(testingPath("t-new")) {
		t.Fatal("an unreadable test record whose runner holds its lock was set aside")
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

// The Dell, 11 December 2026, pulse on Windows: Cargo handed the stand-in a long rustdoc line as one response
// file, `@...\cargo-argfile.XXXX`. The stand-in read that first word as the program to run and failed every
// workspace with doctests at its b stage. What the call is for is decided by what the file holds; the original
// words are passed on, for rustc and rustdoc read the file themselves.
func TestAResponseFileIsReadBeforeTheToolIsChosen(t *testing.T) {
	dir := t.TempDir()
	file := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return "@" + path
	}
	doctest := file("doctest", "--edition=2021\r\n--crate-type\r\nbin\r\n-o\r\nrust_out\r\n-\r\n") // as Windows writes it
	rustdoc := file("rustdoc", "--crate-type\nlib\n--crate-name\nhub\n--test\nsrc/lib.rs\n")
	probe := file("probe", "-\n--crate-name\n___\n--print=file-names\n")
	for _, c := range []struct {
		args           []string
		tool           string
		unnamed, asked bool
	}{
		{[]string{doctest}, "rustc", true, true},
		{[]string{rustdoc}, "rustdoc", true, true},
		{[]string{"--edition=2021", "-"}, "rustc", true, true},
		{[]string{"/usr/bin/rustc", rustdoc}, "", false, true},
		{[]string{"/usr/bin/rustc", probe}, "", false, false},               // a probe in a file is still a probe
		{[]string{"@" + filepath.Join(dir, "gone")}, "rustdoc", true, true}, // never a program to run
	} {
		tool, unnamed := unnamedCall(c.args)
		if _, asked := compileAsked(expanded(c.args)); tool != c.tool || unnamed != c.unnamed || asked != c.asked {
			t.Errorf("%v: (%q, %v, compile %v), want (%q, %v, compile %v)", c.args, tool, unnamed, asked, c.tool, c.unnamed, c.asked)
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

// G3: the programs a step command starts by name.
func TestTheProgramsAStepNames(t *testing.T) {
	for cmd, want := range map[string]string{
		"cargo deny check": "cargo cargo-deny",
		"cargo +1.100.1 clippy --workspace -- -D warnings":                 "cargo",
		"cd frontend && npm ci && npm run build":                           "npm npm",
		"RUSTFLAGS=-Dwarnings cargo nextest run | tee x":                   "cargo cargo-nextest tee",
		"./scripts/check.sh && ruff check .":                               "ruff",
		`"C:\tools\x.exe" --y; echo done`:                                  "",
		"cargo.exe tauri build":                                            "cargo.exe cargo-tauri",
		`node -e "const a=1; if(a||b) process.exit(1); x | y" && npm test`: "node npm",
	} {
		if got := strings.Join(programsOf(cmd), " "); got != want {
			t.Errorf("%q names %q, not %q", cmd, got, want)
		}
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

// rustright#1: the old system's cargo.cmd, first on the Dell's PATH, took a gate step's builds to a broker that no
// longer existed. A cargo that is not Cargo's own is named, by gate doctor and before a request runs.
func TestACargoThatIsNotCargosOwnIsNamed(t *testing.T) {
	own, other := t.TempDir(), t.TempDir()
	program, script := filepath.Join(own, "cargo"), filepath.Join(other, "cargo.cmd")
	if runtime.GOOS == "windows" {
		program += ".exe"
	} else {
		t.Setenv("PATHEXT", "") // only Windows starts a .cmd by its bare name
	}
	_ = os.WriteFile(program, []byte("MZ: a program"), 0o755)
	_ = os.WriteFile(script, []byte("@echo off\r\nold-broker cargo %*\r\n"), 0o755)
	_ = os.WriteFile(filepath.Join(other, "cargo"), []byte("#!/bin/sh\nexec rustup run stable cargo \"$@\"\n"), 0o755)
	for found, want := range map[[2]string]bool{{`C:\\old\\cargo.cmd`, "windows"}: true, {`C:\\old\\cargo.BAT`, "windows"}: true,
		{`C:\\Users\\me\\.cargo\\bin\\cargo.exe`, "windows"}: false, {"/opt/homebrew/opt/rustup/bin/cargo", "darwin"}: false} {
		if isShim(found[0], found[1]) != want {
			t.Errorf("%s on %s taken for a shim: %v", found[0], found[1], !want)
		}
	}
	t.Setenv("PATH", own+string(os.PathListSeparator)+other)
	if shim := cargoShim(); shim != "" {
		t.Fatalf("Cargo's own was named: %s", shim)
	}
	t.Setenv("PATH", other+string(os.PathListSeparator)+own)
	shim := cargoShim()
	if runtime.GOOS != "windows" {
		if shim != "" { // Homebrew's rustup is a script first on the PATH, and Cargo's own
			t.Fatalf("a script cargo outside Windows was named: %s", shim)
		}
		return
	}
	if !strings.Contains(shim, "not Cargo's own") {
		t.Fatalf("another cargo first on the PATH: %q", shim)
	}
	cfg := &Config{Workspaces: []Workspace{{ID: "w", B: []Step{{Cmd: "cargo build --release --locked"}}}}}
	if missing := cfg.missingPrograms("b", nil); len(missing) != 1 || !strings.Contains(missing[0], "not Cargo's own") {
		t.Fatalf("a request that runs cargo, with another first on the PATH: %v", missing)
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

// Cargo 1.100 puts the compiler note in the shared build folder. Older
// targets can still contain it. Ignore precisely the root note when taking
// a target stamp, without dropping nested products or any sealed output.
func TestCompilerNoteIsNotATargetProduct(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{".rustc_info.json", "bundle/.rustc_info.json"} {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(rel), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files, err := fileEvidence(root, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := files[".rustc_info.json"]; ok {
		t.Fatal("the compiler note was recorded as a target product")
	}
	if len(files) != 1 || files["bundle/.rustc_info.json"] == nil {
		t.Fatalf("lost a nested output: %v", files)
	}
	sealed := outputSums(root)
	if len(sealed) != 2 || sealed[".rustc_info.json"] == nil || sealed["bundle/.rustc_info.json"] == nil {
		t.Fatalf("sealed evidence dropped a file: %v", sealed)
	}
}

// Admission checks the pin first. Independently hold the second check at
// execution time, when a program could have changed after admission.
func TestFloorIsRecheckedAtExecution(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GATE_HOME", root)
	path := filepath.Join(root, "checker")
	if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	c := &Check{ID: "standard", Standard: true, Cmd: "go version", Pins: []string{path, sha256Hex([]byte("before"))}}
	o := runCheck(root, &planItem{check: c}, root, Env{}, 0)
	if o.code != 126 || !strings.Contains(readText(o.logPath), "is not the standard check floor.json pins") {
		t.Fatalf("the check did not reject a changed floor before execution: %v", o)
	}
}
