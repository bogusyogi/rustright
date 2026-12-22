package e2e_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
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
	setting := either(runtime.GOOS == "windows", "", `TAURI_CONFIG='{"bundle":{"externalBin":null}}' `) // as a Tauri app has it
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{
			"id": "app", "dir": ".", "reads": []string{"src", "tests", "Cargo.toml", "Cargo.lock"},
			"b":     []string{setting + "cargo test --workspace --locked --release --offline --no-run"},
			"build": []map[string]any{{"cmd": "cargo build --release --locked --offline", "outputs": []string{"release/libstage3.rlib"}}},
			"tests": []string{setting + "cargo test --workspace --locked --release --offline --lib --bins --tests"},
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
	if kept["release/"+b.ownCrate("libstage3")+".rlib"] == nil || build["workspaces"].(map[string]any)["app"].(map[string]any)["kind"] != "cargo" {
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
	if tests := slices.DeleteFunc(compiles(calls), func(c string) bool { return !strings.Contains(c, "|test ") || strings.Contains(c, " --doc") }); len(tests) != 1 {
		t.Fatalf("the test step compiled again instead of running what b:1 built: %v", tests)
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
	cargoHome, link := b.env["CARGO_HOME"], filepath.Join(b.tmp, "cargo-home-link") // another Claude profile's spelling of the same folder
	if err := os.Symlink(cargoHome, link); err != nil {
		t.Fatal(err)
	}
	b.env["CARGO_HOME"] = link
	if code, _ := gateJSON(t, b, "build", "--workspace", "app", "--json"); code != 0 || len(compiles(calls)) != before {
		t.Fatalf("another spelling of the Cargo home compiled: %v", compiles(calls)[before:])
	}
	// The push hook asks from another profile, whose home links here and with no Cargo or rustup variable set: the commit is as
	// built there as here (ViewRight's push, refused twice on 22 December 2026).
	if runtime.GOOS != "windows" {
		here := maps.Clone(b.env)
		b.env["HOME"] = filepath.Join(b.tmp, "other-profile")
		for name, folder := range map[string]string{".cargo": cargoHome, ".rustup": here["RUSTUP_HOME"]} {
			if err := errors.Join(os.MkdirAll(b.env["HOME"], 0o755), os.Symlink(folder, filepath.Join(b.env["HOME"], name))); err != nil {
				t.Fatal(err)
			}
		}
		delete(b.env, "CARGO_HOME")
		delete(b.env, "RUSTUP_HOME")
		code, doc := gateJSON(t, b, "stored", "--to", "build")
		app := doc["workspaces"].(map[string]any)["app"].(map[string]any)
		if missing, _ := app["not_stored"].([]any); code != 0 || len(missing) > 0 {
			t.Fatalf("gate stored from another profile: %d %v", code, app)
		}
		b.env = here
	}
	b.write("src/lib.rs", "//! edited\n"+readText(t, filepath.Join(b.repo, "src", "lib.rs")))
	b.commit("a source edit")
	if code, out, _ := b.gate("build", "--workspace", "app"); code != 0 || !strings.Contains(out, "crates: 1 built, 0 reused (0%)") {
		t.Fatalf("a build does not say what it built and reused: %d %s", code, out)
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

// What one Claude profile compiled, another reuses: only the edited crate is built again.
func TestStagesBuildReusesWhatAnotherProfileCompiled(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	b.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"base\", \"app\"]\n")
	b.write("base/Cargo.toml", "[package]\nname = \"gate_toy_base\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("base/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.write("app/Cargo.toml", "[package]\nname = \"gate_toy_top\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\ngate_toy_base = { path = \"../base\" }\n")
	app := "pub fn two() -> u32 {\n    gate_toy_base::one() + 1\n}\n"
	b.write("app/src/lib.rs", app)
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "app", "dir": ".", "kind": "cargo", "b": []string{stepCmd("pass")}, "build": []string{"cargo build --release --locked --offline --workspace"}}}})
	b.commit("two crates")
	build := func(profile, want string) {
		c := exec.Command(b.bin, "build", "--workspace", "app")
		c.Dir, c.Env = b.repo, b.asProfile(profile)
		if out, err := c.CombinedOutput(); err != nil || !strings.Contains(string(out), want) {
			t.Fatalf("profile %s: %v, want %q in\n%s", profile, err, want, out)
		}
		if own := filepath.Join(b.tmp, "profile-"+profile, "cache"); exists(own) {
			t.Fatalf("profile %s has a build folder of its own: %s", profile, own)
		}
	}
	build("one", "crates: 2 built, 0 reused (0%)")
	// A pass is the commit's, whichever profile asks: a push hook with another HOME was told "no stored passing build", and the same commit was built again.
	c := exec.Command(b.bin, "stored", "--to", "build")
	c.Dir, c.Env = b.repo, b.asProfile("two")
	if out, err := c.CombinedOutput(); err != nil || !strings.Contains(string(out), `"not_stored": []`) {
		t.Fatalf("what profile one built is not stored for profile two: %v\n%s", err, out)
	}
	build("two", "cached   build:1")
	b.write("app/src/lib.rs", "//! edited\n"+app)
	b.commit("an edit")
	build("two", "crates: 1 built, 1 reused (50%)")
}

