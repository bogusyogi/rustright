package e2e_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// stageKey is Legion's repository key (A11): the first 16 hex of the SHA-256 of the git common directory's real path.
func stageKey(t *testing.T, b *envBox) string {
	t.Helper()
	common := b.git("rev-parse", "--path-format=absolute", "--git-common-dir")
	real, err := filepath.EvalSymlinks(common)
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimRight(filepath.ToSlash(real), "/")
	if len(key) > 1 && key[1] == ':' { // the drive letter is lower case in the key
		key = strings.ToLower(key[:1]) + key[1:]
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])[:16]
}

// stageDir is where a commit's stage results are, by the key Legion derives.
func stageDir(t *testing.T, b *envBox, sha string) string {
	t.Helper()
	return filepath.Join(b.home, "results", stageKey(t, b), sha)
}

func readResult(t *testing.T, dir, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name+".json"))
	if err != nil {
		t.Fatalf("no %s.json: %v", name, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s.json is not JSON: %v\n%s", name, err, raw)
	}
	return doc
}

func gateJSON(t *testing.T, b *envBox, args ...string) (int, map[string]any) {
	t.Helper()
	return gateJSONIn(t, b, b.repo, args...)
}

func gateJSONIn(t *testing.T, b *envBox, dir string, args ...string) (int, map[string]any) {
	t.Helper()
	code, out, errOut := b.gateIn(dir, args...)
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("gate %v: not JSON (exit %d): %v\nstdout: %s\nstderr: %s", args, code, err, out, errOut)
	}
	return code, doc
}

func checkRows(doc map[string]any) map[string]map[string]any {
	rows := map[string]map[string]any{}
	for _, c := range doc["checks"].([]any) {
		rows[c.(map[string]any)["id"].(string)] = c.(map[string]any)
	}
	return rows
}

// Stage 1 leaves snapshot.json and preflight.json under Legion's key; no
// service is running.
func TestStagesPreflightWritesTheStageFiles(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "one", "cmd": stepCmd("pass")}}})
	sha := b.commit("a commit that passes preflight")
	code, doc := gateJSON(t, b, "preflight", "--json")
	if code != 0 || doc["status"] != "pass" || doc["schema"] != "rustright.preflight/1" || doc["commit"] != sha {
		t.Fatalf("preflight: %d %v", code, doc)
	}
	tree := b.git("rev-parse", sha+"^{tree}")
	if doc["tree"] != tree {
		t.Fatalf("the tree: %v, not %s", doc["tree"], tree)
	}
	rows := checkRows(doc)
	if rows["one"]["status"] != "pass" || rows["standard"]["status"] != "pass" {
		t.Fatalf("the checks: %v", rows)
	}
	if counts := doc["counts"].(map[string]any); counts["total"] != float64(2) || counts["pass"] != float64(2) || counts["fail"] != float64(0) {
		t.Fatalf("the counts: %v", counts)
	}
	dir := stageDir(t, b, sha)
	if disk := readResult(t, dir, "preflight"); disk["status"] != "pass" || disk["tree"] != tree {
		t.Fatalf("preflight.json: %v", disk)
	}
	snap := readResult(t, dir, "snapshot")
	if snap["schema"] != "rustright.snapshot/1" || snap["commit"] != sha || snap["tree"] != tree || snap["steps_from"] != ".gate.toml" ||
		snap["repo_key"] != stageKey(t, b) || snap["recorded_at"] == "" {
		t.Fatalf("snapshot.json: %v", snap)
	}
	if _, err := os.Stat(filepath.Join(b.home, "verdicts")); err == nil {
		t.Fatalf("the compatibility verdict was written")
	}
	if _, err := os.Stat(filepath.Join(b.home, "state", "gate.alive")); err == nil {
		t.Fatalf("a service was started")
	}
}

