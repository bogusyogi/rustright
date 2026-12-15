package e2e_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Rows L149 (response files reached through the packaged command), L166 (a control that fails for the wrong reason is
// no catch), L167 (a catch must say the rule it was written for), L171 (a web build that really builds), L186 (the
// real stored answer names `build`) and L194 (a path below an alias, not made yet).

// ssotNativeBRustdoc is the program the stand-in is started as, read from the step's environment by the shell.
func ssotNativeBRustdoc() string {
	if runtime.GOOS == "windows" {
		return `"%RUSTDOC%"`
	}
	return `"$RUSTDOC"`
}

// ssotNativeBInstall installs the compiler stand-ins into the box's home and writes the one source file the steps
// document. The real rustdoc is the one on the machine's PATH.
func ssotNativeBInstall(t *testing.T, b *envBox) {
	t.Helper()
	if _, err := exec.LookPath("rustdoc"); err != nil {
		t.Fatalf("rustdoc is needed to compile a real documentation target: %v", err)
	}
	if code, out, errOut := b.gate("standin", "install"); code != 0 {
		t.Fatalf("gate standin install: %d %s%s", code, out, errOut)
	}
	b.write("small.rs", "/// one\npub fn one() -> u32 {\n    1\n}\n")
}

// ssotNativeBConfig is a step list with one workspace whose b steps are the given commands.
func ssotNativeBConfig(b *envBox, steps ...string) {
	list := make([]any, 0, len(steps))
	for _, s := range steps {
		list = append(list, s)
	}
	b.writeConfig(map[string]any{
		"checks": []any{map[string]any{"id": "ok", "cmd": stepCmd("pass"), "reads": []any{"small.rs"}}},
		"workspaces": []any{map[string]any{"id": "main", "dir": ".", "reads": []any{"small.rs", "args.rsp"},
			"b": list}},
	})
}

// ssotNativeBAttempt asks for the b stage and returns how the wait ended and the job's result.
func ssotNativeBAttempt(t *testing.T, b *envBox) (int, map[string]any) {
	t.Helper()
	_, reply := b.runJSON("b")
	if reply["status"] != "queued" {
		t.Fatalf("the request: %v", reply)
	}
	code, results := b.waitJobs(reply)
	return code, results[0]
}

// ssotNativeBLastTail is what the job's last step said when it ended.
func ssotNativeBLastTail(result map[string]any) string {
	steps, _ := result["steps"].([]any)
	if len(steps) == 0 {
		return ""
	}
	tail, _ := steps[len(steps)-1].(map[string]any)["tail"].(string)
	return tail
}

// ssotNativeBResponseFile writes the response file Cargo hands rustdoc: one argument a line.
func ssotNativeBResponseFile(b *envBox, outDir string) {
	b.t.Helper()
	// Keep the output flag past Windows' 32,767-character direct command limit.
	var args strings.Builder
	for i := 0; i < 1400; i++ {
		fmt.Fprintf(&args, "--cfg\nacceptance_feature_%04d\n", i)
	}
	if args.Len() <= 32767 {
		b.t.Fatal("response fixture is no longer wider than the Windows command line")
	}
	args.WriteString(strings.Join([]string{"--crate-name", "small", "--edition", "2021", "--crate-type", "lib", "small.rs", "--out-dir", outDir}, "\n") + "\n")
	b.t.Logf("rustdoc response-file bytes=%d sha256=%x output=%s", args.Len(), sha256.Sum256([]byte(args.String())), outDir)
	b.write("args.rsp", args.String())
}

// L149: Cargo hands a long rustdoc line over as one response file, and the stand-in took its first word for the
// program to run (the Dell, 11 December), then, once it read the file, passed on what it never looked at. What a
// response file holds is held to the same rules as the same words on the command line: a documentation folder under
// the gate's target is let through, and a profile the gate never builds, or a folder outside both, is refused.
func TestL149AResponseFileIsHeldToTheRulesOfTheLineItStandsFor(t *testing.T) {
	b := newBox(t)
	ssotNativeBInstall(t, b)
	call := ssotNativeBRustdoc() + " @args.rsp"
	b.write("args.rsp", "--version\n")
	ssotNativeBConfig(b, stepCmd("pass"))
	b.commit("a first step, to learn the gate's target folder")
	b.startServices()
	code, first := ssotNativeBAttempt(t, b)
	target, _ := first["target"].(string)
	if code != 0 || first["status"] != "pass" || target == "" {
		t.Fatalf("the first job: %d %v", code, first)
	}

	// Good control: the same call, its words in a response file, into the documentation folder of the target.
	made := filepath.Join(target, "doc", "made")
	ssotNativeBResponseFile(b, made)
	ssotNativeBConfig(b, call)
	b.commit("a response file that documents into the target")
	code, ok := ssotNativeBAttempt(t, b)
	if code != 0 || ok["status"] != "pass" {
		t.Fatalf("a response file naming a folder the gate allows: %d %v\n%s", code, ok["status"], ssotNativeBLastTail(ok))
	}
	if !exists(filepath.Join(made, "small", "index.html")) {
		t.Fatalf("the real rustdoc did not run on the response file's words: nothing under %s", made)
	}

	// Defect arms: the same file, the same call, one fault each.
	for _, arm := range []struct{ name, out, said string }{
		{"a profile the gate never builds", filepath.Join(target, "debug", "deps"), "only the release profile is built, and this compile is in the 'debug' profile"},
		{"a folder outside the gate's", filepath.Join(b.tmp, "elsewhere", "doc"), "this documentation is written outside the gate's target and build folders"},
	} {
		ssotNativeBResponseFile(b, arm.out)
		b.commit("a response file naming " + arm.name)
		code, bad := ssotNativeBAttempt(t, b)
		if code != 1 || bad["status"] != "fail" || !strings.Contains(ssotNativeBLastTail(bad), "gate: refused: "+arm.said) {
			t.Fatalf("%s: %d %v\n%s", arm.name, code, bad["status"], ssotNativeBLastTail(bad))
		}
		if exists(arm.out) {
			t.Fatalf("%s: the call was passed on and wrote %s", arm.name, arm.out)
		}
	}
}

// L166: a refusal fixture is a catch only for the rule it was written for. A Class A check that asks for a compile is
// refused with the compile rule in the check lane, a check that starts with a program the machine lacks is turned away
// before it runs, with that, and a check that compiles nothing passes: the three are told apart by what each says.
func TestL166AClassACompileRefusalIsToldApartFromAMissingProgram(t *testing.T) {
	b := newBox(t)
	ssotNativeBInstall(t, b)
	b.write("Cargo.toml", "[workspace]\nmembers = [\"core\"]\nresolver = \"2\"\n")
	b.write("core/Cargo.toml", "[package]\nname = \"core_lib\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("core/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	checks := func(extra ...map[string]any) {
		list := []any{map[string]any{"id": "ok", "cmd": "cargo metadata --format-version 1 --offline", "reads": []any{"Cargo.toml", "core"}}}
		for _, c := range extra {
			list = append(list, c)
		}
		b.writeConfig(map[string]any{"checks": list})
	}
	failedChecks := func(reply map[string]any) map[string]map[string]any {
		all, _ := classA(reply)
		failed := map[string]map[string]any{}
		for _, c := range all {
			if c["status"] == "fail" {
				failed[fmt.Sprint(c["id"])] = c
			}
		}
		return failed
	}
	// Control: the checks that compile nothing pass, so a failure below is the added check's own.
	checks()
	b.commit("checks that compile nothing")
	b.startService("serve")
	if code, reply := b.runJSON("check"); code != 0 || reply["status"] != "pass" {
		t.Fatalf("the control checks: %d %v", code, reply)
	}

	// The seeded rule: a check that asks Cargo for a compile.
	checks(map[string]any{"id": "compiles", "cmd": "cargo check --workspace --offline", "reads": []any{"Cargo.toml", "core"}})
	b.commit("a check that compiles")
	code, reply := b.runJSON("check")
	failed := failedChecks(reply)
	tail, _ := failed["compiles"]["tail"].(string)
	if code != 1 || reply["status"] != "class-a-failed" || len(failed) != 1 ||
		!strings.Contains(tail, "this step tried to compile Rust. Class A checks and setup steps must not compile") {
		t.Fatalf("a Class A check that compiles: %d %v %v", code, reply["status"], failed)
	}
	var refused []string
	if raw, err := os.ReadFile(filepath.Join(b.home, "logs", "refused.log")); err == nil {
		refused = strings.Split(strings.TrimSpace(string(raw)), "\n")
	}
	if len(refused) != 1 || !strings.Contains(refused[0], "crate=core_lib") || !strings.Contains(refused[0], "lane=check") {
		t.Fatalf("the refusal was not recorded for the check lane: %q", refused)
	}

	// The wrong prerequisite: the same kind of check, which starts with a program that is not installed.
	checks(map[string]any{"id": "needs-pnpm", "cmd": "rk-ssot-no-such-pnpm build", "reads": []any{"Cargo.toml", "core"}})
	b.commit("a check whose first program is missing")
	code, reply = b.runJSON("check")
	said, _ := reply["error"].(string)
	if code != 2 || reply["status"] != "error" || strings.Contains(said, "must not compile") ||
		!strings.Contains(said, "programs the steps need are not on this machine: rk-ssot-no-such-pnpm") {
		t.Fatalf("a check with a missing program: %d %v", code, reply)
	}
	if raw, _ := os.ReadFile(filepath.Join(b.home, "logs", "refused.log")); strings.Count(string(raw), "\n") != 1 {
		t.Fatalf("a missing program was recorded as a refused compile: %q", raw)
	}
}

// ssotNativeBStored runs `gate stored` as a process and reads its one JSON answer.
func ssotNativeBStored(t *testing.T, b *envBox, args ...string) (int, map[string]any) {
	t.Helper()
	code, out, errOut := b.gate(append([]string{"stored", b.repo, "--workspace", "main"}, args...)...)
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("gate stored %v: %d %q %q", args, code, out, errOut)
	}
	return code, m
}

// L186: a fixture answered `compile` where the real producer answers `build`, and the consumer was green on the
// fixture. The real stored answer is pinned here: a stored build answers to=build whether it was asked for as
// compile or build, a stronger stage is answered as itself, a weaker one as check, and a commit that was only
// checked is refused for build with the step named.
func TestL186TheRealStoredAnswerNamesBuildForACompileRequest(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "one\n")
	b.writeConfig(map[string]any{
		"checks": []any{map[string]any{"id": "ok", "cmd": stepCmd("pass"), "reads": []any{"src.txt"}}},
		"workspaces": []any{map[string]any{"id": "main", "dir": ".", "reads": []any{"src.txt"},
			"b":     []any{stepCmd("pass")},
			"build": []any{map[string]any{"cmd": stepCmd("litter"), "outputs": []any{"bundle.bin"}}}}},
	})
	checked := b.commit("only checked")
	b.startServices()
	if code, reply := b.runJSON("check"); code != 0 || reply["status"] != "pass" {
		t.Fatalf("the check: %d %v", code, reply)
	}
	// Weaker: Class A passed and nothing was built.
	code, got := ssotNativeBStored(t, b, "--to", "compile")
	spaces, _ := got["workspaces"].(map[string]any)["main"].(map[string]any)
	if code != 1 || got["to"] != "build" || got["class_a"] != "pass" || !strings.Contains(fmt.Sprint(spaces["not_stored"]), "build:1") {
		t.Fatalf("a commit that was only checked, asked for compile: %d %v", code, got)
	}
	if code, got = ssotNativeBStored(t, b, "--to", "preflight"); code != 0 || got["to"] != "check" || got["commit"] != checked {
		t.Fatalf("a checked commit asked for preflight: %d %v", code, got)
	}

	// The build itself.
	if _, reply := b.runJSON("build"); reply["status"] != "queued" {
		t.Fatalf("the build: %v", reply)
	} else if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the build: %d %v", code, results)
	}
	for _, ask := range []string{"compile", "build"} {
		code, got = ssotNativeBStored(t, b, "--to", ask)
		kept, _ := got["workspaces"].(map[string]any)["main"].(map[string]any)["stored"].([]any)
		if code != 0 || got["to"] != "build" || got["class_a"] != "pass" || len(kept) != 1 ||
			kept[0].(map[string]any)["step"] != "build:1" || !strings.Contains(fmt.Sprint(kept[0]), "bundle.bin") {
			t.Fatalf("a stored build asked for as %s: %d %v", ask, code, got)
		}
	}
	// A stronger stage than the one asked for is answered as the stage asked, and a package is no more than the build.
	if code, got = ssotNativeBStored(t, b, "--to", "package"); code != 0 || got["to"] != "package" {
		t.Fatalf("a stored build asked for as package: %d %v", code, got)
	}
}

