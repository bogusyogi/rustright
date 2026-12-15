package e2e_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// From acceptance/test_gate.py (StandInWithRealCargo), ported 11 December 2026: the compiler stand-in and the
// rebuild audit, with real cargo.

type standinBox struct {
	*envBox
	cfg     map[string]any
	wrapper string
}

func newStandinBox(t *testing.T) *standinBox {
	t.Helper()
	b, cfg := twoCrates(t, true)
	s := &standinBox{envBox: b, cfg: cfg, wrapper: filepath.Join(b.home, "bin", "gate-rustc"+exeExt)}
	if !exists(s.wrapper) {
		t.Fatalf("gate standin install left no %s", s.wrapper)
	}
	committed(b, cfg, "workspace")
	return s
}

func (s *standinBox) ws() map[string]any { return mainWorkspace(s.cfg) }

func (s *standinBox) recommit(msg string) string { return committed(s.envBox, s.cfg, msg) }

// cargo runs cargo straight from a shell in the repository, outside the gate.
func (s *standinBox) cargo(env []string, args ...string) (int, string, string) {
	c := exec.Command("cargo", args...)
	c.Dir = s.repo
	c.Env = append(append(s.envList(), "CARGO_TARGET_DIR="+filepath.Join(s.tmp, "direct")), env...)
	var out, errOut bytes.Buffer
	c.Stdout, c.Stderr = &out, &errOut
	_ = c.Run()
	return c.ProcessState.ExitCode(), out.String(), errOut.String()
}