// A failed check is exit 1, a commit the gate cannot read is exit 2.
func TestStagesPreflightExitCodes(t *testing.T) {
	b := newBox(t)
	b.write("README.md", "nothing\n")
	b.git("add", "-A")
	b.git("commit", "-q", "-m", "no step list")
	if code, out, _ := b.gate("preflight", "--json"); code != 2 || !strings.Contains(out, "refused") {
		t.Fatalf("no step list: %d %s", code, out)
	}
	if code, _, _ := b.gate("preflight", "--commit", strings.Repeat("0", 40)); code != 2 {
		t.Fatalf("no such commit: %d", code)
	}
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "bad", "cmd": stepCmd("fail", "3")}}})
	sha := b.commit("a failing check")
	code, doc := gateJSON(t, b, "preflight", "--json")
	if code != 1 || doc["status"] != "fail" || checkRows(doc)["bad"]["status"] != "fail" {
		t.Fatalf("a failing check: %d %v", code, doc)
	}
	if disk := readResult(t, stageDir(t, b, sha), "preflight"); disk["status"] != "fail" {
		t.Fatalf("preflight.json: %v", disk)
	}
}

// A second run of the same commit does not run a check that passed.
func TestStagesPreflightWarmRerunSkipsWhatPassed(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "counted", "cmd": stepCmd("check", b.ledger, "counted")}}})
	b.commit("a counted check")
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 || checkRows(doc)["counted"]["cached"] != false {
		t.Fatalf("the first run: %d %v", code, doc)
	}
	code, doc := gateJSON(t, b, "preflight", "--json")
	if code != 0 || checkRows(doc)["counted"]["cached"] != true || doc["status"] != "pass" {
		t.Fatalf("the warm run: %d %v", code, doc)
	}
	if ran := len(b.ledgerEvents("check")); ran != 1 {
		t.Fatalf("the check ran %d times for one commit", ran)
	}
}

// Stage 1 compiles no Rust: a check that tries is stopped by the tripwire, and preflight fails.
func TestStagesPreflightRunsNoRustc(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	b.write("Cargo.toml", "[package]\nname = \"trip\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.writeConfig(map[string]any{"checks": []map[string]any{
		{"id": "builds", "cmd": "cargo build --release --locked --offline", "reads": []string{"src", "Cargo.toml", "Cargo.lock"}}}})
	b.commit("a check that compiles")
	code, doc := gateJSON(t, b, "preflight", "--json")
	row := checkRows(doc)["builds"]
	log, _ := os.ReadFile(row["log"].(string))
	if code != 1 || row["status"] != "fail" || !strings.Contains(string(log), "preflight compiles no Rust") {
		t.Fatalf("a compiling check: %d %v\n%s", code, row, log)
	}
}

// --dry-run prints the resolved plan and makes no home.
func TestStagesPreflightDryRunPrintsThePlanAndMakesNoHome(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "one", "cmd": stepCmd("pass")}}})
	b.commit("a plan")
	if err := os.RemoveAll(b.home); err != nil {
		t.Fatal(err)
	}
	code, plan, _ := b.gate("preflight", "--dry-run")
	if code != 0 {
		t.Fatalf("dry run: %d", code)
	}
	if !strings.Contains(plan, `"id": "one"`) || !strings.Contains(plan, `"steps_from": "commit: .gate.toml"`) {
		t.Fatalf("the dry run is not the plan of the commit:\n%s", plan)
	}
	if _, err := os.Stat(b.home); err == nil {
		t.Fatalf("a dry run made the gate home")
	}
}

// stageBuildBox is a crate whose step list builds, keeps a library, and runs its tests: Stages 2 and 3 on real Cargo.
func stageBuildBox(t *testing.T) *envBox {
	t.Helper()
	requireCargo(t)
	b := newBox(t)
	stage3Repo(b, "assert_eq!(stage3::one(), 1);")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{
			"id": "app", "dir": ".", "reads": []string{"src", "tests", "Cargo.toml", "Cargo.lock"},
			"b":     []string{"cargo test --workspace --locked --release --offline --no-run"},
			"build": []map[string]any{{"cmd": "cargo build --release --locked --offline", "outputs": []string{"release/libstage3.rlib"}}},
			"tests": []string{"cargo test --workspace --locked --release --offline --lib --bins --tests"},
		}},
	})
	b.write("README.md", "docs\n")
	b.commit("a crate that builds and tests")
	return b
}

