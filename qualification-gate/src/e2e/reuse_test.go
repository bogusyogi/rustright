package e2e_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// From acceptance/test_fixes.py (ReuseHoldsTheCommitsOwnBuild, RebuildsTheGateCauses), ported 11 December
// 2026. A step is reused only when the target holds that commit's build of it, whichever commit was built there
// since. And what the gate's own doing rebuilds (GATE_COMMIT, the copy's HEAD) is let through by the audit.

// twoCrates writes a Cargo workspace of two crates, app on core_lib, and returns its step list, not yet
// written: the caller changes it, writes it and commits.
func twoCrates(t *testing.T, standin bool) (*envBox, map[string]any) {
	t.Helper()
	requireCargo(t)
	b := newBox(t)
	if standin {
		if code, out, errOut := b.gate("standin", "install"); code != 0 {
			t.Fatalf("gate standin install: %d %s%s", code, out, errOut)
		}
	}
	b.write("Cargo.toml", "[workspace]\nmembers = [\"core\", \"app\"]\nresolver = \"2\"\n")
	b.write("core/Cargo.toml", "[package]\nname = \"core_lib\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("core/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n")
	b.write("app/Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\ncore_lib = { path = \"../core\" }\n")
	b.write("app/src/main.rs", "fn main() {\n    println!(\"{}\", core_lib::two());\n}\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	checks := []any{map[string]any{"id": "manifest", "reads": []any{"Cargo.toml"}, "cmd": stepCmd("needs", "Cargo.toml")}}
	if hasRustfmt(b) {
		checks = append(checks, map[string]any{"id": "fmt", "cmd": "cargo fmt --all -- --check", "reads": []any{"core", "app", "Cargo.toml"}})
	}
	return b, map[string]any{"checks": checks, "workspaces": []any{map[string]any{"id": "main", "dir": ".",
		"reads": []any{"core", "app", "Cargo.toml", "Cargo.lock"},
		"b":     []any{"cargo check --workspace --locked --release"},
		"build": []any{"cargo build --workspace --locked --release"}}}}
}

func hasRustfmt(b *envBox) bool {
	c := exec.Command("cargo", "fmt", "--version")
	c.Env = b.envList()
	return c.Run() == nil
}

func mainWorkspace(cfg map[string]any) map[string]any {
	return cfg["workspaces"].([]any)[0].(map[string]any)
}

func committed(b *envBox, cfg map[string]any, msg string) string {
	b.writeConfig(cfg)
	return b.commit(msg)
}

// runTo asks for one commit and returns its job's result, or the reply if nothing had to run.
func runTo(t *testing.T, b *envBox, to, sha string) map[string]any {
	t.Helper()
	_, reply := b.runJSON(to, "--commit", sha)
	if reply["status"] != "queued" {
		return reply
	}
	_, results := b.waitJobs(reply)
	return results[0]
}

func TestReuseAPackageOfOneCommitHoldsThatCommitsBinary(t *testing.T) {
	b, cfg := twoCrates(t, true)
	mainWorkspace(cfg)["build"] = []any{map[string]any{"cmd": "cargo build --workspace --locked --release", "outputs": []any{"release/app" + exeExt}}}
	mainWorkspace(cfg)["package"] = []any{map[string]any{"cmd": stepCmd("capture", "app", "said.txt"), "outputs": []any{"said.txt"}}}
	first := committed(b, cfg, "prints 2")
	b.write("core/src/lib.rs", "pub fn two() -> u32 {\n    3\n}\n")
	second := b.commit("prints 3")
	b.startServices()
	for _, sha := range []string{first, second} {
		if result := runTo(t, b, "build", sha); result["status"] != "pass" {
			t.Fatalf("building %s: %v", sha, result)
		}
	}
	result := runTo(t, b, "package", first)
	step := stepNamed(result, "package:1")
	if result["status"] != "pass" || step == nil {
		t.Fatalf("the package of the first commit: %v", result)
	}
	said, _ := os.ReadFile(filepath.Join(b.home, "artifacts", step["key"].(string), "said.txt"))
	if strings.TrimSpace(string(said)) != "2" {
		t.Fatalf("the package of the first commit holds the second commit's binary: it says %q", said)
	}
}

func TestReuseAClassBRecordIsReplacedWhenAnotherCommitBuilds(t *testing.T) {
	b, cfg := twoCrates(t, true)
	mainWorkspace(cfg)["b"] = []any{"cargo test --workspace --locked --release --no-run"}
	mainWorkspace(cfg)["build"] = []any{}
	mainWorkspace(cfg)["tests"] = []any{"cargo test --workspace --locked --release --lib --bins --tests"}
	b.write("core/src/lib.rs", "pub fn two() -> u32 {\n    3\n}\n\n#[test]\nfn is_two() {\n    assert_eq!(two(), 2);\n}\n")
	broken := committed(b, cfg, "a failing test")
	b.write("core/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n\n#[test]\nfn is_two() {\n    assert_eq!(two(), 2);\n}\n")
	fixed := b.commit("fixed")
	b.startServices()
	runTo(t, b, "b", broken)
	if result := runTo(t, b, "b", fixed); result["status"] != "pass" {
		t.Fatalf("the fixed commit: %v", result)
	}
	result := runTo(t, b, "b", broken)
	if result["steps"] == nil {
		t.Fatalf("the broken commit again: %v", result)
	}
	if built := stepNamed(result, "b:1"); built["status"] == "cached" {
		t.Fatalf("the target holds the other commit's test build, and the step was reused: %v", built)
	}
	if tail, _ := stepNamed(result, "test:1")["tail"].(string); strings.Contains(tail, "tried to compile") {
		t.Fatalf("the tests had to compile: %s", tail)
	}
}

func TestReuseTestsRunAgainWhenTheStepsThatBuildWhatTheyTestChange(t *testing.T) {
	b := newBox(t)
	ws := map[string]any{"id": "ws1", "dir": "ws1", "reads": []string{"ws1"},
		"b": []string{stepCmd("made", "bin.txt", "good")}, "tests": []string{stepCmd("wants", "bin.txt", "good")}}
	cfg := map[string]any{"checks": []map[string]any{{"id": "ok", "reads": []string{"ws1"}, "cmd": stepCmd("pass")}}, "workspaces": []map[string]any{ws}}
	b.write("ws1/src.txt", "one\n")
	b.writeConfig(cfg)
	b.commit("builds good")
	b.startServices()
	_, reply := b.runJSON("b")
	if code, results := b.waitJobs(reply); reply["status"] != "queued" || code != 0 {
		t.Fatalf("the first build: %v %v", reply, results)
	}
	ws["b"] = []string{stepCmd("made", "bin.txt", "bad")}
	b.writeConfig(cfg)
	b.commit("builds bad, same files")
	_, reply = b.runJSON("b")
	_, results := b.waitJobs(reply)
	if len(results) != 1 || stepNamed(results[0], "b:1")["status"] != "pass" || stepNamed(results[0], "test:1")["status"] != "fail" {
		t.Fatalf("the tests' pass was reused against what another command built: %v %v", reply, results)
	}
}

func TestReuseAStepThatRewritesAnotherStepsOutputTakesAwayItsRecord(t *testing.T) {
	b := newBox(t)
	made := func(text string) map[string]any {
		return map[string]any{"cmd": stepCmd("made", "out.txt", text), "outputs": []string{"out.txt"}}
	}
	b.write("ws1/src.txt", "one\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "reads": []string{"ws1"}, "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws1", "dir": "ws1", "reads": []string{"ws1"}, "b": []string{stepCmd("pass")},
			"build": []map[string]any{made("one"), made("two")}}}})
	b.commit("two steps, one file")
	b.startServices()
	_, reply := b.runJSON("build")
	if code, results := b.waitJobs(reply); reply["status"] != "queued" || code != 0 {
		t.Fatalf("the first build: %v %v", reply, results)
	}
	// The target now holds the second step's file, so it does not hold the first step's build: that step is
	// not reused.
	_, reply = b.runJSON("build")
	jobs, _ := reply["jobs"].([]any)
	if len(jobs) != 1 || fmt.Sprint(jobs[0].(map[string]any)["steps"]) != "[build:1]" {
		t.Fatalf("the same request again: %v", reply)
	}
	b.waitJobs(reply)
}

