package e2e_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func ssotCrateC(name string) string {
	return "[package]\nname = \"" + name + "\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"
}

const ssotProfile = "\n[profile.release]\nstrip = \"symbols\"\n"

// ssotNodeC is a repository with one workspace that compiles no Rust: its steps are the test's own commands.
func ssotNodeC(t *testing.T, ws map[string]any) *envBox {
	t.Helper()
	b := newBox(t)
	b.write("src.txt", "x\n")
	ssotNodeConfigC(b, ws)
	b.commit("a node workspace")
	return b
}

func ssotNodeConfigC(b *envBox, ws map[string]any) {
	b.t.Helper()
	full := map[string]any{"id": "ws", "dir": ".", "reads": []string{"src.txt"}}
	for k, v := range ws {
		full[k] = v
	}
	b.writeConfig(map[string]any{"workspaces": []map[string]any{full}})
}

func ssotOutC(cmd string, outputs ...string) []map[string]any {
	return []map[string]any{{"cmd": cmd, "outputs": outputs}}
}

func ssotStoredC(t *testing.T, b *envBox, args ...string) (int, map[string]any, string) {
	t.Helper()
	code, out, errOut := b.gate(append([]string{"stored"}, args...)...)
	var doc map[string]any
	_ = json.Unmarshal([]byte(out), &doc)
	return code, doc, out + errOut
}

// L153
func TestSSOTAWideCompileAndDoctestKeepEveryArgument(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	b.write("Cargo.toml", ssotCrateC("ssot_wide")+ssotProfile)
	b.write("build.rs", "fn main() {\n    println!(\"cargo:rerun-if-changed=build.rs\");\n    for i in 0..1500 {\n        println!(\"cargo::rustc-check-cfg=cfg(ssot_wide_{i})\");\n        println!(\"cargo::rustc-cfg=ssot_wide_{i}\");\n    }\n}\n")
	b.write("src/lib.rs", "/// ```\n/// assert!(cfg!(ssot_wide_0) && cfg!(ssot_wide_1499));\n/// assert_eq!(ssot_wide::one(), 1);\n/// ```\npub fn one() -> u32 {\n    1\n}\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src", "build.rs", "Cargo.toml", "Cargo.lock"},
		"b":     []string{"cargo test --workspace --locked --release --offline --no-run"},
		"tests": []string{"cargo test --workspace --locked --release --offline --lib"}}}})
	b.commit("a crate whose command lines pass 32767 characters")
	if code, out, errOut := b.gate("build", "--workspace", "app"); code != 0 {
		t.Fatalf("L153: a wide compile with a doctest failed: %d %s %s", code, out, errOut)
	}
	logs, _ := filepath.Glob(filepath.Join(b.home, "jobs", "*", "*b-1.log"))
	if len(logs) != 1 {
		t.Fatalf("L153: the build step's log: %v", logs)
	}
	if text := readText(t, logs[0]); !strings.Contains(text, "Doc-tests") || !strings.Contains(text, "1 passed") || !strings.Contains(text, "ssot_wide_1499") {
		t.Fatalf("L153: the doctest did not run with every argument")
	}
}

// L155
func TestSSOTAMissingHostLibraryIsTheMachinesFaultNotTheSources(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	b.write("Cargo.toml", ssotCrateC("ssot_nolib")+ssotProfile)
	b.write("build.rs", "fn main() {\n    eprintln!(\"The system library `ssot-absent` required by crate `ssot-nolib` was not found.\");\n    std::process::exit(1);\n}\n")
	b.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src", "build.rs", "Cargo.toml", "Cargo.lock"},
		"b": []string{"cargo build --release --locked --offline"}}}})
	b.commit("a crate whose library is not on this machine")
	if code, out, errOut := b.gate("build", "--workspace", "app"); code != 2 {
		t.Fatalf("L155: a missing host library was not told apart from a source failure: %d %s %s", code, out, errOut)
	}
	// L290: macOS refused rustc three files of the build folder, and the app's code was blamed (CodeRight, 22 December 2026).
	b.write("build.rs", "fn main() {\n    eprintln!(\"error: could not write output to /cache/tauri.rcgu.o: Operation not permitted (os error 1)\");\n    std::process::exit(1);\n}\n")
	b.commit("a compiler the system refuses a file")
	if code, out, errOut := b.gate("build", "--workspace", "app"); code != 2 {
		t.Fatalf("L290: a write the system refused was not told apart from a source failure: %d %s %s", code, out, errOut)
	}
}