// cargoCalls puts a cargo in front of the real one that notes each call: the target and build folders it was given,
// and its arguments.
func cargoCalls(t *testing.T, b *envBox) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the cargo shim is a shell script")
	}
	real, err := exec.LookPath("cargo")
	if err != nil {
		t.Fatal(err)
	}
	dir, calls := filepath.Join(b.tmp, "cargo-shim"), filepath.Join(b.tmp, "cargo-calls.log")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho \"$CARGO_TARGET_DIR|$CARGO_BUILD_BUILD_DIR|$*\" >> '" + calls + "'\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "cargo"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	b.env["PATH"] = dir + string(os.PathListSeparator) + b.env["PATH"]
	return calls
}

// compiles are the calls that build: test, build and check, with the folders they were given.
func compiles(calls string) (out []string) {
	raw, _ := os.ReadFile(calls)
	for _, line := range strings.Split(string(raw), "\n") {
		if parts := strings.SplitN(line, "|", 3); len(parts) == 3 {
			if verb, _, _ := strings.Cut(parts[2], " "); verb == "build" || verb == "test" || verb == "check" {
				out = append(out, line)
			}
		}
	}
	return out
}

// Stage 2 is not started on a commit whose preflight failed, and nothing of it is written.
func TestStagesBuildIsRefusedWhenPreflightFails(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "bad", "cmd": stepCmd("fail", "1")}},
		"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src.txt"}, "b": []string{stepCmd("pass")}, "build": []string{stepCmd("check", b.ledger, "built")}}},
	})
	sha := b.commit("a failing check and a build")
	if code, out, errOut := b.gate("build", "--workspace", "app", "--json"); code != 1 || !strings.Contains(out, `"fail"`) {
		t.Fatalf("a build after a failed preflight: %d %s %s", code, out, errOut)
	}
	if built := b.ledgerEvents("check"); len(built) != 0 {
		t.Fatalf("Stage 2 ran after a failed preflight: %v", built)
	}
	for _, name := range []string{"build.json", "test.json"} {
		if _, err := os.Stat(filepath.Join(stageDir(t, b, sha), name)); err == nil {
			t.Fatalf("%s was written", name)
		}
	}
	if disk := readResult(t, stageDir(t, b, sha), "preflight"); disk["status"] != "fail" {
		t.Fatalf("preflight.json: %v", disk)
	}
}

// One Cargo build call for a workspace's build step, in the machine's build folder and the workspace's own target; a
// warm rerun and a README edit compile nothing; the three files and `gate stored` agree.
func TestStagesBuildCompilesOnceAndStoresTheStageFiles(t *testing.T) {
	b := stageBuildBox(t)
	calls := cargoCalls(t, b)
	code, doc := gateJSON(t, b, "build", "--workspace", "app", "--json")
	if code != 0 || doc["status"] != "pass" {
		t.Fatalf("the build: %d %v", code, doc)
	}
	sha := b.git("rev-parse", "HEAD")
	dir := stageDir(t, b, sha)
	build, test := readResult(t, dir, "build"), readResult(t, dir, "test")
	if build["schema"] != "rustright.build/1" || build["status"] != "pass" || test["schema"] != "rustright.test/1" || test["status"] != "pass" {
		t.Fatalf("build.json %v, test.json %v", build, test)
	}
	if build["preflight_digest"] != fileSHA(t, filepath.Join(dir, "preflight.json")) || test["build_digest"] != fileSHA(t, filepath.Join(dir, "build.json")) {
		t.Fatalf("the digests do not chain: %v %v", build["preflight_digest"], test["build_digest"])
	}
	if counts := test["counts"].(map[string]any); counts["total"] != float64(1) || counts["pass"] != float64(1) {
		t.Fatalf("the tests: %v", test)
	}
	steps := build["workspaces"].(map[string]any)["app"].(map[string]any)["steps"].([]any)
	var kept map[string]any
	for _, s := range steps {
		if s.(map[string]any)["name"] == "build:1" {
			kept = s.(map[string]any)["sha256"].(map[string]any)
		}
	}
	if kept["release/libstage3.rlib"] == nil || build["workspaces"].(map[string]any)["app"].(map[string]any)["kind"] != "cargo" {
		t.Fatalf("build:1 stored: %v", steps)
	}
	var builds []string
	for _, call := range compiles(calls) {
		if strings.Contains(call, "|build ") {
			builds = append(builds, call)
		}
	}
	paths := b.buildDir()
	if len(builds) != 1 || !strings.Contains(builds[0], "|"+paths+"|") || !strings.HasPrefix(builds[0], filepath.Join(b.home, "builds")) ||
		!strings.Contains(builds[0], filepath.Join("out", "app")) {
		t.Fatalf("cargo build calls for one build step: %v (shared folder %s)", builds, paths)
	}
	code, out, _ := b.gate("stored", "--to", "build")
	var stored map[string]any
	if err := json.Unmarshal([]byte(out), &stored); err != nil || code != 0 || stored["tests_status"] != "pass" || stored["class_a"] != "pass" ||
		stored["build_digest"] != test["build_digest"] || stored["test_digest"] != fileSHA(t, filepath.Join(dir, "test.json")) ||
		stored["preflight_digest"] != build["preflight_digest"] || stored["commit"] != sha || stored["tree"] != build["tree"] {
		t.Fatalf("gate stored: %d %s", code, out)
	}
	before := len(compiles(calls))
	if code, _ := gateJSON(t, b, "build", "--workspace", "app", "--json"); code != 0 || len(compiles(calls)) != before {
		t.Fatalf("a warm rerun compiled: %v", compiles(calls)[before:])
	}
	b.write("README.md", "docs, edited\n")
	b.commit("a README edit")
	if code, _ := gateJSON(t, b, "build", "--workspace", "app", "--json"); code != 0 || len(compiles(calls)) != before {
		t.Fatalf("a README edit compiled: %v", compiles(calls)[before:])
	}
}