// A second repository's compile waits for the first's, and starts when the first leaves the compile lane for its tests:
// its Stage 2 overlaps the first's Stage 3.
func TestStagesBuildTwoRepositoriesTakeTurnsInTheLaneAndTestsOverlap(t *testing.T) {
	b := newBox(t)
	holdBuild, holdTests := b.held(filepath.Join(b.tmp, "hold-build")), b.held(filepath.Join(b.tmp, "hold-tests"))
	holdChecks := filepath.Join(b.tmp, "hold-checks") // not there yet: no check holds
	cfg := func(label, hold string, tests string) map[string]any {
		return map[string]any{
			"checks": []map[string]any{{"id": "ok", "reads": []string{"src.txt"}, "cmd": stepCmd("step", b.ledger, label+"-check", "src.txt", "0") + " && " + stepCmd("hold", holdChecks)}},
			"workspaces": []map[string]any{{"id": "ws", "dir": ".", "kind": "cargo", "reads": []string{"src.txt"}, "b": []string{stepCmd("pass", "cargo")},
				"build": []string{stepCmd("step", b.ledger, label+"-build", "src.txt", "0") + " && " + stepCmd("hold", hold)},
				"tests": []string{tests}},
				{"id": "more", "dir": ".", "kind": "cargo", "reads": []string{"src.txt"}, "b": []string{stepCmd("pass", "cargo")},
					"build": []string{stepCmd("step", b.ledger, label+"-more", "src.txt", "0")}, "tests": []string{stepCmd("pass")}}},
		}
	}
	b.write("src.txt", "a\n")
	standardStub(b.write)
	b.writeConfig(cfg("A", holdBuild, stepCmd("step", b.ledger, "A-test", "src.txt", "0")+" && "+stepCmd("hold", holdTests)))
	b.commit("first repository")
	another := func(label string) string {
		other := filepath.Join(b.tmp, "repo-"+label)
		if err := os.MkdirAll(other, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(other, ".gate.toml"), []byte(planTOML(t, cfg(label, filepath.Join(b.tmp, "no-hold"), stepCmd("step", b.ledger, label+"-test", "src.txt", "1")))), 0o644)
		_ = os.WriteFile(filepath.Join(other, "src.txt"), []byte("b\n"), 0o644)
		standardStub(func(rel, text string) { _ = os.WriteFile(filepath.Join(other, rel), []byte(text), 0o644) })
		// its build step must not hold: it names a file that is never there, which `hold` treats as released.
		for _, args := range [][]string{{"init", "-q"}, {"config", "user.email", "e2e@orthic.local"}, {"config", "user.name", "E2E"}, {"config", "commit.gpgsign", "false"}, {"add", "-A"}, {"commit", "-q", "-m", "second repository"}} {
			b.gitIn(other, args...)
		}
		return other
	}
	said := map[string]*bytes.Buffer{}
	ours := map[string]bool{} // an app may be waiting in the same line
	start := func(dir string, args ...string) *exec.Cmd {
		c := exec.Command(b.bin, args...)
		said[dir] = &bytes.Buffer{}
		c.Dir, c.Env, c.Stderr = dir, b.asProfile(filepath.Base(dir)), said[dir] // each from a Claude profile of its own: still one lane
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		ours[strconv.Itoa(c.Process.Pid)] = true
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
		for end := time.Now().Add(hangGuard); !seen(label); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s never ran", label)
			}
		}
	}
	queue, dead := b.sharedDir("compile-lane.lock.queue"), "00000000000000000001-1" // the ticket of a waiter that died
	if err := os.MkdirAll(queue, 0o755); err != nil || os.WriteFile(filepath.Join(queue, dead), nil, 0o644) != nil {
		t.Fatal("leaving a dead ticket")
	}
	waiting := func(want int) {
		for end := time.Now().Add(hangGuard); ; time.Sleep(50 * time.Millisecond) {
			tickets, _ := os.ReadDir(queue)
			if n := len(slices.DeleteFunc(tickets, func(d os.DirEntry) bool { return !ours[d.Name()[strings.LastIndex(d.Name(), "-")+1:]] })); n == want {
				return
			} else if time.Now().After(end) {
				t.Fatalf("%d builds wait in line, want %d", n, want)
			}
		}
	}
	build := []string{"build", "--workspace", "ws", "--json"}
	repoB, repoC := another("B"), another("C")
	first := start(b.repo, build...)
	waitFor("A-build")
	// A preflight compiles nothing, so any number run at once, beside a build of their own repository too (22 December 2026).
	const preflights = 6
	_ = b.held(holdChecks)
	checked := make(chan error, preflights)
	for i := 0; i < preflights; i++ {
		dir := filepath.Join(b.tmp, fmt.Sprintf("worktree-%d", i)) // an agent's own folder: the first one is held by its build
		b.git("worktree", "add", "-q", "--detach", dir)
		_ = os.WriteFile(filepath.Join(dir, "src.txt"), []byte(fmt.Sprintf("checked while the first commit builds %d\n", i)), 0o644)
		b.gitIn(dir, "commit", "-qam", "another commit of the first repository")
		checks := start(dir, "preflight", ".", "--workspace", "ws", "--json")
		go func() { checked <- checks.Wait() }()
	}
	atOnce := func() (n int) {
		for _, ev := range b.ledgerEvents("") {
			if ev["label"] == "A-check" {
				n++
			}
		}
		return n - 1 // the build's own
	}
	for end := time.Now().Add(hangGuard); atOnce() < preflights; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d of %d preflights ran beside a build of their repository and each other", atOnce(), preflights)
		}
	}
	_ = os.Remove(holdChecks)
	for i := 0; i < preflights; i++ {
		if err := <-checked; err != nil {
			t.Errorf("a preflight beside a build: %v", err)
		}
	}
	second := start(repoB, "build", "--workspace", "ws", "--workspace", "more", "--json")
	waiting(1)
	if code, doc := gateJSON(t, b, "status", "--folder", repoB, "--json"); code != 0 || len(doc["running"].([]any)) != 0 {
		t.Fatalf("a build that waits in line holds its folder: %d %v", code, doc)
	}
	third := start(repoC, build...)
	waiting(2)
	// The same build again is refused at once, beside one that runs and beside one that waits in line, and names it (22 December 2026).
	runOf := func(dir string) string {
		dir, _ = filepath.EvalSymlinks(dir)
		asked, _ := filepath.Glob(filepath.Join(b.home, "asked", "*.json"))
		for _, file := range asked {
			var rec map[string]any
			raw, _ := os.ReadFile(file)
			if _ = json.Unmarshal(raw, &rec); strings.EqualFold(fmt.Sprint(rec["folder"]), dir) {
				return fmt.Sprint(rec["run_id"])
			}
		}
		t.Fatalf("no build is recorded for %s in %v", dir, asked)
		return ""
	}
	for dir, asked := range map[string][]string{b.repo: {"build", "--workspace", "ws"}, repoB: {"build", "--workspace", "ws", "--workspace", "more"}} {
		again := exec.Command(b.bin, asked...)
		again.Dir, again.Env = dir, b.envList()
		out, _ := again.CombinedOutput()
		if again.ProcessState.ExitCode() != 2 || !strings.Contains(string(out), "same-build") || !strings.Contains(string(out), "gate cancel "+runOf(dir)) {
			t.Fatalf("a second build of %s: exit %d\n%s", dir, again.ProcessState.ExitCode(), out)
		}
	}
	// gate cancel stops a build that waits in line, and then the same build may be asked for again.
	repoD := another("D")
	fourth := start(repoD, build...)
	waiting(3)
	if code, out, errOut := b.gate("cancel", runOf(repoD)); code != 0 {
		t.Fatalf("cancelling a build in line: %d %s %s", code, out, errOut)
	}
	if fourth.Wait() == nil {
		t.Fatal("a cancelled build ended as a pass")
	}
	fourth = start(repoD, build...) // on Windows the cancelled one is ended outright and leaves its place in the line: that holds up nobody
	waiting(3)
	time.Sleep(1500 * time.Millisecond)
	if seen("B-build") {
		t.Fatal("the second repository compiled while the first held the compile lane")
	}
	_ = os.Remove(holdBuild) // A's compile ends, and the lane is given back before its tests
	waitFor("A-test")
	waitFor("D-more")
	var turns []string
	for _, ev := range b.ledgerEvents("") {
		if label, _ := ev["label"].(string); strings.HasSuffix(label, "-build") || strings.HasSuffix(label, "-more") {
			turns = append(turns, label)
		}
	}
	// L288 L299: all parts of a build compile in its one turn, and no other build comes between them, also while its tests run.
	if !slices.Equal(turns, []string{"A-build", "A-more", "B-build", "B-more", "C-build", "C-more", "D-build", "D-more"}) {
		t.Fatalf("the builds did not take the lane whole and in the order they came: %v", turns)
	}
	if _, err := os.Stat(holdTests); err != nil {
		t.Fatal("A's tests ended before B compiled")
	}
	_ = os.Remove(holdTests)
	for name, c := range map[string]*exec.Cmd{"first": first, "second": second, "third": third, "fourth": fourth} {
		if err := c.Wait(); err != nil {
			t.Fatalf("the %s build: %v", name, err)
		}
	}
	// L292: the wait is kept beside each build's own time, and a build past Adrian's limits is flagged to him.
	log := filepath.Join(b.home, "logs", "builds.jsonl")
	waits := 0
	for _, line := range strings.Split(strings.TrimSpace(readText(t, log)), "\n") {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil || row["worked_seconds"] == nil {
			t.Fatalf("a build's record: %v %q", err, line)
		}
		if waited, _ := row["in_line_seconds"].(float64); waited >= 1 {
			waits++
		}
	}
	if waits < 3 {
		t.Errorf("%d builds have their wait on record, want B, C and D", waits)
	}
	if _, out, _ := b.gate("doctor"); strings.Contains(out, "FLAG") {
		t.Errorf("a short build was flagged: %s", out)
	}
	at := time.Now().Unix()
	_ = os.WriteFile(log, []byte(fmt.Sprintf(`{"at":%d,"repo":"/x/slow","commit":"aaaaaaaaaaaa","worked_seconds":660,"in_line_seconds":1700}
{"at":%d,"repo":"/x/late","commit":"bbbbbbbbbbbb","worked_seconds":500,"in_line_seconds":3000}
{"at":%d,"repo":"/x/denied","commit":"cccccccccccc","worked_seconds":5,"in_line_seconds":0,"machine_fault":"ws"}
`, at, at, at)), 0o644)
	_, flagged, _ := b.gate("doctor")
	for _, want := range []string{"slow at aaaaaaaa", "worked over 10 minutes (11)", "late at bbbbbbbb", "waited in line over 30 minutes (50)", "denied at cccccccc", "a fault of the machine"} {
		if !strings.Contains(flagged, want) {
			t.Errorf("gate doctor does not flag %q: %s", want, flagged)
		}
	}
	if n := strings.Count(flagged, "FLAG"); n != 3 {
		t.Errorf("%d flags, want 3: %s", n, flagged)
	}
	for _, repo := range []string{repoB, repoC} {
		if out := said[repo].String(); !strings.Contains(out, "waiting for the machine's compile lane, ") || !strings.Contains(out, " in front") || !strings.Contains(out, "waited ") {
			t.Errorf("a build in line does not say what it waits for: %q", out)
		}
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

// pnpm's store is filled by `gate fetch` from the committed lock, so that a build's offline install finds every package: fetch passed over
// Node workspaces, and the build failed with ERR_PNPM_NO_OFFLINE_TARBALL (RightPass, 22 December 2026).
func TestFetchFillsPnpmsStoreForAnOfflineInstall(t *testing.T) {
	b := newBox(t)
	var tgz bytes.Buffer
	zipped := gzip.NewWriter(&tgz)
	files := tar.NewWriter(zipped)
	manifest := `{"name":"gate-toy-dep","version":"1.0.0"}`
	_ = files.WriteHeader(&tar.Header{Name: "package/package.json", Mode: 0o644, Size: int64(len(manifest))})
	_, _ = files.Write([]byte(manifest))
	_, _ = files.Close(), zipped.Close()
	sum := sha512.Sum512(tgz.Bytes())
	integrity, asked := "sha512-"+base64.StdEncoding.EncodeToString(sum[:]), atomic.Int32{}
	var registry *httptest.Server
	registry = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".tgz") {
			asked.Add(1)
			_, _ = w.Write(tgz.Bytes())
			return
		}
		fmt.Fprintf(w, `{"name":"gate-toy-dep","dist-tags":{"latest":"1.0.0"},"time":{"1.0.0":"2020-01-01T00:00:00.000Z"},"versions":{"1.0.0":{"name":"gate-toy-dep","version":"1.0.0","dist":{"integrity":%q,"tarball":"%s/gate-toy-dep/-/gate-toy-dep-1.0.0.tgz"}}}}`, integrity, registry.URL)
	}))
	defer registry.Close()
	b.write("package.json", `{"name":"toy","private":true,"dependencies":{"gate-toy-dep":"1.0.0"}}`)
	b.write(".npmrc", "registry="+registry.URL+"/\n")
	b.write("pnpm-workspace.yaml", "packages:\n  - web\nstoreDir: "+filepath.ToSlash(filepath.Join(b.tmp, "pnpm-store"))+"\n")
	b.write("web/package.json", `{"name":"web","private":true}`)
	b.write("pnpm-lock.yaml", "lockfileVersion: '9.0'\n\nsettings:\n  autoInstallPeers: true\n  excludeLinksFromLockfile: false\n\nimporters:\n\n  .:\n    dependencies:\n      gate-toy-dep:\n        specifier: 1.0.0\n        version: 1.0.0\n\n  web: {}\n\npackages:\n\n  gate-toy-dep@1.0.0:\n    resolution: {integrity: "+integrity+"}\n\nsnapshots:\n\n  gate-toy-dep@1.0.0: {}\n")
	b.write(".gitignore", "node_modules/\n")
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "web", "dir": "web", "kind": "node", "reads": []string{"web", "pnpm-lock.yaml"},
		"b": []string{"pnpm --dir .. install --offline --frozen-lockfile"}}}})
	b.commit("a Node workspace under the root's lock")
	if code, out, errOut := b.gate("fetch", "--json"); code != 0 || asked.Load() == 0 {
		t.Fatalf("gate fetch: exit %d, %d packages asked for: %s %s", code, asked.Load(), out, errOut)
	}
	if exists(filepath.Join(b.repo, "node_modules")) {
		t.Fatal("gate fetch wrote to the checkout's node_modules")
	}
	registry.Close() // from here on nothing can be downloaded
	if code, doc := gateJSON(t, b, "build", "--workspace", "web", "--json"); code != 0 || !exists(filepath.Join(b.repo, "node_modules", "gate-toy-dep")) {
		t.Fatalf("the offline install after gate fetch: %d %v", code, doc)
	}
}

// standardStub is the files that make a root-level Cargo workspace meet the standard, for a test whose steps need
// the Cargo compile lane and no crate.
func standardStub(write func(rel, content string)) {
	write("Cargo.toml", "[package]\nname = \"stub\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[profile.release]\nstrip = \"symbols\"\n")
	write("Cargo.lock", "version = 4\n\n[[package]]\nname = \"stub\"\nversion = \"0.1.0\"\n")
	write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
}