// L157
func TestSSOTDiscoveredDependenciesInvalidateOnlyWhatReadsThem(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	b.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"core\", \"app\", \"other\"]\n"+ssotProfile)
	b.write("core/Cargo.toml", ssotCrateC("ssot_dep_core"))
	b.write("core/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n")
	b.write("app/Cargo.toml", ssotCrateC("ssot_dep_app")+"\n[dependencies]\nssot_dep_core = { path = \"../core\" }\n")
	b.write("app/src/lib.rs", "pub const MSG: &str = include_str!(\"../../shared/msg.txt\");\n\npub fn three() -> u32 {\n    ssot_dep_core::two() + 1\n}\n")
	b.write("other/Cargo.toml", ssotCrateC("ssot_dep_other"))
	b.write("other/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.write("shared/msg.txt", "one\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.commit("a workspace with a path dependency and an include")
	build := []string{"build", "--workspace", "ssot_dep_app", "--workspace", "ssot_dep_other"}
	ran := func(id string) (n int) {
		space := readResult(t, stageDir(t, b, b.git("rev-parse", "HEAD")), "build")["workspaces"].(map[string]any)[id].(map[string]any)
		for _, step := range space["steps"].([]any) {
			if step.(map[string]any)["seconds"] != nil {
				n++
			}
		}
		return n
	}
	pass := func(why string) {
		t.Helper()
		if code, out, errOut := b.gate(build...); code != 0 {
			t.Fatalf("L157: %s: %d %s %s", why, code, out, errOut)
		}
	}
	pass("the first build")
	for _, edit := range [][2]string{{"shared/msg.txt", "two\n"}, {"core/src/lib.rs", "pub fn two() -> u32 {\n    4\n}\n"}} {
		b.write(edit[0], edit[1])
		b.commit("edit " + edit[0])
		pass("after an edit of " + edit[0])
		if ran("ssot_dep_app") == 0 || ran("ssot_dep_other") != 0 {
			t.Fatalf("L157: after %s the dependent ran %d steps and the unrelated crate %d", edit[0], ran("ssot_dep_app"), ran("ssot_dep_other"))
		}
	}
	if err := os.Remove(filepath.Join(b.repo, "shared", "msg.txt")); err != nil {
		t.Fatal(err)
	}
	b.commit("the included file is removed")
	code, out, errOut := b.gate(build...)
	named := false
	logs, _ := filepath.Glob(filepath.Join(b.home, "jobs", "*", "*.log"))
	for _, log := range logs {
		text := readText(t, log)
		named = named || strings.Contains(text, "couldn't read") && strings.Contains(text, "msg.txt")
	}
	if code == 0 || !named {
		t.Fatalf("L157: a removed dependency was not named: %d %s %s", code, out, errOut)
	}
}

// L158 L192
func TestSSOTAMissingProgramIsRefusedBeforeAnyWork(t *testing.T) {
	t.Parallel()
	for name, class := range map[string]string{"L158 a build program": "build", "L192 the extractor of a package step": "package"} {
		name, class := name, class
		t.Run(name, func(t *testing.T) {
			b := newBox(t)
			b.write("src.txt", "x\n")
			ssotNodeConfigC(b, map[string]any{"b": []string{stepCmd("check", b.ledger, "worked")}, class: []string{"ssot-no-such-extractor -x src.txt"}})
			b.commit("a step that needs a program nobody has")
			code, out, errOut := b.gate("build", "--workspace", "ws", "--to", "package")
			if code != 2 || !strings.Contains(out+errOut, "ssot-no-such-extractor") {
				t.Fatalf("%s: not a named refusal: %d %s %s", name, code, out, errOut)
			}
			if worked := b.ledgerEvents("check"); len(worked) != 0 {
				t.Fatalf("%s: work ran before the missing program was reported: %v", name, worked)
			}
		})
	}
}

// L159
func TestSSOTCargoRulesAreForRustOnlyAndReachNestedRust(t *testing.T) {
	b := newBox(t)
	b.write("go.mod", "module ssotprobe\n\ngo "+strings.TrimPrefix(goToolchain(t), "go")+"\n")
	b.write("a.go", "package ssotprobe\n")
	b.write("a_test.go", "package ssotprobe\n\nimport \"testing\"\n\nfunc TestOK(t *testing.T) {}\n")
	b.commit("a Go repository")
	if code, out, errOut := b.gate("preflight"); code != 0 {
		t.Fatalf("L159: a clean repository with no Rust was refused: %d %s %s", code, out, errOut)
	}
	b.write("tools/x/Cargo.toml", ssotCrateC("ssot_nested"))
	b.write("tools/x/Cargo.lock", "version = 4\n\n[[package]]\nname = \"ssot_nested\"\nversion = \"0.1.0\"\n")
	b.write("tools/x/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.git("add", "-A")
	b.git("commit", "-q", "-m", "nested Rust with no profile and no pin")
	if code, out, errOut := b.gate("standard"); code != 1 || !strings.Contains(out, "P1 tools/x/Cargo.toml") || !strings.Contains(out, "P2 ") {
		t.Fatalf("L159: nested Rust was not discovered and held to its rules: %d %s %s", code, out, errOut)
	}
}

// L161
func TestSSOTAnUnstartableWorkflowIsRefusedBeforeAnyWork(t *testing.T) {
	s := newStage4Box(t)
	s.write(".github/workflows/ci.yml", "on:\n  push:\njobs:\n  run:\n    runs-on: ubuntu-latest\n    timeout-minutes: 5\n    steps: []\n")
	s.git("add", "-A")
	s.git("commit", "-q", "-m", "a workflow the gate cannot start")
	for _, args := range [][]string{{"remote", "--json"}, {"ci", "--workspace", "ws", "--json"}} {
		code, doc := gateJSON(t, s.envBox, args...)
		if code != 2 || !strings.Contains(fmt.Sprint(doc["error"]), "ci.yml") {
			t.Fatalf("L161: gate %v: %d %v", args, code, doc)
		}
	}
	if s.ran("preflight") || s.ran("b") || s.ran("build") || s.dispatches() != 0 {
		t.Fatalf("L161: work or a dispatch before the refusal: %v", s.ledgerEvents(""))
	}
}

// L163
func TestSSOTACompileOffTheReleaseProfileIsRefusedUnderAnyName(t *testing.T) {
	t.Parallel()
	for name, cmd := range map[string]string{"named": "cargo build --locked --offline", "unnamed": "cargo b --locked --offline"} {
		name, cmd := name, cmd
		t.Run(name, func(t *testing.T) {
			b := newBox(t)
			standardStub(b.write)
			b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "kind": "cargo", "reads": []string{"Cargo.toml"}, "b": []string{cmd}}}})
			b.commit("a debug compile")
			if code, out, errOut := b.gate("preflight"); code == 0 {
				t.Fatalf("L163 %s: %q was admitted on the dev profile: %s %s", name, cmd, out, errOut)
			}
		})
	}
}