func fileSHA(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// `gate stored` refuses, with exit 2, a commit whose test.json lacks a passing outcome for a required test: one that
// failed, is pending or cancelled, or has no row at all (OD-10).
func TestStagesBuildStoredRefusesAnIncompleteTestRecord(t *testing.T) {
	b := stageBuildBox(t)
	if code, doc := gateJSON(t, b, "build", "--workspace", "app", "--json"); code != 0 {
		t.Fatalf("the build: %d %v", code, doc)
	}
	path := filepath.Join(stageDir(t, b, b.git("rev-parse", "HEAD")), "test.json")
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"fail", "pending", "cancelled", "missing"} {
		var doc map[string]any
		_ = json.Unmarshal(good, &doc)
		rows := doc["outcomes"].([]any)
		if status == "missing" {
			rows = nil // no row at all: a test that printed nothing leaves no line to find
		} else {
			rows[0].(map[string]any)["status"] = status
		}
		doc["outcomes"] = rows
		raw, _ := json.Marshal(doc)
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		code, out, _ := b.gate("stored", "--to", "build")
		var stored map[string]any
		_ = json.Unmarshal([]byte(out), &stored)
		if code != 2 || stored["tests_status"] != status {
			t.Fatalf("%s: gate stored exited %d, tests_status %v", status, code, stored["tests_status"])
		}
	}
}

