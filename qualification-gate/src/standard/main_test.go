package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The standard's check passes an app laid out as the qualification app is (bench/qualapp.py writes that one, and
// the race takes it through this check as the machine's floor) and names each rule an app breaks.

const flags = "--workspace --locked --offline --release"

type app struct {
	t    *testing.T
	repo string
}

// stepsAsTheStandardSays is the qualification app's step list: three workspaces, the third laid out as a Tauri
// app is, with a setup step for its frontend.
func stepsAsTheStandardSays() map[string]any {
	checks := []any{map[string]any{"id": "standard", "standard": true}}
	var spaces []any
	shared := []string{"app/crates/core", "app/crates/macros"}
	for _, w := range []struct {
		id, at string
		reads  []string
	}{{"app", "", []string{"app"}}, {"tools", "", append([]string{"tools"}, shared...)}, {"desk", " --manifest-path src-tauri/Cargo.toml", append([]string{"desk"}, shared...)}} {
		checks = append(checks,
			map[string]any{"id": w.id + "-format", "cmd": "cargo fmt --all" + w.at + " -- --check", "dir": w.id, "reads": w.reads},
			map[string]any{"id": w.id + "-lock", "cmd": "cargo metadata --locked --offline --format-version 1 --no-deps" + w.at, "dir": w.id, "reads": w.reads})
		f := flags + w.at
		space := map[string]any{"id": w.id, "dir": w.id, "reads": w.reads,
			"b":     []any{"cargo clippy " + f + " --all-targets -- -D warnings", "cargo test " + f + " --no-run"},
			"build": []any{"cargo build " + f},
			"tests": []any{"cargo test " + f + " --no-fail-fast --bins --tests"}}
		if w.id == "app" {
			space["package"] = []any{map[string]any{"cmd": "cmake -P pack.cmake", "outputs": []string{"package"}}}
		}
		if w.id == "desk" {
			space["setup"] = []any{map[string]any{"cmd": "node bundle.js", "reads": []string{"desk/web", "desk/bundle.js"}, "outputs": []string{"dist"}}}
		}
		spaces = append(spaces, space)
	}
	return map[string]any{"checks": checks, "workspaces": spaces}
}