// L164
func TestSSOTASetupProductChangedUnderItsMarkIsMadeAgain(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "good\n")
	b.write(".gitignore", "dep-installed.txt\n")
	ssotNodeConfigC(b, map[string]any{
		"setup": ssotOutC(stepCmd("setup", b.ledger, "dep", "src.txt"), "dep-installed.txt"),
		"b":     []string{stepCmd("check", b.ledger, "built")}})
	b.commit("a setup with a product")
	build := func() {
		t.Helper()
		if code, out, errOut := b.gate("build", "--workspace", "ws"); code != 0 {
			t.Fatalf("L164: %d %s %s", code, out, errOut)
		}
	}
	build()
	b.write("dep-installed.txt", "evil\n") // the same size, and the mark stays
	build()
	if got := readText(t, filepath.Join(b.repo, "dep-installed.txt")); got != "good\n" {
		t.Fatalf("L164: a changed setup product was trusted: %q", got)
	}
	if setups, built := len(b.ledgerEvents("setup")), len(b.ledgerEvents("check")); setups != 2 || built != 2 {
		t.Fatalf("L164: setup ran %d times and the step after it %d, want 2 and 2", setups, built)
	}
}

// L165 L194
func TestSSOTAliasedPathsAreJudgedByWhereTheyLead(t *testing.T) {
	b := newBox(t)
	outside := filepath.Join(b.tmp, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(b.tmp, "alias")
	link := func(to, at string) {
		t.Helper()
		if runtime.GOOS == "windows" {
			if out, err := exec.Command("cmd", "/c", "mklink", "/J", at, to).CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
		} else if err := os.Symlink(to, at); err != nil {
			t.Fatal(err)
		}
	}
	link(b.tmp, alias)
	b.env["GATE_HOME"] = filepath.Join(alias, "not", "made", "yet")
	b.write("src.txt", "x\n")
	ssotNodeConfigC(b, map[string]any{"build": ssotOutC(stepCmd("made", "in.txt", "ok"), "in.txt")})
	b.commit("an output inside the target")
	aliased := filepath.Join(alias, "repo")
	for _, args := range [][]string{{"preflight"}, {"build", "--workspace", "ws"}, {"stored", "--to", "build"}} {
		if code, out, errOut := b.gateIn(aliased, args...); code != 0 {
			t.Fatalf("L165/L194: gate %v below an alias, home not made yet: %d %s %s", args, code, out, errOut)
		}
	}
	if code, out, errOut := b.gate("stored", "--to", "build"); code != 0 {
		t.Fatalf("L194: the real path does not find what the alias stored: %d %s %s", code, out, errOut)
	}
	if code, doc := gateJSON(t, b, "status", "--folder", filepath.Join(aliased, "not", "there", "yet.txt"), "--json"); code != 0 || doc["running"] == nil {
		t.Fatalf("L194: status of a child not made yet below an alias: %d %v", code, doc)
	}
	if runtime.GOOS == "windows" {
		return
	}
	escape := `ln -s "` + outside + `" "$GATE_TARGET_DIR/out"`
	ssotNodeConfigC(b, map[string]any{"build": ssotOutC(escape, "out")})
	b.write("src.txt", "y\n")
	b.commit("an output that leads outside the target")
	if code, out, errOut := b.gate("build", "--workspace", "ws"); code == 0 || !strings.Contains(out+errOut, "symbolic link") {
		t.Fatalf("L165: an escaping output was taken: %d %s %s", code, out, errOut)
	}
}

// L171
func TestSSOTAWebBuildMakesItsOutputAndItsFailureReachesTheCaller(t *testing.T) {
	b := ssotNodeC(t, map[string]any{"build": ssotOutC(stepCmd("made", "site.html", "<p>"), "site.html")})
	if code, out, errOut := b.gate("build", "--workspace", "ws"); code != 0 {
		t.Fatalf("L171: %d %s %s", code, out, errOut)
	}
	if code, doc, said := ssotStoredC(t, b, "--to", "build"); code != 0 || !strings.Contains(fmt.Sprint(doc["workspaces"]), "site.html") {
		t.Fatalf("L171: the web output is not stored: %d %s", code, said)
	}
	for why, cmd := range map[string]string{"a build that makes nothing": stepCmd("pass"), "a build that fails": stepCmd("fail", "1")} {
		ssotNodeConfigC(b, map[string]any{"build": ssotOutC(cmd, "site.html")})
		b.commit(why)
		if code, out, errOut := b.gate("build", "--workspace", "ws"); code == 0 {
			t.Fatalf("L171: %s passed: %s %s", why, out, errOut)
		}
	}
}

// L172
func TestSSOTAChildLeftByItsParentHoldsNoLock(t *testing.T) {
	b := newBox(t)
	pid := filepath.Join(b.tmp, "child.pid")
	standardStub(b.write)
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "kind": "cargo", "reads": []string{"Cargo.toml"},
		"b": []string{stepCmd("spawn", pid, "600")}, "build": []string{stepCmd("pass")}}}})
	b.commit("a step whose child outlives it")
	if code, out, errOut := b.gate("build", "--workspace", "app"); code != 0 {
		t.Fatalf("L172: %d %s %s", code, out, errOut)
	}
	n, err := strconv.Atoi(strings.TrimSpace(readText(t, pid)))
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(30 * time.Second); pidAlive(n); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("L172: child %d is still running after its step ended", n)
		}
	}
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "kind": "cargo", "reads": []string{"Cargo.toml"},
		"b": []string{stepCmd("check", b.ledger, "next")}, "build": []string{stepCmd("pass")}}}})
	b.commit("the next owner")
	if code, out, errOut := b.gate("build", "--workspace", "app"); code != 0 || len(b.ledgerEvents("check")) != 1 {
		t.Fatalf("L172: the next owner did not get the lock: %d %s %s", code, out, errOut)
	}
}