func (s *standinBox) logLines(name string) []string {
	raw, _ := os.ReadFile(filepath.Join(s.home, "logs", name))
	if strings.TrimSpace(string(raw)) == "" {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

func (s *standinBox) noLeaseLeft(t *testing.T) {
	t.Helper()
	if left, _ := os.ReadDir(filepath.Join(s.home, "leases")); len(left) != 0 {
		t.Fatalf("a lease outlived its job: %v", left)
	}
}

// attempt asks for a build and returns how the wait ended and the job's result.
func (s *standinBox) attempt(t *testing.T, to string, extra ...string) (int, map[string]any) {
	t.Helper()
	_, reply := s.runJSON(to, extra...)
	if reply["status"] != "queued" {
		t.Fatalf("the request: %v", reply)
	}
	code, results := s.waitJobs(reply)
	s.noLeaseLeft(t)
	return code, results[0]
}

// build asks for a build that must pass, under the stand-in.
func (s *standinBox) build(t *testing.T, extra ...string) map[string]any {
	t.Helper()
	code, result := s.attempt(t, "build", extra...)
	if code != 0 || result["standin"] != true {
		t.Fatalf("the build: %d %v", code, result)
	}
	return result
}

func (s *standinBox) nothingNoted(t *testing.T) {
	t.Helper()
	if noted := append(s.logLines("cache-alerts.log"), s.logLines("cache-anomalies.jsonl")...); len(noted) != 0 {
		t.Fatalf("the audit noted a rebuild that was right: %v", noted)
	}
}

func (s *standinBox) answeredFromStore(t *testing.T) map[string]any {
	t.Helper()
	code, reply := s.runJSON("build")
	if code != 0 || reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("the same request again ran something: %d %v", code, reply)
	}
	return reply
}

func cacheOf(t *testing.T, result map[string]any, step string) map[string]any {
	t.Helper()
	cache, _ := stepNamed(result, step)["cache"].(map[string]any)
	if cache == nil {
		t.Fatalf("step %s has no audit: %v", step, result)
	}
	return cache
}

func lastStep(result map[string]any) map[string]any {
	steps := result["steps"].([]any)
	return steps[len(steps)-1].(map[string]any)
}

func TestStandInDirectCompilesAreRefusedAndQuestionsStillWork(t *testing.T) {
	s := newStandinBox(t)
	wrapped := []string{"RUSTC_WRAPPER=" + s.wrapper}
	code, _, errOut := s.cargo(wrapped, "build", "--offline")
	if code == 0 || !strings.Contains(errOut, "only allowed inside the gate") {
		t.Fatalf("cargo build straight from a shell: %d %s", code, errOut)
	}
	if lines := s.logLines("refused.log"); len(lines) < 1 || !strings.Contains(strings.Join(lines, " "), "crate=core_lib") {
		t.Fatalf("the refusal log: %v", lines)
	}
	for _, args := range [][]string{{"metadata", "--format-version", "1", "--offline"}, {"tree", "--offline"}} {
		if code, _, errOut := s.cargo(wrapped, args...); code != 0 {
			t.Fatalf("cargo %v, which compiles nothing: %d %s", args, code, errOut)
		}
	}
	// a lease nobody issued does not help
	if code, _, _ := s.cargo(append(wrapped, "GATE_LEASE="+strings.Repeat("ab", 16)), "build", "--offline"); code == 0 {
		t.Fatal("a made-up lease let a compile through")
	}
}

func TestStandInBlockingWorksThroughCargoConfigAloneAndCanBeUndone(t *testing.T) {
	s := newStandinBox(t)
	if _, set := s.env["RUSTUP_HOME"]; !set {
		home, _ := os.UserHomeDir()
		s.env["RUSTUP_HOME"] = filepath.Join(home, ".rustup")
	}
	config := func() string {
		raw, _ := os.ReadFile(filepath.Join(s.cargoHome, "config.toml"))
		return string(raw)
	}
	if code, _, errOut := s.cargo(nil, "build", "--offline"); code != 0 {
		t.Fatalf("cargo build before anything is blocked: %d %s", code, errOut)
	}
	if code, out, errOut := s.gate("standin", "block"); code != 0 || !strings.Contains(config(), "rustc-wrapper") {
		t.Fatalf("gate standin block: %d %s%s\n%s", code, out, errOut, config())
	}
	s.write("core/src/lib.rs", "pub fn two() -> u32 {\n    1 + 1\n}\n")
	if code, _, errOut := s.cargo(nil, "build", "--offline"); code == 0 || !strings.Contains(errOut, "only allowed inside the gate") {
		t.Fatalf("cargo build once blocked: %d %s", code, errOut)
	}
	if code, out, errOut := s.gate("standin", "unblock"); code != 0 || strings.Contains(config(), "rustc-wrapper") {
		t.Fatalf("gate standin unblock: %d %s%s\n%s", code, out, errOut, config())
	}
	if code, _, errOut := s.cargo(nil, "build", "--offline"); code != 0 {
		t.Fatalf("cargo build once unblocked: %d %s", code, errOut)
	}
}

func TestStandInAClassACheckThatCompilesIsRefused(t *testing.T) {
	s := newStandinBox(t)
	s.cfg["checks"] = append(s.cfg["checks"].([]any), map[string]any{"id": "sneaky", "cmd": "cargo check --workspace --offline"})
	s.recommit("a check that compiles")
	s.startService("serve")
	code, reply := s.runJSON("check")
	checks, _ := classA(reply)
	var failed []map[string]any
	for _, c := range checks {
		if c["status"] == "fail" {
			failed = append(failed, c)
		}
	}
	if code != 1 || reply["status"] != "class-a-failed" || len(failed) != 1 || failed[0]["id"] != "sneaky" || !strings.Contains(failed[0]["tail"].(string), "must not compile") {
		t.Fatalf("a Class A check that compiles: %d %v", code, reply)
	}
}

func TestStandInACommentInADependencyRebuildsItsDependentsInAnIncrementalBuild(t *testing.T) {
	// Found on the real RustRight workspace. In an incremental build the compiler leaves a crate's metadata
	// file untouched when a recompile gives the same bytes, so the crates that depend on it looked unaccounted
	// for. The release profile is incremental only when the workspace says so, as here.
	s := newStandinBox(t)
	s.write("Cargo.toml", "[workspace]\nmembers = [\"core\", \"app\", \"mid\"]\nresolver = \"2\"\n\n[profile.release]\nincremental = true\n")
	s.write("mid/Cargo.toml", "[package]\nname = \"mid\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\ncore_lib = { path = \"../core\" }\n")
	s.write("mid/src/lib.rs", "pub fn three() -> u32 {\n    core_lib::two() + 1\n}\n")
	cargoIn(s.envBox, s.repo, "generate-lockfile", "--offline")
	s.ws()["reads"] = append(s.ws()["reads"].([]any), "mid")
	s.ws()["b"] = []any{"cargo build --workspace --locked --release"}
	s.recommit("an incremental build")
	s.startServices()
	s.build(t)
	s.write("core/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n// a comment\n")
	s.commit("a comment only")
	found := cacheOf(t, s.build(t), "b:1")
	if _, noted := found["unexpected"]; found["compiled"].(float64) != 3 || found["reused"].(float64) != 0 || noted {
		t.Fatalf("after a comment in a dependency: %v", found)
	}
	s.nothingNoted(t)
}

func TestStandInAScriptCannotBuildAnotherProfile(t *testing.T) {
	// The review's P0: the release-only rule on the real compiler call.
	s := newStandinBox(t)
	s.ws()["b"] = []any{stepCmd("run", "cargo", "check", "--workspace", "--locked")}
	s.recommit("a script that builds the dev profile")
	s.startServices()
	code, result := s.attempt(t, "b")
	if code != 1 || result["status"] != "fail" || !strings.Contains(lastStep(result)["tail"].(string), "only the release profile is built") {
		t.Fatalf("a script that builds the dev profile: %d %v", code, result)
	}
	if built, _ := filepath.Glob(filepath.Join(result["target"].(string), "debug", "deps", "*.rmeta")); len(built) != 0 {
		t.Fatalf("the dev profile was compiled: %v", built)
	}
}

// G9, 11 December: a call that names no compiler first (as rustdoc is started, and as a response file is handed
// over) was passed on once leased, its profile and folder unread. It is held to the same rule as any other.
func TestStandInACallThatNamesNoCompilerCannotBuildAnotherProfile(t *testing.T) {
	s := newStandinBox(t)
	call := `"$RUSTDOC" --crate-name core_lib --edition 2021 --crate-type lib core/src/lib.rs --out-dir "$CARGO_TARGET_DIR/debug/deps"`
	if runtime.GOOS == "windows" {
		call = `"%RUSTDOC%" --crate-name core_lib --edition 2021 --crate-type lib core/src/lib.rs --out-dir "%CARGO_TARGET_DIR%\debug\deps"`
	}
	s.ws()["b"] = []any{call}
	s.recommit("a call that names no compiler, into the dev profile's folder")
	s.startServices()
	code, result := s.attempt(t, "b")
	if code != 1 || result["status"] != "fail" || !strings.Contains(lastStep(result)["tail"].(string), "only the release profile is built") {
		t.Fatalf("an unnamed call into the dev profile: %d %v", code, result)
	}
}

func TestStandInATestStepThatCompilesRustIsRefused(t *testing.T) {
	// Contract: test binaries are compiled under the allowance; the test lane runs without compile capacity.
	// The b step only checks, so a test step's `cargo build` must compile, and is refused.
	s := newStandinBox(t)
	s.ws()["tests"] = []any{"cargo build --workspace --locked --release"}
	s.recommit("a test step that compiles")
	s.startServices()
	code, result := s.attempt(t, "b")
	last := lastStep(result)
	if code != 1 || result["status"] != "fail" || last["name"] != "test:1" || last["status"] != "fail" ||
		!strings.Contains(last["tail"].(string), "this test step tried to compile Rust") {
		t.Fatalf("a test step that compiles: %d %v", code, result)
	}
	if lines := strings.Join(s.logLines("refused.log"), " "); !strings.Contains(lines, "lane=test") {
		t.Fatalf("the refusal log: %s", lines)
	}
	if exists(filepath.Join(result["target"].(string), "release", "app"+exeExt)) {
		t.Fatal("the test step's build made the binary")
	}
}

func TestStandInADoctestCompilesOnlyWhereCompilingIsAllowed(t *testing.T) {
	// `cargo test --no-run` builds no doctest, and rustdoc compiles one itself: no compiler is started for it.
	// Under the stand-in, a test step that reaches a doctest is refused; a 'b' step runs it.
	s := newStandinBox(t)
	s.write("core/src/lib.rs", "/// ```\n/// assert_eq!(core_lib::two(), 2);\n/// ```\npub fn two() -> u32 {\n    2\n}\n")
	s.ws()["b"] = []any{"cargo test --workspace --locked --release --no-run"}
	s.ws()["tests"] = []any{"cargo test --workspace --locked --release"}
	s.recommit("a doctest left to the test step")
	s.startServices()
	code, result := s.attempt(t, "b")
	last := lastStep(result)
	if code != 1 || result["status"] != "fail" || last["name"] != "test:1" || last["status"] != "fail" ||
		!strings.Contains(last["tail"].(string), "this test step tried to compile Rust") {
		t.Fatalf("a doctest reached in the test step: %d %v", code, result)
	}
	if lines := strings.Join(s.logLines("refused.log"), " "); !strings.Contains(lines, "crate=core_lib  package=core_lib  lane=test") {
		t.Fatalf("the refusal log: %s", lines)
	}
	s.ws()["b"] = append(s.ws()["b"].([]any), "cargo test --workspace --locked --release --doc")
	s.ws()["tests"] = []any{"cargo test --workspace --locked --release --lib --bins --tests"}
	s.recommit("the doctest runs where compiling is allowed")
	code, result = s.attempt(t, "b")
	if code != 0 {
		t.Fatalf("the doctest in a b step: %v", result)
	}
	if log, _ := os.ReadFile(stepNamed(result, "b:2")["log"].(string)); !strings.Contains(string(log), "1 passed") {
		t.Fatalf("the doctest did not run:\n%s", log)
	}
	// and the gate's own check of the docs still answers: probes pass
	if lines := strings.Join(s.logLines("refused.log"), " "); strings.Contains(lines, "lane=build") {
		t.Fatalf("a compile was refused in the build lane: %s", lines)
	}
}

func TestStandInABuildForANamedTargetGoesThroughAndRebuildsOnlyWhatChanged(t *testing.T) {
	// Release profile only: `--target <triple>` puts it under <target>/<triple>/release, which is still the
	// release profile.
	s := newStandinBox(t)
	said, err := exec.Command("rustc", "-vV").Output()
	triple := ""
	for _, line := range strings.Split(string(said), "\n") {
		if strings.HasPrefix(line, "host:") {
			triple = strings.TrimSpace(strings.TrimPrefix(line, "host:"))
		}
	}
	if err != nil || triple == "" {
		t.Fatalf("rustc -vV: %v\n%s", err, said)
	}
	s.ws()["build"] = []any{"cargo build --workspace --locked --release --target " + triple}
	s.recommit("a build for a named target")
	s.startServices()
	if result := s.build(t); !exists(filepath.Join(result["target"].(string), triple, "release", "app"+exeExt)) {
		t.Fatalf("no binary under %s/release", triple)
	}
	s.write("core/src/lib.rs", "pub fn two() -> u32 {\n    1 + 1\n}\n")
	s.commit("an edit")
	log, _ := os.ReadFile(stepNamed(s.build(t), "build:1")["log"].(string))
	if !strings.Contains(string(log), "core_lib") || len(s.logLines("refused.log")) != 0 {
		t.Fatalf("after an edit: refused %v\n%s", s.logLines("refused.log"), log)
	}
}

func TestStandInAWarmRepeatCompilesNothingAfterCargoCopiesAnExampleAgain(t *testing.T) {
	// rustright#5, 9 December 2026 (RightKit run 48146691818): Cargo copies each example from deps to
	// release/examples, and any later cargo command, a fresh one in the test lane included, copies its own
	// variant there again. The gate had stamped that copy, so the warm repeat found the target changed and ran
	// every step again.
	if runtime.GOOS == "windows" {
		// For MSVC, Cargo names a path package's executables without its hash, so deps holds one variant of
		// an example, not two: another variant is compiled (and the test lane refused), never just copied.
		t.Skip("on Windows Cargo keeps one variant of an example")
	}
	s := newStandinBox(t)
	s.write("app/Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[features]\nextra = []\n\n[dependencies]\ncore_lib = { path = \"../core\" }\n")
	// a library with no doctests says so: rustdoc is then not run in the test lane
	s.write("core/Cargo.toml", "[package]\nname = \"core_lib\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[lib]\ndoctest = false\n")
	s.write("app/examples/demo.rs", "fn main() {\n    println!(\"{}\", cfg!(feature = \"extra\"));\n}\n")
	s.ws()["build"] = []any{"cargo test --workspace --locked --release --no-run", "cargo build --workspace --locked --release --examples --features app/extra"}
	s.ws()["tests"] = []any{"cargo test --workspace --locked --release"}
	s.recommit("an example built two ways")
	s.startServices()
	first := s.build(t)
	demo, err := exec.Command(filepath.Join(first["target"].(string), "release", "examples", "demo"+exeExt)).Output()
	if first["status"] != "pass" || err != nil || strings.TrimSpace(string(demo)) != "false" {
		t.Fatalf("the test lane did not copy its own variant over the example: %q %v; %v", demo, err, first["status"])
	}
	if reply := s.answeredFromStore(t); fmt.Sprint(reply["cached"]) != "[main]" {
		t.Fatalf("the warm repeat: %v", reply)
	}
}

func TestStandInATimingsReportWrittenByTheTestsDoesNotRerunTheBuild(t *testing.T) {
	// `--timings` writes Cargo's report into the target at the end of each cargo command, the test step's too,
	// after the build was recorded. It is Cargo's report, not a product: the same request runs nothing again.
	s := newStandinBox(t)
	s.ws()["b"] = []any{"cargo test --workspace --locked --release --no-run --timings"}
	s.ws()["tests"] = []any{"cargo test --workspace --locked --release --lib --bins --tests --timings"}
	s.recommit("timings in the b step and the tests")
	s.startServices()
	if first := s.build(t); first["status"] != "pass" || !exists(filepath.Join(first["target"].(string), "cargo-timings")) {
		t.Fatalf("the first build: %v", first)
	}
	s.answeredFromStore(t)
}

func TestStandInClippyAsTheLastCompileStepDoesNotRerunTheBuild(t *testing.T) {
	// Cargo notes the compiler it was last run with in .rustc_info.json: clippy, then the test step's plain
	// cargo, each write it again.
	s := newStandinBox(t)
	s.ws()["build"] = []any{"cargo test --workspace --locked --release --no-run", "cargo clippy --workspace --all-targets --locked --release -- -D warnings"}
	s.ws()["tests"] = []any{"cargo test --workspace --locked --release --lib --bins --tests"}
	s.recommit("clippy last")
	s.startServices()
	// Since Revision 3 Cargo keeps that note in the machine's build folder, not in the workspace's outputs.
	if first := s.build(t); first["status"] != "pass" || !exists(filepath.Join(s.buildDir(), ".rustc_info.json")) {
		t.Fatalf("the first build: %v", first)
	}
	s.answeredFromStore(t)
}

func TestStandInDebugInfoSplitOutOfTheBinariesDoesNotRerunTheBuild(t *testing.T) {
	// A release profile that keeps debug info beside the binaries: .dSYM bundles on macOS, .dwp files
	// elsewhere. The same request runs nothing.
	s := newStandinBox(t)
	manifest, _ := os.ReadFile(filepath.Join(s.repo, "Cargo.toml"))
	s.write("Cargo.toml", string(manifest)+"\n[profile.release]\ndebug = true\nsplit-debuginfo = \"packed\"\n")
	s.ws()["build"] = []any{"cargo build --workspace --locked --release --all-targets", "cargo test --workspace --locked --release --no-run"}
	s.ws()["tests"] = []any{"cargo test --workspace --locked --release --lib --bins --tests"}
	s.recommit("debug info split out")
	s.startServices()
	first := s.build(t)
	entries, _ := os.ReadDir(filepath.Join(first["target"].(string), "release"))
	var names, split []string
	for _, e := range entries {
		names = append(names, e.Name())
		if ext := filepath.Ext(e.Name()); ext == ".dSYM" || ext == ".dwp" || ext == ".pdb" {
			split = append(split, e.Name())
		}
	}
	if first["status"] != "pass" || len(split) == 0 {
		t.Fatalf("no debug info was split out: %v", names)
	}
	s.answeredFromStore(t)
}

func TestStandInAChangedFeatureListIsNotCalledUnexpected(t *testing.T) {
	// One crate's manifest can make another rebuild under new settings with no source change. That is
	// expected, so nothing is checked.
	s := newStandinBox(t)
	s.write("core/Cargo.toml", "[package]\nname = \"core_lib\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[features]\nextra = []\n")
	s.commit("a feature nobody turns on yet")
	s.startServices()
	s.build(t)
	s.write("app/Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\ncore_lib = { path = \"../core\", features = [\"extra\"] }\n")
	s.commit("app turns the feature on")
	found := cacheOf(t, s.build(t), "build:1")
	if note, _ := found["note"].(string); found["compiled"].(float64) != 2 || found["reused"].(float64) != 0 || !strings.Contains(note, "not checked") {
		t.Fatalf("after a feature list changed: %v", found)
	}
	s.nothingNoted(t)
}

func TestStandInWhatShouldRebuildDoesAndIsNeverRefused(t *testing.T) {
	// Adrian's rule: two crates changed that others depend on, those rebuild; that is right and must never be
	// flagged.
	requireCargo(t)
	b := newBox(t)
	if code, out, errOut := b.gate("standin", "install"); code != 0 {
		t.Fatalf("gate standin install: %d %s%s", code, out, errOut)
	}
	s := &standinBox{envBox: b}
	b.write("Cargo.toml", "[workspace]\nmembers = [\"base\", \"mid\", \"top\", \"lone\", \"gen\"]\nresolver = \"2\"\n")
	crate := func(name, body, deps, extra string) {
		b.write(name+"/Cargo.toml", "[package]\nname = \""+name+"\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"+extra+"\n[dependencies]\n"+deps)
		b.write(name+"/src/lib.rs", body)
	}
	crate("base", "pub fn one() -> u32 {\n    1\n}\n", "", "")
	crate("mid", "pub fn two() -> u32 {\n    base::one() + 1\n}\n", "base = { path = \"../base\" }\n", "")
	crate("top", "pub fn three() -> u32 {\n    mid::two() + 1\n}\n", "mid = { path = \"../mid\" }\n", "")
	crate("lone", "pub fn zero() -> u32 {\n    0\n}\n", "", "")
	crate("gen", "pub const DATA: &str = include_str!(\"../../shared/data.txt\");\n", "", "build = \"build.rs\"\n")
	b.write("gen/build.rs", "fn main() {\n    println!(\"cargo:rerun-if-changed=../shared/data.txt\");\n}\n")
	b.write("shared/data.txt", "one\n")
	b.write("README.md", "read me\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "manifest", "reads": []string{"Cargo.toml"}, "cmd": stepCmd("needs", "Cargo.toml")}},
		"workspaces": []map[string]any{{"id": "main", "dir": ".",
			"reads": []string{"base", "mid", "top", "lone", "gen", "shared", "README.md", "Cargo.toml", "Cargo.lock"},
			"b":     []string{"cargo check --workspace --locked --release", "cargo test --workspace --locked --release --no-run"},
			"build": []string{"cargo build --workspace --locked --release"}}}})
	first := b.commit("workspace")
	b.startServices()
	var seen []string
	built := func(extra ...string) {
		t.Helper()
		result := s.build(t, extra...)
		line := ""
		for _, step := range []string{"b:1", "b:2", "build:1"} {
			cache := cacheOf(t, result, step)
			line += fmt.Sprintf("%s (%v, %v) ", step, cache["compiled"], cache["reused"])
		}
		seen = append(seen, strings.TrimSpace(line))
	}
	built()
	b.write("base/src/lib.rs", "pub fn one() -> u32 {\n    2 - 1\n}\n")
	b.commit("base: mid and top depend on it")
	built()
	// found on the real RustRight workspace: an edit that changes no compiled output still rebuilds the crates
	// that depend on it
	b.write("base/src/lib.rs", "pub fn one() -> u32 {\n    2 - 1\n}\n// a comment\n")
	b.commit("base again: a comment only")
	built()
	b.write("shared/data.txt", "two\n")
	b.commit("a file one crate includes from outside its folder")
	built()
	b.write("README.md", "read me again\n")
	b.commit("no crate reads this")
	built()
	b.write("lone/tests/new.rs", "#[test]\nfn zero() {\n    assert_eq!(lone::zero(), 0);\n}\n")
	b.write("mid/src/lib.rs", "pub fn two() -> u32 {\n    base::one() + 2 - 1\n}\n")
	last := b.commit("a new test target, and mid")
	built()
	built("--commit", first)
	built("--commit", last)
	// build:1 is the same release build the test build (b:2) has just made, so it finds everything fresh.
	// Going back to a commit reruns Class B as well: another commit has rebuilt the target since its pass was
	// stored. On the way back to the last commit b:2 also rebuilds lone's test, which the first commit does not
	// have.
	want := []string{
		"b:1 (5, 0) b:2 (5, 0) build:1 (0, 5)", // cold
		"b:1 (3, 2) b:2 (3, 2) build:1 (0, 5)", // base, and the two that depend on it
		"b:1 (3, 2) b:2 (3, 2) build:1 (0, 5)", // the same three for a comment
		"b:1 (1, 4) b:2 (1, 4) build:1 (0, 5)", // the one crate that includes the file
		"b:1 (0, 5) b:2 (0, 5) build:1 (0, 5)", // a file no crate reads
		"b:1 (2, 3) b:2 (3, 2) build:1 (0, 5)", // mid and top; the test build also has lone's new test
		"b:1 (4, 1) b:2 (4, 1) build:1 (0, 5)", // back to the first commit
		"b:1 (4, 1) b:2 (5, 0) build:1 (0, 5)", // and to the last
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("what each commit compiled and reused:\n%s\nwanted:\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
	s.nothingNoted(t)
}

func TestStandIn100CratesTwoRootsChangedTwentyRebuild(t *testing.T) {
	// From HundredCrates. Adrian's own example, as GPT's native cache witness has it: 100 crates, two changed
	// that twenty depend on. Twenty rebuild. Real cargo, under the stand-in and the rebuild audit.
	requireCargo(t)
	b := newBox(t)
	if code, out, errOut := b.gate("standin", "install"); code != 0 {
		t.Fatalf("gate standin install: %d %s%s", code, out, errOut)
	}
	s := &standinBox{envBox: b}
	var names, quoted []string
	for n := 0; n < 100; n++ {
		names = append(names, fmt.Sprintf("c%03d", n))
		quoted = append(quoted, fmt.Sprintf("%q", names[n]))
	}
	parent := map[string]string{} // each of the two roots has nine dependents
	for n := 2; n < 20; n++ {
		parent[names[n]] = names[(n-2)/9]
	}
	b.write("Cargo.toml", "[workspace]\nmembers = ["+strings.Join(quoted, ", ")+"]\nresolver = \"2\"\n")
	for _, name := range names {
		dep, body := "", "1"
		if root, has := parent[name]; has {
			dep, body = root+" = { path = \"../"+root+"\" }\n", root+"::f() + 1"
		}
		b.write(name+"/Cargo.toml", "[package]\nname = \""+name+"\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\n"+dep)
		b.write(name+"/src/lib.rs", "pub fn f() -> u32 {\n    "+body+"\n}\n")
	}
	b.write("README.md", "one hundred crates\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "main", "dir": ".", "reads": append(append([]string{}, names...), "Cargo.toml", "Cargo.lock", "README.md"),
			"b": []string{"cargo check --workspace --locked --release --offline"}}}})
	b.commit("100 crates")
	b.startServices()
	built := func() string {
		t.Helper()
		_, reply := b.runJSON("b")
		if len(jobIDs(reply)) == 0 {
			return "nothing ran"
		}
		code, results := b.waitJobs(reply)
		if code != 0 {
			t.Fatalf("the build: %v", results)
		}
		found := cacheOf(t, results[0], "b:1")
		if _, noted := found["unexpected"]; noted {
			t.Fatalf("the audit noted a rebuild: %v", found)
		}
		return fmt.Sprintf("(%v, %v)", found["compiled"], found["reused"])
	}
	expect := func(want, when string) {
		t.Helper()
		if got := built(); got != want {
			t.Fatalf("%s: compiled and reused %s, wanted %s", when, got, want)
		}
	}
	expect("(100, 0)", "cold")
	expect("nothing ran", "the identical request")
	b.write("README.md", "a documentation change\n")
	b.commit("docs")
	expect("(0, 100)", "a documentation change")
	for _, root := range names[:2] {
		b.write(root+"/src/lib.rs", "pub fn f() -> u32 {\n    2\n}\n")
	}
	b.commit("two roots")
	expect("(20, 80)", "two roots changed") // the two, and the eighteen that depend on them
	s.nothingNoted(t)
}

