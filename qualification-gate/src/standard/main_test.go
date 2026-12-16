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

// The standard's check passes an app laid out as the qualification app is (bench/qualapp.go writes that one, and
// the race takes it through this check as the machine's floor) and names each rule an app breaks.

const flags = "--workspace --locked --offline --release"

// release is the one release profile every workspace of every app has (the owner, 11 December, Option B).
const release = "\n[profile.release]\nstrip = \"symbols\"\n"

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
			map[string]any{"id": w.id + "-lock", "cmd": "cargo metadata --locked --offline --format-version 1" + w.at, "dir": w.id, "reads": w.reads})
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
	a.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
	a.write("app/Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"crates/core\"]\n"+release)
	a.write("app/crates/core/Cargo.toml", "[package]\nname = \"core_types\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	a.write("app/crates/core/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	a.write("tools/Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"tool\"]\n"+release)
	a.write("desk/src-tauri/Cargo.toml", "[workspace]\n\n[package]\nname = \"desk\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"+release)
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
	// OD-03: a Rust repository with committed Cargo.toml + Cargo.lock needs no gate.json;
	// S0 applies only when neither gate.json, .gate.toml, nor discoverable native manifests exist.
	a.expect("[]", "no gate.json with native Cargo manifests")
	for _, lock := range []string{"app/Cargo.lock", "tools/Cargo.lock", "desk/src-tauri/Cargo.lock"} {
		a.remove(lock)
	}
	a.expect("[S0]", "no gate.json and no discoverable native manifests")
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
	a.write("app/crates/core/build.rs", "fn git(a: &[&str]) { let _ = std::process::Command::new(\"git\").args(a).output(); }\nfn main() { git(&[]); }\n")
	a.expect("[B1]", "a build script that runs git with words it builds (MailRight)")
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
	a.write(".github/workflows/ci.yml", strings.Replace(good, "on:\n", "on:\n  push: {branches: [main]}\n", 1))
	a.expect("[C1]", "an inline push must not hide from C1")
	a.write(".github/workflows/ci.yml", strings.Replace(good, "      request_id:\n        required: true\n", "", 1))
	a.expect("[C1]", "a workflow that does not take what the gate sends")
	a.write(".github/workflows/ci.yml", strings.Replace(good, "on:\n  workflow_dispatch:", "on: [push, workflow_dispatch]\nx:\n  y:", 1))
	a.expect("[C1]", "a workflow whose triggers are written on one line")
}