// L174
func TestSSOTASuccessOfAnotherRevisionIsNotAPass(t *testing.T) {
	s := newStage4Box(t)
	s.run("completed " + strings.Repeat("a", 40) + " success")
	for _, args := range [][]string{{"remote", "--json"}, {"ci", "--workspace", "ws", "--json"}} {
		if code, doc := gateJSON(t, s.envBox, args...); code == 0 || doc["status"] == "pass" {
			t.Fatalf("L174: gate %v passed on a run of another commit: %d %v", args, code, doc)
		}
	}
}

// L175
func TestSSOTChainedAndWrappedCargoIsHeldToThePolicy(t *testing.T) {
	t.Parallel()
	for name, cmd := range map[string]string{
		"a chained clean":            "cargo --version && cargo clean",
		"a wrapped clean":            stepCmd("run", "cargo", "clean"),
		"a chained own build folder": "cargo --version && cargo build --release --target-dir elsewhere",
		"a chained folder change":    "cargo --version && cd .. && cargo build --release",
	} {
		name, cmd := name, cmd
		t.Run(name, func(t *testing.T) {
			b := newBox(t)
			standardStub(b.write)
			b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "kind": "cargo", "reads": []string{"Cargo.toml"}, "b": []string{cmd}}}})
			b.commit(name)
			// Preflight only: a build of these would touch the machine's shared build folder.
			if code, out, errOut := b.gate("preflight"); code == 0 {
				t.Fatalf("L175: %q was admitted: %s %s", cmd, out, errOut)
			}
		})
	}
}