func newApp(t *testing.T) *app {
	t.Helper()
	a := &app{t: t, repo: t.TempDir()}
	a.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.90.0\"\n")
	a.write("app/Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"crates/core\"]\n")
	a.write("app/crates/core/Cargo.toml", "[package]\nname = \"core_types\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	a.write("app/crates/core/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	a.write("tools/Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"tool\"]\n")
	a.write("desk/src-tauri/Cargo.toml", "[workspace]\n\n[package]\nname = \"desk\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	for _, ws := range []string{"app", "tools", "desk/src-tauri"} { // only their presence is read
		a.write(ws+"/Cargo.lock", "version = 4\n")
	}
	a.steps(func(map[string]any) {})
	if out, err := exec.Command("git", "init", "-q", a.repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	return a
}

func (a *app) write(rel, text string) {
	a.t.Helper()
	path := filepath.Join(a.repo, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		a.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		a.t.Fatal(err)
	}
}

func (a *app) add(rel, text string) {
	a.t.Helper()
	old, _ := os.ReadFile(filepath.Join(a.repo, filepath.FromSlash(rel)))
	a.write(rel, string(old)+text)
}

func (a *app) remove(rel string) {
	a.t.Helper()
	a.git("add", "-A")
	a.git("rm", "-q", "-f", rel)
}

func (a *app) git(args ...string) {
	a.t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", a.repo}, args...)...).CombinedOutput(); err != nil {
		a.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// steps changes the step list from the one the standard says an app writes.
func (a *app) steps(change func(cfg map[string]any)) {
	a.t.Helper()
	var cfg map[string]any
	if raw, err := os.ReadFile(filepath.Join(a.repo, "gate.json")); err == nil {
		_ = json.Unmarshal(raw, &cfg)
	} else {
		raw, _ := json.Marshal(stepsAsTheStandardSays())
		_ = json.Unmarshal(raw, &cfg)
	}
	change(cfg)
	raw, _ := json.MarshalIndent(cfg, "", " ")
	a.write("gate.json", string(raw)+"\n")
}

func workspace(cfg map[string]any, n int) map[string]any {
	return cfg["workspaces"].([]any)[n].(map[string]any)
}

// broken is the rules the check names for what is now in the folder, each once.
func (a *app) broken() string {
	a.t.Helper()
	a.git("add", "-A")
	lines, err := check(a.repo)
	if err != nil {
		a.t.Fatal(err)
	}
	rules := map[string]bool{}
	for _, line := range lines {
		rules[strings.Fields(line)[0]] = true
	}
	var out []string
	for rule := range rules {
		out = append(out, rule)
	}
	sort.Strings(out)
	return fmt.Sprint(out)
}

func (a *app) expect(want, when string) {
	a.t.Helper()
	if got := a.broken(); got != want {
		lines, _ := check(a.repo)
		a.t.Fatalf("%s: the check names %s, wanted %s\n%s", when, got, want, strings.Join(lines, "\n"))
	}
}

func TestAnAppLaidOutAsTheStandardSaysMeetsIt(t *testing.T) {
	newApp(t).expect("[]", "the app as the standard says")
}

func TestTheProgramSaysMetAndEndsWithNothingWhenRunInTheApp(t *testing.T) {
	a := newApp(t)
	a.git("add", "-A")
	bin := filepath.Join(t.TempDir(), "gate-standard")
	if os.PathSeparator == '\\' {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	run := func() (int, string) {
		c := exec.Command(bin)
		c.Dir = a.repo
		out, _ := c.Output()
		return c.ProcessState.ExitCode(), strings.TrimSpace(string(out))
	}
	if code, out := run(); code != 0 || out != "app standard: met" {
		t.Fatalf("in an app that meets the standard: %d %q", code, out)
	}
	a.remove("rust-toolchain.toml")
	if code, out := run(); code != 1 || out != "P2 no rust-toolchain.toml committed\napp standard: 1 rule(s) broken" {
		t.Fatalf("in an app that breaks one rule: %d %q", code, out)
	}
}

func TestACommitWithNoStepListIsNamed(t *testing.T) {
	a := newApp(t)
	a.remove("gate.json")
	a.expect("[S0]", "no gate.json")
}

func TestTheFloorEntryIsNotHeldToReads(t *testing.T) {
	// Rev 5, F3: where a machine pins the standard check, the list names it and the gate runs it over the whole
	// commit
	a := newApp(t)
	a.expect("[]", "the floor entry")
	a.steps(func(cfg map[string]any) {
		cfg["checks"].([]any)[0] = map[string]any{"id": "standard", "standard": "yes", "cmd": "true"}
	})
	a.expect("[S1]", "an entry that only looks like the floor's")
}

func TestReadsOfTheWholeRepository(t *testing.T) {
	a := newApp(t)
	a.steps(func(cfg map[string]any) { workspace(cfg, 0)["reads"] = []string{"."} })
	a.expect("[S1]", "a workspace that reads the whole repository")
	a.steps(func(cfg map[string]any) {
		workspace(cfg, 0)["reads"] = []string{"app"}
		delete(cfg["checks"].([]any)[1].(map[string]any), "reads")
	})
	a.expect("[S1]", "a check with no reads")
}

func TestASetupStepWithNoReadsOrNoOutputs(t *testing.T) {
	a := newApp(t)
	a.steps(func(cfg map[string]any) { delete(workspace(cfg, 2)["setup"].([]any)[0].(map[string]any), "reads") })
	a.expect("[S2]", "a setup step with no reads")
	a.steps(func(cfg map[string]any) { workspace(cfg, 2)["setup"] = []any{"node bundle.js"} })
	a.expect("[S2]", "a setup step written as a bare command")
}

func TestADebugCompile(t *testing.T) {
	a := newApp(t)
	a.steps(func(cfg map[string]any) {
		workspace(cfg, 1)["build"] = append(workspace(cfg, 1)["build"].([]any), "cargo build --workspace --locked")
	})
	a.expect("[S4]", "a compile that is not --release")
}

func TestProfiles(t *testing.T) {
	a := newApp(t)
	a.add("app/Cargo.toml", "\n[profile.release]\npanic = \"unwind\"\nopt-level = 3\n")
	a.expect("[]", "settings that are already Cargo's default")
	a.add("tools/Cargo.toml", "\n[profile.release]\ncodegen-units = 4\n")
	a.expect("[P1]", "a release profile of its own")

	a = newApp(t)
	a.add("app/Cargo.toml", "\n[profile.release.package.core_types]\nopt-level = \"s\"\n")
	a.expect("[P1]", "a profile for one package")

	a = newApp(t)
	a.add("app/Cargo.toml", "\n[profile.dev]\nopt-level = 1\n")
	a.expect("[P5]", "a dev profile")
}

func TestARegistryVendoredInTheRepository(t *testing.T) {
	a := newApp(t)
	a.write(".cargo/config.toml", "[source.vendored]\ndirectory = \"vendor\"\n")
	a.expect("[P3]", "a registry vendored in the repository")
	a.write(".cargo/config.toml", "[source.vendored]\ndirectory = \"../registry-beside-the-repository\"\n")
	a.expect("[]", "a registry beside the repository")
}

func TestABuildScriptThatWatchesTheCommit(t *testing.T) {
	a := newApp(t)
	a.write("app/crates/core/build.rs", "fn main() {\n    println!(\"cargo:rerun-if-changed=../../../.git/HEAD\");\n}\n")
	a.expect("[B1]", "a build script that watches .git/HEAD")
	a.write("app/crates/core/build.rs", "fn main() {\n    println!(\"cargo:rustc-env=BUILD={}\", env!(\"GATE_COMMIT\"));\n}\n")
	a.expect("[B1]", "a build script that reads GATE_COMMIT")
	a.write("app/crates/core/build.rs", "fn main() {\n    println!(\"cargo:rerun-if-changed=build.rs\");\n}\n")
	a.expect("[]", "a build script that watches only itself")
}

func TestCargoCheckBesideClippyAndACommandInTwoStages(t *testing.T) {
	a := newApp(t)
	a.steps(func(cfg map[string]any) {
		workspace(cfg, 0)["b"] = append([]any{"cargo check " + flags}, workspace(cfg, 0)["b"].([]any)...)
	})
	a.expect("[S7]", "cargo check beside clippy")
	a.steps(func(cfg map[string]any) {
		b := workspace(cfg, 0)["b"].([]any)[1:]
		workspace(cfg, 0)["b"] = append(b, workspace(cfg, 0)["build"].([]any)[0])
	})
	a.expect("[S7]", "the same command in two stages")
}

func TestOnePassAndAClippyStepLintTwice(t *testing.T) {
	a := newApp(t)
	a.steps(func(cfg map[string]any) { workspace(cfg, 0)["one_pass"] = true })
	a.expect("[S7]", "one_pass beside a clippy step")
	a.steps(func(cfg map[string]any) { workspace(cfg, 0)["b"] = workspace(cfg, 0)["b"].([]any)[1:] })
	a.expect("[]", "one_pass with no clippy step")
}

func TestACompilerWrapperAnywhere(t *testing.T) {
	a := newApp(t)
	a.steps(func(cfg map[string]any) { cfg["env"] = []string{"RUSTC_WRAPPER"} })
	a.expect("[W1]", "a wrapper named in the step list")
	a.steps(func(cfg map[string]any) { delete(cfg, "env") })
	a.write(".github/workflows/other.yml", "on:\n  workflow_dispatch:\njobs:\n  a:\n    steps:\n      - uses: mozilla-actions/sccache-action@v1\n")
	a.expect("[W1]", "sccache in a workflow")
}

func TestTheCIWorkflowIsStartedOnlyByTheGate(t *testing.T) {
	good := "name: CI\non:\n  workflow_dispatch:\n    inputs:\n      expected_sha:\n        required: true\n" +
		"      expected_tree:\n        required: true\n      request_id:\n        required: true\njobs:\n  a:\n    runs-on: x\n"
	a := newApp(t)
	a.steps(func(cfg map[string]any) { cfg["ci"] = map[string]any{"workflow": "ci.yml"} })
	a.expect("[C1]", "a workflow that is named and not committed")
	a.write(".github/workflows/ci.yml", good)
	a.expect("[]", "a workflow only the gate starts")
	a.write(".github/workflows/ci.yml", strings.Replace(good, "on:\n", "on:\n  push:\n    branches: [main]\n", 1))
	a.expect("[C1]", "a workflow a push starts too")
	a.write(".github/workflows/ci.yml", strings.Replace(good, "      request_id:\n        required: true\n", "", 1))
	a.expect("[C1]", "a workflow that does not take what the gate sends")
	a.write(".github/workflows/ci.yml", strings.Replace(good, "on:\n  workflow_dispatch:", "on: [push, workflow_dispatch]\nx:\n  y:", 1))
	a.expect("[C1]", "a workflow whose triggers are written on one line")
}

func TestNoLockFileAndNoToolchainFile(t *testing.T) {
	a := newApp(t)
	a.remove("tools/Cargo.lock")
	a.expect("[R1]", "a workspace with no lock file")
	a = newApp(t)
	a.remove("rust-toolchain.toml")
	a.expect("[P2]", "no toolchain file")
}

func TestThisRepositorysOwnWorkflowIsOneOnlyTheGateStarts(t *testing.T) {
	// The workflow the gate's third command starts for this repository is held to C1 as an app's would be.
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", ".github", "workflows", "consolidated-gate-qualification.yml"))
	if err != nil {
		t.Skip("not in the repository's own tree: ", err)
	}
	on, inputs := triggers(string(raw))
	if len(on) != 1 || !on["workflow_dispatch"] || !inputs["expected_sha"] || !inputs["expected_tree"] || !inputs["request_id"] {
		t.Fatalf("the repository's workflow is started by %v and takes %v", on, inputs)
	}
}