func TestLockChecksRequireResolution(t *testing.T) {
	for _, row := range []struct{ id, cmd, want string }{
		{"lock-app", "cargo metadata --locked --offline --no-deps", "[R1]"},
		{"app-lock", "cargo metadata --no-deps --format-version 1 --locked", "[R1]"},
		{"app-lock", "cargo metadata --offline --format-version 1", "[R1]"},
		{"lock-app", "cargo.exe metadata --locked --offline --no-deps", "[R1]"},
		{"lock-app", `cargo metadata --locked --offline "--no-deps"`, "[R1]"},
		{"lock-app", "cargo metadata --locked --format-version 1", "[R1]"},
		{"lock-app", "cargo metadata --offline && cargo tree --locked", "[R1]"},
		{"app-lock", "cargo metadata --frozen --format-version 1", "[]"},
		{"discovery", "cargo metadata --no-deps --locked", "[]"},
	} {
		a := newApp(t)
		a.steps(func(cfg map[string]any) {
			c := cfg["checks"].([]any)[2].(map[string]any)
			c["id"], c["cmd"] = row.id, row.cmd
		})
		a.expect(row.want, row.id+" "+row.cmd)
	}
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

// G4, 11 December: the pin is the one toolchain every app uses, with the components its checks run.
func TestThePinIsTheOneToolchainWithItsComponents(t *testing.T) {
	a := newApp(t)
	a.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.99.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
	a.expect("[P2]", "another toolchain")
	a.write("rust-toolchain.toml", "[toolchain]\nchannel = \"stable\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
	a.expect("[P2]", "a channel, not a version")
	a.write("rust-toolchain.toml", "[toolchain]\nchannel = \""+toolchain+"\"\ncomponents = [\"rustfmt\"]\n")
	a.expect("[P2]", "no clippy")
	a = newApp(t)
	a.write("tools/rust-toolchain.toml", "[toolchain]\nchannel = \"1.98.0\"\n")
	a.expect("[P2]", "a second pin in a workspace's folder")
	a = newApp(t)
	a.remove("rust-toolchain.toml")
	a.write("rust-toolchain", toolchain+"\n")
	a.expect("[P2]", "the old pin file, which names no components")
}

// G4: a repository, or a workspace, with no Rust in it is not held to Cargo's rules.
func TestARepositoryWithNoRustIsNotHeldToCargosRules(t *testing.T) {
	a := &app{t: t, repo: t.TempDir()}
	a.write("web/package.json", "{}\n")
	a.write("gate.json", `{"checks":[{"id":"standard","standard":true}],"workspaces":[{"id":"web","dir":"web","reads":["web"],"b":["npm run lint"]}]}`+"\n")
	if out, err := exec.Command("git", "init", "-q", a.repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	a.expect("[]", "a repository with no Rust")
	a.write("internal/cognition/testdata/cargows/Cargo.toml", "[package]\nname = \"fx\"\nversion = \"0.1.0\"\n")
	a.write("internal/cognition/testdata/cargows/.cargo/config.toml", "[build]\nrustflags = [\"-C\", \"target-cpu=native\"]\n")
	a.write("fixtures/old/rust-toolchain", "1.90.0\n")
	a.expect("[]", "Cargo.toml, .cargo/config.toml and rust-toolchain inside testdata/fixtures do not make a Go/Node repo a Rust repo")
	a.write("web/Cargo.toml", "[package]\nname = \"w\"\nversion = \"0.1.0\"\n")
	a.expect("[P1 P2 R1 S5]", "Rust added with no pin, no lock, no release table and no lint or tests")
}

// G4: profiles in every manifest, flags in Cargo's configuration, and other workflows that compile.
func TestProfilesAnywhereFlagsInCargosConfigurationAndWorkflowsThatCompile(t *testing.T) {
	a := newApp(t)
	a.write("probe/Cargo.toml", "[package]\nname = \"probe\"\nversion = \"0.1.0\"\n\n[profile.release]\nlto = true\n")
	a.expect("[]", "a profile in a manifest no workspace compiles (a fixture, a spike)")
	a.write("tools/Cargo.toml", "[package]\nname = \"tools\"\nversion = \"0.1.0\"\n\n[profile.release]\nlto = true\n")
	a.expect("[P1]", "a profile in a package that is its workspace's Cargo root")
	a = newApp(t)
	a.write(".cargo/config.toml", "[build]\nrustflags = [\"-C\", \"target-cpu=native\"]\n")
	a.expect("[P6]", "flags in Cargo's configuration")
	a.write(".cargo/config.toml", "[profile.release]\ndebug = 1\n")
	a.expect("[P6]", "a profile in Cargo's configuration")
	a.write(".cargo/config.toml", "[net]\ngit-fetch-with-cli = true\n")
	a.expect("[]", "Cargo's configuration with nothing that changes what is compiled")
	a.write(".github/workflows/lint.yml", "on:\n  push:\njobs:\n  a:\n    steps:\n      - run: cargo clippy --release\n")
	a.expect("[C2]", "a workflow a push starts that compiles")
	a.write(".github/workflows/lint.yml", "on:\n  workflow_dispatch:\njobs:\n  a:\n    steps:\n      - run: cargo clippy --release\n")
	a.expect("[]", "a workflow only asked for")
	a.write(".github/workflows/lint.yml", "on:\n  push:\njobs:\n  a:\n    steps:\n      - run: echo hello\n")
	a.expect("[]", "a workflow a push starts that compiles nothing")
}

// G1, 11 December: what a build reads is named in its workspace's 'reads'. GenRight's reads left out src-tauri,
// ViewRight's and MailRight's crates read ../legal and ../shared: each passed on stale inputs.
func TestWhatABuildReadsIsInItsReads(t *testing.T) {
	a := newApp(t)
	a.write("shared/util/Cargo.toml", "[package]\nname = \"util\"\nversion = \"0.1.0\"\n")
	a.add("app/crates/core/Cargo.toml", "\n[dependencies]\nutil = { path = \"../../../shared/util\" }\n")
	a.expect("[S1]", "a path dependency outside the workspace's reads")
	a.steps(func(cfg map[string]any) { workspace(cfg, 0)["reads"] = []string{"app", "shared"} })
	a.expect("[]", "the path dependency named in reads")
	a.write("shared/util/Cargo.toml", "[package]\nname = \"util\"\nversion = \"0.1.0\"\n\n[dependencies]\nmore = { path = \"../../legal\" }\n")
	a.write("legal/Cargo.toml", "[package]\nname = \"more\"\nversion = \"0.1.0\"\n")
	a.expect("[S1]", "a crate reached through another path dependency")

	a = newApp(t)
	a.write("app/crates/core/src/lib.rs", "pub const TERMS: &str = include_str!(\"../../../../legal/terms.txt\");\n")
	a.write("legal/terms.txt", "terms\n")
	a.expect("[S1]", "a file included from outside the reads")
	a.write("app/crates/core/src/lib.rs", "pub const TERMS: &str = include_str!(\"../terms.txt\");\n")
	a.expect("[]", "a file included from inside them")

	// Another Cargo root under the workspace's folder (a probe with its own lock) is not compiled by it.
	a.write("app/probe/Cargo.toml", "[workspace]\n\n[package]\nname = \"probe\"\nversion = \"0.1.0\"\n")
	a.write("app/probe/src/main.rs", "const T: &str = include_str!(\"../../../legal/terms.txt\");\nfn main() {}\n")
	a.expect("[]", "a Cargo root of its own inside the folder")
	// A member the workspace's root names, outside its reads.
	a.write("app/Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"crates/core\", \"../legal/*\"]\n"+release)
	a.write("legal/notice/Cargo.toml", "[package]\nname = \"notice\"\nversion = \"0.1.0\"\n")
	a.expect("[S1]", "a member outside the reads")
}

// G7, 11 December: a build script's side effects, and the variables a build reads.
func TestABuildScriptsSideEffectsAndTheVariablesABuildReads(t *testing.T) {
	for _, c := range []struct{ script, want, when string }{
		{"fn main() { println!(\"cargo:rerun-if-changed=../../.cache/tauri-dev/x\"); }\n", "[B2]", "a watched path the commit does not have (ViewRight)"},
		{"fn main() { println!(\"cargo:rerun-if-changed=src/schema.sql\"); }\n", "[]", "a watched path the commit has"},
		{"const DEV: &str = \"../../.cache/dev.json\";\nfn main() { println!(\"cargo:rerun-if-changed={DEV}\"); }\n", "[B2]", "a watched path named by a constant (ViewRight)"},
		{"fn main() { let _ = ureq::get(\"https://x/model.onnx\"); }\n", "[B2]", "a download (MailRight)"},
		{"fn main() { std::fs::write(\"src/gen.rs\", \"\").unwrap(); }\n", "[B2]", "a write into the source"},
		{"fn main() { let o = std::env::var(\"OUT_DIR\").unwrap(); std::fs::write(o + \"/gen.rs\", \"\").unwrap(); }\n", "[]", "a write into OUT_DIR"},
		{"fn main() { let _ = std::env::var(\"SENTRY_DSN\"); }\n", "[S6]", "a variable the step list does not name"},
	} {
		a := newApp(t)
		a.write("app/crates/core/src/schema.sql", "\n")
		a.write("app/crates/core/build.rs", c.script)
		a.expect(c.want, c.when)
	}
	a := newApp(t)
	a.write("app/crates/core/src/lib.rs", "pub const KEY: &str = env!(\"API_KEY\");\npub const V: &str = env!(\"CARGO_PKG_VERSION\");\n")
	a.expect("[S6]", "a variable a compile reads")
	a.steps(func(cfg map[string]any) { cfg["env"] = []string{"API_KEY"} })
	a.expect("[]", "the variable named in 'env'")
}

// G7: a Tauri app's frontend, sidecars and resources are made by its steps; the lint, the test compile and the
// tests are there; nothing names Cargo's own build folder.
func TestATauriAppsInputsTheStepsAndCargosOwnFolder(t *testing.T) {
	conf := func(dist string, bins string) string {
		return `{"build":{"frontendDist":"` + dist + `"},"bundle":{"externalBin":[` + bins + `]}}`
	}
	a := newApp(t)
	a.write("desk/src-tauri/tauri.conf.json", conf("../dist", ""))
	a.expect("[]", "a frontend the setup step makes")
	a.write("desk/src-tauri/tauri.conf.json", conf("../build", ""))
	a.expect("[S3]", "a frontend nothing makes")
	a.write("desk/src-tauri/tauri.conf.json", conf("../dist", `"binaries/engine"`))
	a.expect("[S3]", "a sidecar no step before packaging has")
	a.steps(func(cfg map[string]any) {
		ws := workspace(cfg, 2)
		for _, stage := range []string{"b", "build"} {
			var cleared []any
			for _, cmd := range ws[stage].([]any) {
				cleared = append(cleared, `TAURI_CONFIG={"bundle":{"externalBin":[]}} `+cmd.(string))
			}
			ws[stage] = cleared
		}
		ws["package"] = []any{map[string]any{"cmd": "node stage-sidecars.js", "outputs": []string{"binaries"}}}
	})
	a.expect("[]", "b and build leave the sidecar out and a package step makes it")

	a = newApp(t)
	a.steps(func(cfg map[string]any) { delete(workspace(cfg, 1), "tests") })
	a.expect("[S5]", "a workspace with no tests step")
	a.steps(func(cfg map[string]any) { workspace(cfg, 1)["tests"] = []any{} })
	a.expect("[]", "tests named as run elsewhere: an end-to-end harness that needs the installed app (C6)")
	a = newApp(t)
	a.write("scripts/release.sh", "cp target/release/app dist/\n")
	a.expect("[R3]", "a script that looks in Cargo's own build folder")
	a = newApp(t)
	a.write("scripts/sync.mjs", "// Staging scripts hardcoding target/release\n"+
		"if (/target[\\\\/]release/.test(raw) && !/CARGO_TARGET_DIR/.test(raw)) findings.push(\"hardcodes target/release instead of reading CARGO_TARGET_DIR\");\n")
	a.expect("[]", "a detector of this rule: its comment and its message name target/release, and look nowhere (RightKit app-sync.mjs, 13 December)")
	a.write("scripts/sync.mjs", "// reads the build\nconst app = path.join(root, \"target/release/app\");\n")
	a.expect("[R3]", "a comment above it does not hide a lookup on the next line")
}

// 11 December (Savant, Gemini): four rules said too much or too little.
func TestTheCheckerSaysNoMoreThanItShould(t *testing.T) {
	a := newApp(t)
	a.write("app/crates/core/tests/refresh_matches_build.rs", "// git rev-parse HEAD is compared here\nfn main() { let _ = std::process::Command::new(\"git\"); }\n")
	a.expect("[]", "a test file whose name ends in build.rs (C3)")
	a.write("app/crates/core/build.rs", "fn main() { println!(\"cargo:rustc-env=BUILD_CHANNEL=stable\"); }\n")
	a.write("app/crates/core/src/lib.rs", "pub const CHANNEL: &str = env!(\"BUILD_CHANNEL\");\n")
	a.expect("[]", "a variable the crate's own build script sets (C4)")
	a.write("docs/results/run.sh", "./target/release/app --bench\n")
	a.write("scripts/release.test.mjs", "assert(!out.includes('target/release'))\n")
	a.expect("[]", "target/release in a document and in a test (C5)")
	a.steps(func(cfg map[string]any) {
		ws := workspace(cfg, 0)
		ws["build"] = []any{"cargo build --workspace --locked --offline --release --all-features"}
	})
	a.expect("[P4]", "a compile with every feature on")
}

// The owner, 11 December, Option B: every workspace's Cargo root has `[profile.release]` with strip = "symbols"
// and nothing else of its own.
func TestTheReleaseProfileIsTheOneTableEverywhere(t *testing.T) {
	a := newApp(t)
	a.write("tools/Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"tool\"]\n")
	a.expect("[P1]", "a workspace without the table")
	a.write("tools/Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"tool\"]\n"+release+"panic = \"unwind\"\n")
	a.expect("[]", "the table with Cargo's own default beside it")
	a.write("tools/Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"tool\"]\n"+release+"lto = \"thin\"\n")
	a.expect("[P1]", "the table with a setting of its own beside it")
}

func TestR3TargetVariablesCannotHideLookups(t *testing.T) {
	a := newApp(t)
	a.write("scripts/sync.mjs", "const out = process.env.CARGO_TARGET_DIR || \"target/release/app\";\n")
	a.expect("[R3]", "a fallback to a local output is still a lookup")
	a.write("scripts/sync.mjs", "const app = read(\"target/release/app\"); // GATE_TARGET_DIR\n")
	a.expect("[R3]", "a trailing comment cannot hide a real lookup")
	a.write("scripts/sync.mjs", "/*\n * target/release is obsolete\n */\n")
	a.expect("[]", "a multiline comment")
	a.write("scripts/sync.mjs", "/*\n * output\n */ copy(\"target/release/app\");\n")
	a.expect("[R3]", "a lookup after a multiline comment")
	a.write("scripts/sync.mjs", `warn("hardcodes target/release instead of reading GATE_TARGET_DIR")`)
	a.expect("[]", "the gate diagnostic")
	a.write("scripts/stage.mjs", `/* note */ copy("target\\release\\app");`)
	a.expect("[R3]", "inline block comment")
	a.write("scripts/stage.mjs", `warn("hardcodes target/release instead of reading CARGO_TARGET_DIR"); copy("target/release/app");`)
	a.expect("[R3]", "lookup beside a diagnostic")
	a.write("scripts/stage.mjs", `copy(path.join(process.env.CARGO_TARGET_DIR, "release", "app"));`)
	a.expect("[]", "gate-relative release path")
}

// An explicit non-Rust declaration cannot acquire every Cargo root below its directory. A conservative/default
// declaration keeps Rust's lock, dependency and Class B checks, so this scope is a capability rather than a guess.
func TestNodeWorkspaceDoesNotClaimIncidentalCargoRoots(t *testing.T) {
	a := newApp(t)
	a.write("web/test.mjs", "import assert from 'node:assert'; assert.equal(1, 1);\n")
	a.write("Cargo.toml", "[workspace]\nmembers = []\n")
	a.steps(func(cfg map[string]any) {
		cfg["workspaces"] = append(cfg["workspaces"].([]any), map[string]any{"id": "web", "kind": "node", "dir": ".", "reads": []string{"web"}, "tests": []any{"node --test web/test.mjs"}})
	})
	a.expect("[]", "Node capability beneath an unrelated Cargo manifest")
	a.steps(func(cfg map[string]any) { workspace(cfg, 3)["kind"] = "cargo" })
	if got := a.broken(); !strings.Contains(got, "P1") || !strings.Contains(got, "S1") {
		t.Fatalf("Cargo capability no longer checks its profile and inputs: %s", got)
	}
}

func TestProductionEffectsAreOutsideOrdinaryBuilds(t *testing.T) {
	for _, tc := range []struct{ command, scripts, want string }{
		{"node build.js", "", "[]"},
		{"node build.js && npm run deploy", "", "[B3]"},
		{"pnpm run build", `"build":"pnpm run bundle","bundle":"wrangler deploy"`, "[B3]"},
		{"npm run build", `"build":"node build.js","postbuild":"systemctl restart demo"`, "[B3]"},
		{"npm run build", `"build":"npm run bundle","bundle":"npm run build","deploy":"wrangler deploy"`, "[]"},
		{"node build.js && aws cloudfront create-invalidation --paths /*", "", "[B3]"},
		{"npm run deploy-preview-local", "", "[]"},
		{"node build.js --name=deploy", "", "[]"},
	} {
		a := newApp(t)
		a.write("web/package.json", `{"scripts":{`+tc.scripts+`}}`)
		a.steps(func(config map[string]any) {
			config["workspaces"] = []map[string]any{{"id": "web", "kind": "node", "dir": "web", "reads": []string{"web"}, "build": []string{tc.command}}}
		})
		a.expect(tc.want, tc.command)
	}
}