func TestStandInOnePassLintsWhileItCompiles(t *testing.T) {
	// One fixture compares actual separate Clippy with one-pass lint/compile
	// for each target category. Each negative plants one independent named
	// diagnostic, so a lib-only lint cannot mask missing examples or benches.
	s := newStandinBox(t)
	if code, _, _ := s.cargo(nil, "clippy", "--version"); code != 0 {
		t.Fatal("required native prerequisite clippy is not installed")
	}
	const lint = "pub fn lint_me(v: &[u8]) -> usize {\n    v.len()\n}\n"
	files := []struct{ kind, path, good string }{
		{"lib", "core/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n\n" + lint},
		{"bin", "app/src/main.rs", "fn main() {\n    assert_eq!(lint_me(&Vec::new()), 0);\n    println!(\"{}\", core_lib::two());\n}\n\n" + lint},
		{"test", "app/tests/independent.rs", "#[test]\nfn works() {\n    assert_eq!(lint_me(&Vec::new()), 0);\n}\n\n" + lint},
		{"example", "app/examples/independent.rs", "fn main() {\n    assert_eq!(lint_me(&Vec::new()), 0);\n}\n\n" + lint},
		{"bench", "app/benches/independent.rs", "fn main() {\n    assert_eq!(lint_me(&Vec::new()), 0);\n}\n\n" + lint},
	}
	for _, file := range files {
		s.write(file.path, file.good)
	}
	manifest, err := os.ReadFile(filepath.Join(s.repo, "app", "Cargo.toml"))
	if err != nil {
		t.Fatal(err)
	}
	s.write("app/Cargo.toml", string(manifest)+"\n[[bench]]\nname = \"independent\"\nharness = false\n")
	const compile = "cargo test --workspace --all-targets --locked --release --no-run --message-format=json"
	configure := func(onePass bool) {
		s.ws()["one_pass"] = onePass
		s.ws()["b"] = []any{compile}
		if !onePass {
			s.ws()["b"] = []any{"cargo clippy --workspace --all-targets --locked --release --message-format=json -- -D warnings", compile}
		}
	}
	s.ws()["build"] = []any{"cargo build --workspace --all-targets --locked --release --message-format=json-render-diagnostics"}
	s.ws()["tests"] = []any{"cargo test --workspace --locked --release --lib --bins --tests"}
	s.startServices()
	// Read machine-readable Cargo output. Failure from another prerequisite
	// is not evidence that the intended Clippy rule ran.
	records := func(result map[string]any) []map[string]any {
		var found []map[string]any
		for _, rawStep := range result["steps"].([]any) {
			step := rawStep.(map[string]any)
			log, _ := step["log"].(string)
			body, _ := os.ReadFile(log)
			for _, line := range strings.Split(string(body), "\n") {
				var record map[string]any
				if json.Unmarshal([]byte(line), &record) == nil && record != nil {
					found = append(found, record)
				}
			}
		}
		return found
	}
	var evidence []map[string]any
	round := 0
	positive := func(onePass bool) {
		configure(onePass)
		// Each valid control is a new source, so it really compiles and tests; identical sources would be reused.
		round++
		s.write("core/src/lib.rs", files[0].good+fmt.Sprintf("\npub const ROUND: u32 = %d;\n", round))
		s.recommit(fmt.Sprintf("all five targets valid, one_pass=%v", onePass))
		result := s.build(t)
		if result["status"] != "pass" || stepNamed(result, "test:1")["status"] != "pass" {
			t.Fatalf("valid all-target control one_pass=%v: %v", onePass, result)
		}
		kinds := map[string]bool{}
		for _, record := range records(result) {
			if record["reason"] == "compiler-artifact" {
				target, _ := record["target"].(map[string]any)
				list, _ := target["kind"].([]any)
				for _, kind := range list {
					if name, ok := kind.(string); ok {
						kinds[name] = true
					}
				}
			}
		}
		for _, file := range files {
			if !kinds[file.kind] {
				t.Fatalf("valid control did not compile %s targets, one_pass=%v: %v", file.kind, onePass, kinds)
			}
		}
		binary := filepath.Join(result["target"].(string), "release", "app"+exeExt)
		command := exec.Command(binary)
		command.Env = s.envList()
		if out, err := command.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "2" {
			t.Fatalf("valid control produced the wrong executable, one_pass=%v: %v %q", onePass, err, out)
		}
		s.answeredFromStore(t)
		evidence = append(evidence, map[string]any{"one_pass": onePass, "positive_target_kinds": kinds})
	}
	positive(false)
	positive(true)
	for _, file := range files {
		s.write(file.path, strings.Replace(file.good, "&[u8]", "&Vec<u8>", 1))
		for _, onePass := range []bool{false, true} {
			configure(onePass)
			s.recommit(fmt.Sprintf("only %s has ptr_arg, one_pass=%v", file.kind, onePass))
			code, result := s.attempt(t, "build")
			matched := false
			for _, record := range records(result) {
				message, _ := record["message"].(map[string]any)
				diagnostic, _ := message["code"].(map[string]any)
				if diagnostic["code"] != "clippy::ptr_arg" {
					continue
				}
				spans, _ := message["spans"].([]any)
				for _, rawSpan := range spans {
					span, _ := rawSpan.(map[string]any)
					path, _ := span["file_name"].(string)
					matched = matched || strings.HasSuffix(filepath.ToSlash(path), file.path)
				}
			}
			if code == 0 || result["status"] != "fail" || !matched {
				t.Fatalf("a clippy lint in a one-pass workspace must match the separate control: target=%s one_pass=%v exit=%d named-diagnostic=%v result=%v", file.kind, onePass, code, matched, result)
			}
			evidence = append(evidence, map[string]any{"one_pass": onePass, "target": file.kind, "path": file.path, "diagnostic": "clippy::ptr_arg", "refused": true})
		}
		s.write(file.path, file.good) // explicitly repair before planting the next target's independent fault
	}
	positive(false)
	positive(true)
	raw, _ := json.MarshalIndent(evidence, "", "  ")
	if err := os.WriteFile(filepath.Join(s.tmp, "one-pass-target-coverage.json"), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	// the switch is in the steps' keys: turned off, the workspace is built the plain way, not answered from the store
	s.ws()["one_pass"] = false
	s.recommit("the plain way again")
	if _, reply := s.runJSON("build"); reply["status"] != "queued" {
		t.Fatalf("with the switch turned off the one-pass build was taken for the plain one: %v", reply)
	} else if code, results := s.waitJobs(reply); code != 0 {
		t.Fatalf("the plain build: %v", results)
	}
	s.ws()["one_pass"] = "yes"
	s.recommit("not a switch")
	if _, reply := s.runJSON("build"); reply["status"] != "bad-config" {
		t.Fatalf("'one_pass' that is not true or false: %v", reply)
	}
}