const gitWatch = `use std::{env, fs, path::PathBuf};

fn main() {
    let mut dir = PathBuf::from(env::var("CARGO_MANIFEST_DIR").unwrap());
    loop {
        let git = dir.join(".git");
        if git.is_dir() {
            println!("cargo:rerun-if-changed={}", git.join("HEAD").display());
            return;
        }
        if git.is_file() {
            let text = fs::read_to_string(&git).unwrap();
            if let Some(found) = text.trim().strip_prefix("gitdir: ") {
                println!("cargo:rerun-if-changed={}", dir.join(found).join("HEAD").display());
            }
            return;
        }
        if !dir.pop() {
            return;
        }
    }
}
`

// threeCommits builds three commits in a row; app changes in each, core does not, except through the commit.
// Each must pass, the same request again must run nothing, and the audit must note nothing as unexplained.
func threeCommits(t *testing.T, files map[string]string, standin bool, steps map[string]any) map[string]any {
	t.Helper()
	b, cfg := twoCrates(t, standin)
	for path, text := range files {
		b.write(path, text)
	}
	for k, v := range steps {
		mainWorkspace(cfg)[k] = v
	}
	if hasRustfmt(b) {
		cargoIn(b, b.repo, "fmt", "--all")
	}
	committed(b, cfg, "reads the commit")
	if standin {
		b.startServices()
	} else {
		b.startService("serve")
	}
	var last map[string]any
	for n := 0; n < 3; n++ {
		if n > 0 {
			src, _ := os.ReadFile(filepath.Join(b.repo, "app", "src", "main.rs"))
			b.write("app/src/main.rs", string(src)+fmt.Sprintf("// %d\n", n))
			b.commit(fmt.Sprintf("app %d", n))
		}
		_, reply := b.runJSON("build")
		if reply["status"] != "queued" {
			t.Fatalf("commit %d: %v", n, reply)
		}
		// Every request installs the gate's compiler guards, so a job runs without the stand-in only if it is taken
		// away after the request was planned and before the broker takes the job.
		var broker *exec.Cmd
		if !standin {
			if err := os.Remove(filepath.Join(b.home, "bin", "gate-rustc"+exeExt)); err != nil {
				t.Fatalf("commit %d: the request installed no stand-in to take away: %v", n, err)
			}
			b.startService("broker")
			broker = b.procs[len(b.procs)-1]
		}
		code, results := b.waitJobs(reply)
		if broker != nil {
			_ = broker.Process.Kill()
			_, _ = broker.Process.Wait()
		}
		if code != 0 || results[0]["status"] != "pass" {
			t.Fatalf("commit %d: %d %v", n, code, results)
		}
		if _, again := b.runJSON("build"); again["status"] != "pass" || len(again["jobs"].([]any)) != 0 {
			t.Fatalf("commit %d, the same request again: %v", n, again)
		}
		last = results[0]
		// What the gate's own doing rebuilt is accounted for: nothing is noted as unexplained, for any of the
		// commits. (Until 11 December only the last was looked at, and the audit forgot its marks after a noted
		// rebuild, so the third commit was silent whatever the second had found: Gemini's review, finding 3.)
		for _, s := range last["steps"].([]any) {
			if cache, _ := s.(map[string]any)["cache"].(map[string]any); cache != nil {
				if noted, _ := cache["unexpected"].([]any); len(noted) != 0 {
					t.Fatalf("commit %d: the audit noted a rebuild the gate itself caused: %v", n, s)
				}
			}
		}
	}
	return last
}