// L176
func TestSSOTAProductRewrittenByALaterStepOrInTheStoreIsNotAPass(t *testing.T) {
	b := ssotNodeC(t, map[string]any{"build": ssotOutC(stepCmd("made", "p.bin", "aaaa"), "p.bin")})
	if code, out, errOut := b.gate("build", "--workspace", "ws"); code != 0 {
		t.Fatalf("L176: %d %s %s", code, out, errOut)
	}
	kept, _ := filepath.Glob(filepath.Join(b.home, "artifacts", "*", "p.bin"))
	if len(kept) != 1 {
		t.Fatalf("L176: the stored product: %v", kept)
	}
	if err := os.WriteFile(kept[0], []byte("bbbb"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, said := ssotStoredC(t, b, "--to", "build"); code == 0 {
		t.Fatalf("L176: a stored product changed at the same size is still a pass: %s", said)
	}
	ssotNodeConfigC(b, map[string]any{"build": []any{
		map[string]any{"cmd": stepCmd("made", "p.bin", "aaaa"), "outputs": []string{"p.bin"}},
		stepCmd("made", "p.bin", "cccc")}})
	b.commit("a later step rewrites the product")
	code, out, errOut := b.gate("build", "--workspace", "ws")
	if stored, _, said := ssotStoredC(t, b, "--to", "build"); code == 0 && stored == 0 {
		t.Fatalf("L176: build:1 stays a pass after build:2 rewrote its product: %s %s %s", out, errOut, said)
	}
}

// L181
func TestSSOTADiagnosticIsNotALookupAndALookupOnItsLineIs(t *testing.T) {
	b := newBox(t)
	said := `echo "hardcodes target/release instead of reading CARGO_TARGET_DIR"`
	commit := func(text string) (int, string) {
		b.write("scripts/pack.sh", text+"\n")
		b.git("add", "-A")
		b.git("commit", "-q", "-m", "a script")
		code, out, _ := b.gate("standard")
		return code, out
	}
	if code, out := commit(said); code != 0 {
		t.Fatalf("L181: a diagnostic was taken for a lookup: %d %s", code, out)
	}
	if code, out := commit(said + "; cp target/release/app dist/"); code != 1 || !strings.Contains(out, "R3 scripts/pack.sh") {
		t.Fatalf("L181: a real lookup on a mixed line was admitted: %d %s", code, out)
	}
}

// L182 L198
func TestSSOTAWorkflowWithAPushOrPullRequestTriggerIsRefused(t *testing.T) {
	for name, trigger := range map[string]string{
		"L182 push on main": "  push:\n    branches: [main]\n",
		"L198 pull request": "  pull_request:\n",
	} {
		name, trigger := name, trigger
		t.Run(name, func(t *testing.T) {
			s := newStage4Box(t)
			s.write(".github/workflows/ci.yml", strings.Replace(startableWorkflow, "on:\n", "on:\n"+trigger, 1))
			s.git("add", "-A")
			s.git("commit", "-q", "-m", name)
			s.run("completed " + s.git("rev-parse", "HEAD") + " success")
			if code, doc := gateJSON(t, s.envBox, "remote", "--json"); code != 2 || s.dispatches() != 0 {
				t.Fatalf("%s: a workflow that is not dispatch-only was started: %d %v", name, code, doc)
			}
		})
	}
}

// L183
func TestSSOTTheBuildScriptExceptionIsForTheReviewedBytesOnly(t *testing.T) {
	b := newBox(t)
	b.write("packages/release/release.mjs", "export {};\n")
	b.write("crates/rightkit-context-runtime/build.rs", "fn main() {\n    let _ = std::process::Command::new(\"git\").arg(\"rev-parse\").status(); // not the reviewed bytes\n}\n")
	b.git("add", "-A")
	b.git("commit", "-q", "-m", "another script at the excepted path")
	if code, out, errOut := b.gate("standard"); code != 1 || !strings.Contains(out, "B1 crates/rightkit-context-runtime/build.rs") {
		t.Fatalf("L183: unreviewed content at the excepted path was accepted: %d %s %s", code, out, errOut)
	}
}

// L184
func TestSSOTThePlanShowsTheExactCommandThatRuns(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	here := strings.Replace(runtime.GOOS, "darwin", "macos", 1)
	steps := []map[string]any{}
	for _, system := range []string{"macos", "windows", "linux"} {
		steps = append(steps, map[string]any{"cmd": stepCmd("check", b.ledger, "built-"+system), "systems": []string{system}})
	}
	ssotNodeConfigC(b, map[string]any{"build": steps})
	b.commit("a command for each system")
	_, plan := gateJSON(t, b, "preflight", "--dry-run")
	shown := plan["workspaces"].([]any)[0].(map[string]any)["build"].([]any)
	if len(shown) != 1 || shown[0].(map[string]any)["cmd"] != stepCmd("check", b.ledger, "built-"+here) {
		t.Fatalf("L184: the plan for %s: %v", here, shown)
	}
	if code, out, errOut := b.gate("build", "--workspace", "ws"); code != 0 {
		t.Fatalf("L184: %d %s %s", code, out, errOut)
	}
	if ran := b.ledgerEvents("check"); len(ran) != 1 || ran[0]["name"] != "built-"+here {
		t.Fatalf("L184: what ran is not what the plan showed: %v", ran)
	}
	ssotNodeConfigC(b, map[string]any{"build": []map[string]any{{"cmd": stepCmd("pass"), "systems": []string{"win"}}}})
	b.commit("a target that does not exist")
	if code, out, errOut := b.gate("preflight"); code != 2 {
		t.Fatalf("L184: an unknown target was accepted: %d %s %s", code, out, errOut)
	}
}

// L185
func TestSSOTAGlobalInputReachesEveryWorkspaceAndNothingSelectedIsNoPass(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	other := "windows"
	if runtime.GOOS == "windows" {
		other = "linux"
	}
	write := func(systems []string) {
		ws := func(id string) map[string]any {
			m := map[string]any{"id": id, "dir": ".", "reads": []string{"src.txt"}, "b": []string{stepCmd("check", b.ledger, id)}}
			if systems != nil {
				m["systems"] = systems
			}
			return m
		}
		b.writeConfig(map[string]any{"env": []string{"SSOT_GLOBAL"}, "workspaces": []map[string]any{ws("alpha"), ws("beta")}})
	}
	write(nil)
	b.commit("two workspaces")
	for _, value := range []string{"one", "two"} {
		b.env["SSOT_GLOBAL"] = value
		if code, out, errOut := b.gate("build", "--workspace", "alpha", "--workspace", "beta"); code != 0 {
			t.Fatalf("L185: %d %s %s", code, out, errOut)
		}
	}
	if ran := len(b.ledgerEvents("check")); ran != 4 {
		t.Fatalf("L185: a changed global input ran %d steps over two builds, want 4", ran)
	}
	write([]string{other})
	b.commit("the plan now selects nothing here")
	if code, out, errOut := b.gate("build"); code == 0 {
		t.Fatalf("L185: a build of nothing is reported as success: %s %s", out, errOut)
	}
}

// L186
func TestSSOTTheStoredAnswerForCompileIsTheRealBuilds(t *testing.T) {
	b := ssotNodeC(t, map[string]any{"build": ssotOutC(stepCmd("made", "p.bin", "a"), "p.bin")})
	if code, _, errOut := b.gate("preflight"); code != 0 {
		t.Fatal(errOut)
	}
	if code, _, said := ssotStoredC(t, b, "--to", "compile"); code == 0 {
		t.Fatalf("L186: a checks-only commit answered a compile request: %s", said)
	}
	for _, to := range []string{"build", "package"} {
		if code, out, errOut := b.gate("build", "--workspace", "ws", "--to", to); code != 0 {
			t.Fatalf("L186: %d %s %s", code, out, errOut)
		}
		if code, doc, said := ssotStoredC(t, b, "--to", "compile"); code != 0 || doc["to"] != "build" || doc["build_status"] != "pass" {
			t.Fatalf("L186: after --to %s a compile request got: %d %s", to, code, said)
		}
	}
}

// L187
func TestSSOTAStaleOrNeighbouringArchiveIsNotStored(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	both := stepCmd("made", "app.tgz", "new") + " && " + stepCmd("made", "app-old.tgz", "old")
	ssotNodeConfigC(b, map[string]any{"package": ssotOutC(both, "app.tgz")})
	b.commit("a package and a neighbour")
	if code, out, errOut := b.gate("build", "--workspace", "ws", "--to", "package"); code != 0 {
		t.Fatalf("L187: %d %s %s", code, out, errOut)
	}
	kept, _ := filepath.Glob(filepath.Join(b.home, "artifacts", "*", "app.tgz"))
	_, _, said := ssotStoredC(t, b, "--to", "package")
	if len(kept) != 1 || !strings.Contains(said, fileSHA(t, kept[0])) || strings.Contains(said, "app-old.tgz") {
		t.Fatalf("L187: the stored archive is not the declared file: %v %s", kept, said)
	}
	ssotNodeConfigC(b, map[string]any{"package": ssotOutC(stepCmd("pass"), "app.tgz")})
	b.commit("a package step that writes no archive")
	if code, out, errOut := b.gate("build", "--workspace", "ws", "--to", "package"); code == 0 {
		t.Fatalf("L187: the earlier run's archive was credited: %s %s", out, errOut)
	}
}

// L188
func TestSSOTAFailedTestWithNoOutputLeavesNoStoredPass(t *testing.T) {
	b := ssotNodeC(t, map[string]any{"build": ssotOutC(stepCmd("made", "p.bin", "a"), "p.bin"), "tests": []string{stepCmd("fail", "1")}})
	if code, out, errOut := b.gate("build", "--workspace", "ws"); code != 1 {
		t.Fatalf("L188: %d %s %s", code, out, errOut)
	}
	if kept, _ := filepath.Glob(filepath.Join(b.home, "artifacts", "*", "p.bin")); len(kept) != 1 {
		t.Fatalf("L188: the archive bytes were not kept: %v", kept)
	}
	if code, doc, said := ssotStoredC(t, b, "--to", "build"); code != 2 || doc["tests_status"] != "fail" {
		t.Fatalf("L188: stored bytes outlived the failed test as a pass: %d %s", code, said)
	}
}

// L189 L195
func TestSSOTRemovingPrivateOutputsKeepsTheSharedFolderAndTheCheckout(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	one := filepath.Join(b.tmp, "r-one")
	memberRepo(t, b, one, "ssot_kept", "one")
	buildIn(t, b, one)
	marks := plant(t, b, "ssot_kept")
	if err := os.RemoveAll(b.home); err != nil { // another runner that restored only the shared folder
		t.Fatal(err)
	}
	if err := os.MkdirAll(b.home, 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := b.gateIn(one, "build", "--workspace", "app")
	if code != 0 || !strings.Contains(out, "crates: 0 built, 1 reused") {
		t.Fatalf("L189: the shared folder's units were not reused: %d %s %s", code, out, errOut)
	}
	if !anyExists(marks) || !exists(filepath.Join(one, "src", "main.rs")) {
		t.Fatal("L195: removing private outputs took out shared units or the checkout")
	}
}

// L191
func TestSSOTAWorkflowNeedsNativeJobLimitsWithinTheHour(t *testing.T) {
	for name, limit := range map[string]string{"no job limit": "", "a job limit over an hour": "    timeout-minutes: 90\n"} {
		name, limit := name, limit
		t.Run(name, func(t *testing.T) {
			s := newStage4Box(t)
			s.write(".github/workflows/ci.yml", strings.Replace(startableWorkflow, "    timeout-minutes: 5\n", limit, 1))
			s.git("add", "-A")
			s.git("commit", "-q", "-m", name)
			s.run("completed " + s.git("rev-parse", "HEAD") + " success")
			if code, doc := gateJSON(t, s.envBox, "remote", "--json"); code != 2 || s.dispatches() != 0 {
				t.Fatalf("L191: %s: the workflow was started: %d %v", name, code, doc)
			}
		})
	}
}

// L196
func TestSSOTGitProcessesDoNotGrowWithFiles(t *testing.T) {
	count := func(files int) (first, again, edited int) {
		b := newBox(t)
		write := func(text string) {
			for i := 0; i < files; i++ {
				b.write(fmt.Sprintf("src/f%d.txt", i), text)
			}
		}
		write("one\n")
		b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "c", "cmd": stepCmd("pass"), "reads": []string{"src"}}},
			"workspaces": []map[string]any{{"id": "ws", "dir": ".", "reads": []string{"src"}, "b": []string{stepCmd("pass")}}}})
		b.commit("files")
		run := 0
		build := func() int {
			run++
			trace := filepath.Join(b.tmp, fmt.Sprintf("trace-%d", run))
			b.env["GIT_TRACE2_EVENT"] = trace
			defer delete(b.env, "GIT_TRACE2_EVENT")
			if code, out, errOut := b.gate("build", "--workspace", "ws"); code != 0 {
				t.Fatalf("L196: %d %s %s", code, out, errOut)
			}
			return strings.Count(readText(t, trace), `"event":"start"`)
		}
		first = build()
		again = build()
		write("two\n")
		b.commit("every file edited")
		return first, again, build()
	}
	a1, a2, a3 := count(2)
	z1, z2, z3 := count(80)
	if a1 == 0 || z1 > a1+2 || z2 > a2+2 || z3 > a3+2 {
		t.Fatalf("L196: git starts grew with the files: 2 files %d %d %d, 80 files %d %d %d", a1, a2, a3, z1, z2, z3)
	}
}