// L171: web repositories checked their JSON and nothing built. A node workspace runs its real build and its real test
// through the gate: the build writes its output into the gate's target folder, the output is stored by digest and
// handed back by `gate stored`, and a build that fails is a failed job, exit 1 and a refused `stored`.
func TestL171AWebBuildRunsMakesItsOutputAndItsFailureReachesTheLauncher(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Fatalf("node is needed to run a real web build: %v", err)
	}
	b := newBox(t)
	if code, out, errOut := b.gate("standin", "install"); code != 0 {
		t.Fatalf("gate standin install: %d %s%s", code, out, errOut)
	}
	b.write("web/input.txt", "frontend one\n")
	b.write("web/build.mjs", `import fs from "node:fs";
import path from "node:path";
const input = fs.readFileSync("web/input.txt", "utf8");
if (input.includes("BROKEN")) { console.error("web-build-error: the input is broken"); process.exit(1); }
const out = path.join(process.env.GATE_TARGET_DIR, "web", "asset.txt");
fs.mkdirSync(path.dirname(out), { recursive: true });
fs.writeFileSync(out, input);
console.log("web-build-ran=" + input.trim());
`)
	b.write("web/asset.test.mjs", `import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
test("the build made the committed frontend", () => {
  const made = fs.readFileSync(path.join(process.env.GATE_TARGET_DIR, "web", "asset.txt"), "utf8");
  assert.equal(made, fs.readFileSync("web/input.txt", "utf8"));
  console.log("web-test-saw=" + made.trim());
});
`)
	b.writeConfig(map[string]any{
		"checks": []any{map[string]any{"id": "ok", "cmd": stepCmd("pass"), "reads": []any{"web"}}},
		"workspaces": []any{map[string]any{"id": "main", "kind": "node", "dir": ".", "reads": []any{"web"},
			"build": []any{map[string]any{"cmd": "node web/build.mjs", "outputs": []any{"web/asset.txt"}}},
			"tests": []any{"node --test web/asset.test.mjs"}}},
	})
	good := b.commit("a web build")
	b.startServices()
	_, reply := b.runJSON("build")
	code, results := b.waitJobs(reply)
	if reply["status"] != "queued" || code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the web build: %d %v %v", code, reply, results)
	}
	read := func(step string) string {
		raw, _ := os.ReadFile(fmt.Sprint(stepNamed(results[0], step)["log"]))
		return string(raw)
	}
	asset := filepath.Join(results[0]["target"].(string), "web", "asset.txt")
	if got, _ := os.ReadFile(asset); string(got) != "frontend one\n" || !strings.Contains(read("build:1"), "web-build-ran=frontend one") ||
		!strings.Contains(read("test:1"), "web-test-saw=frontend one") {
		t.Fatalf("the build did not run or did not make its output: %q\n%s\n%s", got, read("build:1"), read("test:1"))
	}
	if code, out, _ := b.gate("stored", b.repo, "--to", "build", "--workspace", "main"); code != 0 || !strings.Contains(out, "web/asset.txt") || !strings.Contains(out, good) {
		t.Fatalf("the stored web output: %d %s", code, out)
	}

	// The same workspace, one fault: the build fails.
	b.write("web/input.txt", "BROKEN\n")
	broken := b.commit("a web build that fails")
	code, bad := b.runJSON("build")
	if bad["status"] != "queued" {
		t.Fatalf("the failing build: %d %v", code, bad)
	}
	code, results = b.waitJobs(bad)
	last := stepNamed(results[0], "build:1")
	if code != 1 || results[0]["status"] != "fail" || last["status"] != "fail" || !strings.Contains(fmt.Sprint(last["tail"]), "web-build-error: the input is broken") {
		t.Fatalf("a failing web build: %d %v %v", code, results[0]["status"], last)
	}
	if code, out, _ := b.gate("stored", b.repo, "--commit", broken, "--to", "build", "--workspace", "main"); code != 1 || !strings.Contains(out, "build:1") {
		t.Fatalf("the failed web build was answered as stored: %d %s", code, out)
	}
}