func TestRebuildsABuildScriptWatchingHeadRebuildsOnEachCommitAndIsLetThrough(t *testing.T) {
	threeCommits(t, map[string]string{"core/build.rs": gitWatch}, true, nil)
}

func TestRebuildsABuildScriptNamingDotGitHeadByPathRebuildsOnlyOnANewCommit(t *testing.T) {
	// Many build scripts hard-code the path. In a plain clone `.git` is a folder; in the gate's copy it must be
	// one too, or Cargo watches a file that is never there and runs the script on every build.
	threeCommits(t, map[string]string{"core/build.rs": "fn main() {\n    println!(\"cargo:rerun-if-changed=../.git/HEAD\");\n}\n"}, true,
		map[string]any{"b": []any{"cargo test --workspace --locked --release --no-run"},
			"tests": []any{"cargo test --workspace --locked --release --lib --bins --tests"}})
}

func TestRebuildsWithoutTheStandInTheAuditAfterTheStepLetsItThroughToo(t *testing.T) {
	// With the stand-in, each compile is judged as it starts and the audit after the step defers to it. Without
	// it, that audit alone must know the gate rewrote HEAD and GATE_COMMIT.
	if result := threeCommits(t, map[string]string{"core/build.rs": gitWatch}, false, nil); result["standin"] != false {
		t.Fatalf("the job ran with the stand-in: %v", result["standin"])
	}
}