// L197
func TestSSOTParallelChecksAreNotAddedUpAsElapsedTime(t *testing.T) {
	b := newBox(t)
	var checks []map[string]any
	for _, id := range []string{"a", "b", "c", "d"} {
		checks = append(checks, map[string]any{"id": id, "cmd": stepCmd("sleep", "2")})
	}
	b.writeConfig(map[string]any{"checks": checks})
	sha := b.commit("four checks that overlap") // on three cores or more
	code, out, errOut := b.gate("preflight")
	_, tail, found := strings.Cut(out, " failed  (")
	text, _, _ := strings.Cut(tail, " s)")
	total, err := strconv.ParseFloat(text, 64)
	if code != 0 || !found || err != nil {
		t.Fatalf("L197: %d %s %s", code, out, errOut)
	}
	sum, longest := 0.0, 0.0
	for _, row := range checkRows(readResult(t, stageDir(t, b, sha), "preflight")) {
		s := row["seconds"].(float64)
		sum, longest = sum+s, max(longest, s)
	}
	if total >= sum-1 || total < longest {
		t.Fatalf("L197: elapsed %.2f s, longest check %.2f, sum %.2f", total, longest, sum)
	}
}

// L200
func TestSSOTAMemberAddedWithoutRefreshingTheLockFailsPreflight(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	root := func(members string) {
		b.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = ["+members+"]\n"+ssotProfile)
	}
	root(`"a"`)
	b.write("a/Cargo.toml", ssotCrateC("ssot_lock_a"))
	b.write("a/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.commit("one member")
	if code, out, errOut := b.gate("preflight"); code != 0 {
		t.Fatalf("L200: the control: %d %s %s", code, out, errOut)
	}
	root(`"a", "c"`)
	b.write("c/Cargo.toml", ssotCrateC("ssot_lock_c"))
	b.write("c/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n")
	b.commit("a member, the lock not refreshed")
	code, doc := gateJSON(t, b, "preflight", "--json")
	stale := slices.ContainsFunc(doc["checks"].([]any), func(row any) bool {
		m := row.(map[string]any)
		return strings.HasPrefix(m["id"].(string), "lock-") && m["status"] == "fail"
	})
	if code != 1 || !stale {
		t.Fatalf("L200: a stale lock passed preflight: %d %v", code, doc)
	}
	if code, out, errOut := b.gate("lock", "--offline", "--json"); code != 0 {
		t.Fatalf("L200: gate lock: %d %s %s", code, out, errOut)
	}
	b.commit("the lock refreshed")
	if code, out, errOut := b.gate("preflight"); code != 0 {
		t.Fatalf("L200: after the refresh: %d %s %s", code, out, errOut)
	}
}

// L201
func TestSSOTAGoTestFailureIsNamedForTheCallerAndTheRun(t *testing.T) {
	b := newBox(t)
	b.write("go.mod", "module probe\n\ngo 1.21\n")
	b.write("a.go", "package probe\n")
	b.write("a_test.go", "package probe\n\nimport \"testing\"\n\nfunc TestBroken(t *testing.T) { t.Fatal(\"broken on purpose\") }\n")
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "probe", "dir": ".", "kind": "go",
		"reads": []string{"go.mod", "a.go", "a_test.go"}, "toolchain": goToolchain(t), "tests": []string{"go test ./..."}}}})
	b.commit("a failing Go test")
	code, out, errOut := b.gate("build", "--workspace", "probe")
	if code != 1 || !strings.Contains(out, "workspace probe: fail") || !strings.Contains(out, "test:1") || !strings.Contains(out, "broken on purpose") {
		t.Fatalf("L201: the failure does not say what failed: %d %s %s", code, out, errOut)
	}
	id := detached(t, b, "build", "--workspace", "probe")
	if code, out, errOut := b.gate("wait", id, "--timeout", "2400"); code != 1 || runStatusOf(t, b, id)["state"] != "fail" {
		t.Fatalf("L201: the run's result: %d %s %s", code, out, errOut)
	}
}