// A second repository's compile waits for the first's, and starts when the first leaves the compile lane for its tests:
// its Stage 2 overlaps the first's Stage 3.
func TestStagesBuildTwoRepositoriesTakeTurnsInTheLaneAndTestsOverlap(t *testing.T) {
	b := newBox(t)
	holdBuild, holdTests := b.held(filepath.Join(b.tmp, "hold-build")), b.held(filepath.Join(b.tmp, "hold-tests"))
	cfg := func(label, hold string, tests string) map[string]any {
		return map[string]any{
			"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
			"workspaces": []map[string]any{{"id": "ws", "dir": ".", "kind": "cargo", "reads": []string{"src.txt"}, "b": []string{stepCmd("pass")},
				"build": []string{stepCmd("step", b.ledger, label+"-build", "src.txt", "0") + " && " + stepCmd("hold", hold)},
				"tests": []string{tests}}},
		}
	}
	b.write("src.txt", "a\n")
	standardStub(b.write)
	b.writeConfig(cfg("A", holdBuild, stepCmd("step", b.ledger, "A-test", "src.txt", "0")+" && "+stepCmd("hold", holdTests)))
	b.commit("first repository")
	other := filepath.Join(b.tmp, "repo-b")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(other, ".gate.toml"), []byte(planTOML(t, cfg("B", filepath.Join(b.tmp, "no-hold"), stepCmd("pass")))), 0o644)
	_ = os.WriteFile(filepath.Join(other, "src.txt"), []byte("b\n"), 0o644)
	standardStub(func(rel, text string) { _ = os.WriteFile(filepath.Join(other, rel), []byte(text), 0o644) })
	// B's build step must not hold: it names a file that is never there, which `hold` treats as released.
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.email", "e2e@orthic.local"}, {"config", "user.name", "E2E"}, {"config", "commit.gpgsign", "false"}, {"add", "-A"}, {"commit", "-q", "-m", "second repository"}} {
		b.gitIn(other, args...)
	}
	start := func(dir string) *exec.Cmd {
		c := exec.Command(b.bin, "build", "--workspace", "ws", "--json")
		c.Dir, c.Env = dir, b.envList()
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		return c
	}
	seen := func(label string) bool {
		for _, ev := range b.ledgerEvents("") {
			if ev["label"] == label {
				return true
			}
		}
		return false
	}
	waitFor := func(label string) {
		for end := time.Now().Add(60 * time.Second); !seen(label); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s never ran", label)
			}
		}
	}
	first := start(b.repo)
	waitFor("A-build")
	second := start(other)
	time.Sleep(1500 * time.Millisecond)
	if seen("B-build") {
		t.Fatal("the second repository compiled while the first held the compile lane")
	}
	_ = os.Remove(holdBuild) // A's compile ends, and the lane is given back before its tests
	waitFor("A-test")
	waitFor("B-build")
	if _, err := os.Stat(holdTests); err != nil {
		t.Fatal("A's tests ended before B compiled")
	}
	_ = os.Remove(holdTests)
	for name, c := range map[string]*exec.Cmd{"first": first, "second": second} {
		if err := c.Wait(); err != nil {
			t.Fatalf("the %s build: %v", name, err)
		}
	}
}

// Adrian, 22 December 2026: a preflight compiles nothing, so it never waits for a build, one of its own repository included.
func TestStagesPreflightNeverWaitsForABuildOfItsRepository(t *testing.T) {
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "hold-build"))
	b.write("src.txt", "a\n")
	standardStub(b.write)
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "kind": "cargo", "reads": []string{"src.txt"}, "b": []string{stepCmd("pass")},
			"build": []string{stepCmd("step", b.ledger, "build", "src.txt", "0") + " && " + stepCmd("hold", hold)},
			"tests": []string{stepCmd("pass")}}},
	})
	b.commit("built")
	build := exec.Command(b.bin, "build", "--workspace", "ws", "--json")
	build.Dir, build.Env = b.repo, b.envList()
	if err := build.Start(); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(60 * time.Second); len(b.ledgerEvents("")) == 0; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the build never ran")
		}
	}
	b.write("src.txt", "b\n")
	b.commit("checked while the first commit builds")
	checked := make(chan error, 1)
	preflight := exec.Command(b.bin, "preflight", ".", "--json")
	preflight.Dir, preflight.Env = b.repo, b.envList()
	if err := preflight.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { checked <- preflight.Wait() }()
	select {
	case err := <-checked:
		if err != nil {
			t.Errorf("the preflight: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Error("the preflight waited for a build of its repository")
	}
	_ = os.Remove(hold)
	if err := build.Wait(); err != nil {
		t.Errorf("the build beside a preflight: %v", err)
	}
	if t.Failed() {
		_ = preflight.Process.Kill()
	}
}

// fetch and lock answer in this process when no service is running.
func TestStagesBuildFetchAndLockNeedNoService(t *testing.T) {
	requireCargo(t)
	b := stageBuildBox(t)
	if code, out, errOut := b.gate("fetch", "--json"); code != 0 {
		t.Fatalf("gate fetch: %d %s %s", code, out, errOut)
	}
	if code, out, errOut := b.gate("lock", "--offline", "--json"); code != 0 {
		t.Fatalf("gate lock: %d %s %s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(b.home, "state", "gate.alive")); err == nil {
		t.Fatalf("a service was running")
	}
}

// standardStub is the files that make a root-level Cargo workspace meet the standard, for a test whose steps need
// the Cargo compile lane and no crate.
func standardStub(write func(rel, content string)) {
	write("Cargo.toml", "[package]\nname = \"stub\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[profile.release]\nstrip = \"symbols\"\n")
	write("Cargo.lock", "version = 4\n\n[[package]]\nname = \"stub\"\nversion = \"0.1.0\"\n")
	write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
}