// ssotNativeBCopy copies the gate's source and the sample app beside it into a new folder, as the mutation harness
// lays out its own copies, leaving out the end-to-end tests, git's files and built programs.
func ssotNativeBCopy(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.Walk(from, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, path)
		if info.IsDir() {
			if n := info.Name(); n == ".git" || n == "target" || (n == "e2e" && filepath.Base(filepath.Dir(path)) == "src") {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(to, rel), 0o755)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, rel), raw, info.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
}

// L167: two findings overlapped so a fault survived, and a failure of any other check passed for the catch. The
// mutation executor itself is run as a process on a copy of the source with three mutations of one real fault, each
// naming a test that must fail for the rule it was written for: only the one whose test fails saying that rule is a
// catch; a failure that says something else, and a test that passes, are each NOT CAUGHT with their own reason.
func TestL167AMutationIsCaughtOnlyByItsOwnRule(t *testing.T) {
	src, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	ssotNativeBCopy(t, src, filepath.Join(work, "qualification-gate", "src"))
	ssotNativeBCopy(t, filepath.Join(src, "..", "sample-app"), filepath.Join(work, "qualification-gate", "sample-app"))
	fault := []map[string]string{{
		"old": "\t\t\t\t\tout = append(out, \"cargo-\"+w)",
		"new": "\t\t\t\t\tout = append(out, \"cargo-x\"+w)",
	}}
	arm := func(name, test, expect string) map[string]any {
		return map[string]any{"name": name, "file": "preflight.go", "changes": fault, "where": "unit", "tests": []string{test},
			"expect": expect, "why": "a fault in the programs a step names"}
	}
	raw, _ := json.Marshal([]map[string]any{
		arm("ssot-own-rule", "TestTheProgramsAStepNames", `names "cargo cargo-xdeny"`),
		arm("ssot-other-words", "TestTheProgramsAStepNames", "a message another rule would give"),
		arm("ssot-test-passes", "TestACargoThatIsNotCargosOwnIsNamed", "anything"),
	})
	if err := os.WriteFile(filepath.Join(work, "qualification-gate", "src", "selfcheck", "mutations.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("go", "run", "./selfcheck", "mutations", "ssot-own-rule", "ssot-other-words", "ssot-test-passes")
	c.Dir = filepath.Join(work, "qualification-gate", "src")
	c.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
	out, _ := c.CombinedOutput()
	text := string(out)
	// Each mutation's entry in the executor's list is its verdict line and the indented lines under it.
	verdict := func(name string) string {
		var block []string
		in := false
		for _, line := range strings.Split(text, "\n") {
			if line != "" && line[0] != ' ' {
				in = strings.HasSuffix(line, " "+name)
			}
			if in {
				block = append(block, line)
			}
		}
		return strings.Join(block, "\n")
	}
	if !strings.Contains(text, "caught       ssot-own-rule") {
		t.Fatalf("the control: the fault was not caught by the test that names its own rule:\n%s", text)
	}
	if !strings.Contains(text, "NOT CAUGHT   ssot-other-words") || !strings.Contains(verdict("ssot-other-words"), "the test failed, but not with: a message another rule would give") {
		t.Fatalf("a failure that does not say the intended rule counted as a catch:\n%s", text)
	}
	if !strings.Contains(text, "NOT CAUGHT   ssot-test-passes") || !strings.Contains(verdict("ssot-test-passes"), "its tests passed: TestACargoThatIsNotCargosOwnIsNamed") {
		t.Fatalf("a test that passed counted as a catch:\n%s", text)
	}
	if !strings.Contains(text, "2 mutation(s) not caught") {
		t.Fatalf("the executor did not count the two it did not catch:\n%s", text)
	}
}