func TestRebuildsACrateReadingGateCommitRebuildsOnEachCommitAndIsLetThrough(t *testing.T) {
	result := threeCommits(t, map[string]string{
		"core/src/lib.rs": "pub fn two() -> u32 {\n    2\n}\n\npub fn commit() -> &'static str {\n    option_env!(\"GATE_COMMIT\").unwrap_or(\"none\")\n}\n",
		"app/src/main.rs": "fn main() {\n    println!(\"{} {}\", core_lib::two(), core_lib::commit());\n}\n"}, true, nil)
	out, err := exec.Command(filepath.Join(result["target"].(string), "release", "app"+exeExt)).Output()
	if err != nil || fmt.Sprint(strings.Fields(string(out))) != fmt.Sprint([]string{"2", result["commit"].(string)}) {
		t.Fatalf("the binary of the last commit says %q (%v), not 2 and %v", out, err, result["commit"])
	}
}

func TestRebuildsABuildScriptAddedToADependencyIsLetThrough(t *testing.T) {
	// A build script gives core a new name, and so app too: app was never built under its new name, and core,
	// rebuilt in this very step, accounts for it.
	b, cfg := twoCrates(t, true)
	committed(b, cfg, "workspace")
	b.startServices()
	for n := 0; n < 2; n++ {
		if n > 0 {
			b.write("core/build.rs", "fn main() {}\n")
			b.commit("a build script")
		}
		_, reply := b.runJSON("build")
		if code, results := b.waitJobs(reply); code != 0 || len(results) != 1 || results[0]["status"] != "pass" {
			t.Fatalf("build %d: %v %v", n, reply, results)
		}
	}
}

func TestRebuildsABuildScriptWatchingAFolderOutsideItsPackageIsLetThrough(t *testing.T) {
	b, cfg := twoCrates(t, true)
	b.write("core/build.rs", "fn main() {\n    println!(\"cargo:rerun-if-changed=../shared\");\n}\n")
	b.write("shared/data.txt", "one\n")
	mainWorkspace(cfg)["reads"] = append(mainWorkspace(cfg)["reads"].([]any), "shared")
	committed(b, cfg, "watches a folder")
	b.startServices()
	for n := 0; n < 2; n++ {
		if n > 0 {
			b.write("shared/data.txt", "two\n")
			b.commit("a file in the watched folder")
		}
		_, reply := b.runJSON("build")
		if code, results := b.waitJobs(reply); code != 0 || len(results) != 1 || results[0]["status"] != "pass" {
			t.Fatalf("build %d: %v %v", n, reply, results)
		}
	}
}

func TestReuseANewFileInAnotherStepsOutputVoidsItsRecord(t *testing.T) {
	b := newBox(t)
	b.write("ws1/src.txt", "one\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "reads": []string{"ws1"}, "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws1", "dir": "ws1", "reads": []string{"ws1"}, "b": []string{stepCmd("pass")},
			"build": []map[string]any{
				{"cmd": stepCmd("step", b.ledger, "first", "src.txt", "0"), "outputs": []string{"release"}},
				{"cmd": stepCmd("step", b.ledger, "second", "src.txt", "0"), "outputs": []string{"release/second.out"}},
			}}},
	})
	b.commit("the second step adds a file to the first step's output directory")
	b.startServices()
	_, reply := b.runJSON("build")
	code, results := b.waitJobs(reply)
	if code != 0 || len(results) != 1 || results[0]["status"] != "pass" {
		t.Fatalf("the first build: %v %v", reply, results)
	}
	target := results[0]["target"].(string)
	for _, name := range []string{"first.out", "second.out"} {
		if data, err := os.ReadFile(filepath.Join(target, "release", name)); err != nil || string(data) != "one\n" {
			t.Fatalf("release/%s: %q %v", name, data, err)
		}
	}
	marker := readJSONFile(t, filepath.Join(target, ".gate-last-built.json"))
	if _, stale := marker["build:1"]; stale {
		t.Fatal("a new file in a declared output kept its old record")
	}
	if _, ok := marker["build:2"]; !ok {
		t.Fatal("the step adding the new file lost its own record")
	}
	_, reply = b.runJSON("build")
	jobs, _ := reply["jobs"].([]any)
	if len(jobs) != 1 || fmt.Sprint(jobs[0].(map[string]any)["steps"]) != "[build:1]" {
		t.Fatalf("unexpected repeat plan: %v", reply)
	}
	if code, results := b.waitJobs(reply); code != 0 {
		t.Fatalf("the repeat failed: %v", results)
	}
}