// L202
func TestSSOTAHeldStepShowsProgressAndItsFailureKeepsTheStep(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	hold := b.held(filepath.Join(b.tmp, "hold"))
	ssotNodeConfigC(b, map[string]any{"b": []string{stepCmd("hold", hold) + " && " + stepCmd("fail", "7")}})
	b.commit("a step that is held and then fails")
	c := exec.Command(b.bin, "build", "--workspace", "ws", "--json")
	c.Dir, c.Env = b.repo, b.envList()
	var stdout strings.Builder
	c.Stdout = &stdout
	pipe, err := c.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	release := time.AfterFunc(45*time.Second, func() { _ = os.Remove(hold) }) // a silent gate ends in a failure, not a hang
	defer release.Stop()
	log, beats := "", false
	lines := bufio.NewScanner(pipe)
	for !beats && lines.Scan() {
		if _, at, found := strings.Cut(lines.Text(), "ws b:1 runs, log "); found {
			log = at
		}
		beats = strings.Contains(lines.Text(), "still running after")
	}
	_ = os.Remove(hold)
	for lines.Scan() {
	}
	_ = c.Wait()
	if log == "" || !beats {
		t.Fatalf("L202: no progress while the step was held: log %q, heartbeat %v", log, beats)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(stdout.String()), &doc); err != nil || c.ProcessState.ExitCode() != 1 {
		t.Fatalf("L202: the machine answer: %d %v %s", c.ProcessState.ExitCode(), err, stdout.String())
	}
	step := doc["build"].(map[string]any)["workspaces"].(map[string]any)["ws"].(map[string]any)["steps"].([]any)[0].(map[string]any)
	if step["name"] != "b:1" || step["status"] != "fail" || !strings.Contains(readText(t, log), "forced failure") {
		t.Fatalf("L202: the failed step and its reason were not kept: %v", step)
	}
}

// L170 L204
func TestSSOTBlankDuplicateAndUnknownSelectorsExitTwo(t *testing.T) {
	b, sha := namedBox(t)
	if code, out, errOut := b.gate("preflight"); code != 0 {
		t.Fatalf("L204: preflight: %d %s %s", code, out, errOut)
	}
	for name, selectors := range map[string][]string{
		"blank":     {"--workspace", ""},
		"duplicate": {"--workspace", "alpha", "--workspace", "alpha"},
		"unknown":   {"--workspace", "nope"},
	} {
		for _, verb := range []string{"preflight", "build", "ci", "stored"} {
			if code, out, errOut := b.gate(append([]string{verb}, selectors...)...); code != 2 {
				t.Errorf("L204: gate %s with a %s selector: %d %s %s", verb, name, code, out, errOut)
			}
		}
	}
	if code, _, _ := b.gate("remote", "--workspace", "alpha"); code != 2 {
		t.Errorf("L170: gate remote took a workspace selector: %d", code)
	}
	if ran := b.ledgerEvents("check"); len(ran) != 0 {
		t.Fatalf("L170: a refused selector built something: %v", ran)
	}
	if code, out, errOut := b.gate("build", "--workspace", "alpha"); code != 0 {
		t.Fatalf("L204: the valid request: %d %s %s", code, out, errOut)
	}
	code, doc, said := ssotStoredC(t, b, "--workspace", "alpha", "--to", "build")
	if code != 0 || doc["build_digest"] != fileSHA(t, filepath.Join(stageDir(t, b, sha), "build.json")) {
		t.Fatalf("L204: the valid request's digest: %d %s", code, said)
	}
}

// L206
func TestSSOTTheInstalledGateRunsFromItsFixedPlaceAndTakesNoOverride(t *testing.T) {
	b := newBox(t)
	home := filepath.Join(b.tmp, "account")
	b.env["HOME"], b.env["USERPROFILE"] = home, home
	b.env["LOCALAPPDATA"] = filepath.Join(home, "AppData", "Local")
	at := map[string]string{
		"darwin":  filepath.Join(home, "Library", "RustRight", "bin", "gate"),
		"windows": filepath.Join(home, "AppData", "Local", "RustRight", "bin", "gate.exe"),
		"linux":   filepath.Join(home, ".local", "bin", "gate"),
	}[runtime.GOOS]
	_, version, _ := b.gate("version")
	_, doctor, _ := b.gate("doctor")
	if code, out, errOut := b.gate("version", "--install-bin"); code != 0 || !exists(at) {
		t.Fatalf("L206: not installed at %s: %d %s %s", at, code, out, errOut)
	}
	b.bin = at
	b.env["GATE_CACHE_DIR"], b.env["CARGO_TARGET_DIR"] = home, home
	_, installed, _ := b.gate("version")
	_, again, _ := b.gate("doctor")
	line := func(text string) string {
		_, after, _ := strings.Cut(text, "one build folder for this machine: ")
		first, _, _ := strings.Cut(after, "\n")
		return first
	}
	if installed != version || line(again) == "" || line(again) != line(doctor) {
		t.Fatalf("L206: the installed gate is another one: %q %q %q", version, installed, line(again))
	}
	if code, _, _ := b.gate("doctor", "--set-cache", home); code != 2 {
		t.Fatalf("L206: an override of the build folder was taken: %d", code)
	}
}
