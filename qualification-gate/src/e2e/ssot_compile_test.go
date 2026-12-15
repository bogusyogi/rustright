package e2e_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The compile batch of the failure register (SSOT): each test below brings one recorded failure back on the real
// gate program and asserts what the register's row requires. Helpers are named ssotCompile*.

// ssotCompileNeedsCargo stops the test, as a failure and never a skip, when this machine has no Cargo: the
// recorded failures are about real Cargo compiles and a pretend version would observe nothing.
func ssotCompileNeedsCargo(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Fatalf("the test compiles real crates and this machine has no cargo: %v", err)
	}
}

// ssotCompileSecondHome is another gate home of the same account: its own GATE_HOME, services and Cargo home, and
// the account's cache folder of the first box, which is where the machine's one build folder is found.
func ssotCompileSecondHome(t *testing.T, first *envBox) *envBox {
	t.Helper()
	second := newBox(t)
	for _, name := range []string{"XDG_CACHE_HOME", "LOCALAPPDATA", "HOME", "RUSTUP_HOME"} {
		if value, set := first.env[name]; set {
			second.env[name] = value
		}
	}
	second.repo = first.repo // the same commit, the same registry: only the gate home differs
	if code, out, errOut := second.gate("standin", "install"); code != 0 {
		t.Fatalf("gate standin install in the second home: %d %s%s", code, out, errOut)
	}
	return second
}

// ssotCompileBuilt builds one workspace on a box and returns what Cargo compiled for it.
func ssotCompileBuilt(t *testing.T, b *envBox, ws string) []string {
	t.Helper()
	_, reply := b.runJSON("b", "--workspace", ws)
	if reply["status"] != "queued" {
		t.Fatalf("building %s: %v", ws, reply)
	}
	code, results := b.waitJobs(reply)
	if code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("building %s: %d %v", ws, code, results)
	}
	return compiledIn(t, results[0])
}

// L11 (SSOT 9097): an agent gave every run a cache of its own and four runs were cold. The gate allowed it, and its
// own message suggested it. Another gate home, and every folder a caller can name for Cargo, must leave the one
// build folder of the account where it is; an account the gate cannot name a cache folder for is refused.
func TestL11AnotherGateHomeAndACallersCacheFoldersDoNotMakeABuildCold(t *testing.T) {
	ssotCompileNeedsCargo(t)
	b := registryRepo(t)
	b.startServices()
	if got := ssotCompileBuilt(t, b, "one"); sorted(got) != "[one vend_a]" {
		t.Fatalf("the first build, in the first gate home, compiled: %v", got)
	}
	vendorUnits := unitsOf(b, "vend_a")
	if len(vendorUnits) == 0 {
		t.Fatalf("the first build left no compiled vend_a in the machine's build folder %s", b.buildDir())
	}

	// A second gate home of the same account, on the caller's attempt to choose other folders for Cargo.
	agent := ssotCompileSecondHome(t, b)
	redirected := filepath.Join(agent.tmp, "agent-chosen")
	agent.env["CARGO_TARGET_DIR"] = filepath.Join(redirected, "target")
	agent.env["CARGO_BUILD_BUILD_DIR"] = filepath.Join(redirected, "build")
	agent.env["CARGO_BUILD_TARGET_DIR"] = filepath.Join(redirected, "target2")
	agent.env["GATE_TARGET_DIR"] = filepath.Join(redirected, "gate-target")
	agent.env["GATE_BUILD_DIR"] = filepath.Join(redirected, "gate-build")
	agent.startServices()
	if agent.home == b.home {
		t.Fatalf("the second box has the first box's gate home %s", b.home)
	}
	if got := ssotCompileBuilt(t, agent, "two"); ssotCompileList(got) != "[two]" {
		t.Fatalf("the registry crate was compiled again in the second gate home, or in the folders the caller chose: %v", got)
	}
	asked := func(box *envBox) string {
		code, out, errOut := box.gate("paths", "--json")
		if code != 0 {
			t.Fatalf("gate paths: %d %s%s", code, out, errOut)
		}
		return out
	}
	if !strings.Contains(asked(agent), strings.ReplaceAll(b.buildDir(), `\`, `\\`)) {
		t.Fatalf("the second home names another build folder than %s: %s", b.buildDir(), asked(agent))
	}
	if after := unitsOf(b, "vend_a"); len(after) != len(vendorUnits) {
		t.Fatalf("the second gate home added compiled units of vend_a to the build folder: %v then %v", vendorUnits, after)
	}
	if _, err := os.Stat(redirected); err == nil {
		t.Fatalf("a folder the caller chose for Cargo was used: %s exists", redirected)
	}

	// The defect arm: an account the gate cannot name a cache folder for is refused, never given one of its own.
	for _, name := range []string{"HOME", "USERPROFILE", "LOCALAPPDATA"} {
		agent.env[name] = ""
	}
	agent.env["XDG_CACHE_HOME"] = "relative-cache-is-not-an-account-root"
	code, out, errOut := agent.gate("paths", "--json")
	if code != 1 || out != "" || !strings.Contains(errOut, "the account has no absolute cache or home directory; cannot choose its shared compiler directory") {
		t.Fatalf("gate paths with no account cache folder: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
}

// ssotCompileList is fmt.Sprint of a list of crates, for a comparison with a literal.
func ssotCompileList(crates []string) string { return "[" + strings.Join(crates, " ") + "]" }

// ssotCompileGitShim builds the program that stands in for git on the PATH of a box: it logs every call and runs
// the real git. It returns the log's path. Both the gate's client and its services started afterwards see it.
func ssotCompileGitShim(t *testing.T, b *envBox) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(b.tmp, "git-shim")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(bin, "git"+exeExt), filepath.Join(wd, "testdata", "ssot-compile", "gitshim", "main.go"))
	build.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false", "GOPROXY=off", "GOTOOLCHAIN=local")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the git shim: %v\n%s", err, out)
	}
	log := filepath.Join(b.tmp, "git-calls.log")
	b.env["PATH"] = bin + string(os.PathListSeparator) + b.env["PATH"]
	b.env["SSOT_REAL_GIT"], b.env["SSOT_GIT_CALLS"] = realGit, log
	return log
}

// ssotCompileGitCalls reads the shim's log from line `from` on: one entry per git process, its arguments.
func ssotCompileGitCalls(t *testing.T, log string, from int) [][]string {
	t.Helper()
	raw, err := os.ReadFile(log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var calls [][]string
	for i, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		if line != "" && i >= from {
			calls = append(calls, strings.Split(line, "\x1f"))
		}
	}
	return calls
}

// ssotCompileGitWork is how many git processes a gate run starts for a project of n files each read by a per-file
// check, cold, warm (the same commit again) and after one file is edited, and the calls that named one file.
func ssotCompileGitWork(t *testing.T, n int, inject bool) (counts map[string]int, perFile []string) {
	t.Helper()
	b := newBox(t)
	log := ssotCompileGitShim(t, b)
	for i := 0; i < n; i++ {
		b.write(fmt.Sprintf("data/file-%03d.txt", i), fmt.Sprintf("committed input %d\n", i))
	}
	b.write("ws/src.txt", "one\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{
			{"id": "each", "cmd": stepCmd("pass"), "reads": []string{"data"}, "files": []string{"*.txt"}},
			{"id": "whole", "cmd": stepCmd("pass"), "reads": []string{"data"}},
		},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws", "data"}, "b": []string{stepCmd("pass")}}},
	})
	b.commit("a project of files")
	b.startServices()
	counts = map[string]int{}
	seen := len(ssotCompileGitCalls(t, log, 0)) // what the setup of the box itself asked of git is not the run's
	run := func(state string, wantJobs bool) {
		t.Helper()
		code, reply := b.runJSON("b")
		if code != 0 {
			t.Fatalf("%d files, %s: %d %v", n, state, code, reply)
		}
		if wantJobs {
			if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
				t.Fatalf("%d files, %s: the job: %d %v", n, state, code, results)
			}
		} else if len(reply["jobs"].([]any)) != 0 {
			t.Fatalf("%d files, %s: the same commit queued jobs: %v", n, state, reply)
		}
		all := ssotCompileGitCalls(t, log, seen)
		counts[state] = len(all)
		seen += len(all)
		for _, call := range all {
			for _, arg := range call {
				if strings.Contains(arg, "file-0") {
					perFile = append(perFile, state+": git "+strings.Join(call, " "))
				}
			}
		}
	}
	if inject {
		if err := os.WriteFile(log+".inject", []byte(b.repo), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run("cold", true)
	run("warm", false)
	b.write("data/file-000.txt", "one committed input changed\n")
	b.commit("one file changed")
	run("edit", true)
	return counts, perFile
}

// L25 (SSOT 9111): every compile run started 545 separate `git ls-tree <sha> -- <path>` processes to read file
// ids, 23 s on a quiet machine and three minutes on a busy one. A run of the real gate over 4 and over 80 files
// starts the same number of git processes, and none names one file.
func TestL25GitProcessesDoNotGrowWithTheNumberOfFilesARunReads(t *testing.T) {
	small, smallPerFile := ssotCompileGitWork(t, 4, false)
	large, largePerFile := ssotCompileGitWork(t, 80, false)
	t.Logf("git processes per run, 4 files: %v; 80 files: %v", small, large)
	for _, state := range []string{"cold", "warm", "edit"} {
		if small[state] == 0 || large[state] == 0 {
			t.Fatalf("the %s run started no git process at all (4 files: %d, 80 files: %d): the shim saw nothing", state, small[state], large[state])
		}
		if large[state] > small[state]+4 {
			t.Fatalf("the %s run started %d git processes for 80 files and %d for 4: git is asked once per file", state, large[state], small[state])
		}
	}
	if len(smallPerFile)+len(largePerFile) != 0 {
		t.Fatalf("git was asked about one file at a time: %v %v", smallPerFile, largePerFile)
	}
}

// L26 (SSOT 9112): the key of the sidecar's work included variables that change on every run, folders and
// wrappers, so the work never stayed warm. Here only the launcher and what is made fresh for each run change (the
// gate program and its file, the temporary folder, the search path, the runtime folder, the agent socket): the same
// commit answers with nothing to run, and an edit to one crate compiles that crate and not the registry crate it
// uses. The control changes a variable the step list declares: that reruns the steps and the gate says why.
func TestL26ChangingOnlyTheLauncherAndEphemeralVariablesKeepsCompiledWorkWarm(t *testing.T) {
	ssotCompileNeedsCargo(t)
	b := registryRepo(t)
	b.writeConfig(map[string]any{"env": []string{"FLAVOUR"},
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{
			{"id": "one", "dir": "one", "reads": []string{"one", ".cargo"}, "b": []string{"cargo build --locked --offline --release"}},
			{"id": "two", "dir": "two", "reads": []string{"two", ".cargo"}, "b": []string{"cargo build --locked --offline --release"}},
		}})
	b.commit("the step list declares FLAVOUR")
	b.env["FLAVOUR"] = "a"
	b.startServices()
	if got := ssotCompileBuilt(t, b, "one"); sorted(got) != "[one vend_a]" {
		t.Fatalf("the cold build of one compiled: %v", got)
	}
	if got := ssotCompileBuilt(t, b, "two"); ssotCompileList(got) != "[two]" {
		t.Fatalf("the cold build of two compiled: %v", got)
	}

	// Only the launcher and the ephemeral variables change.
	b.stopServices()
	b.bin = gateAltBin
	fresh := filepath.Join(b.tmp, "fresh-run")
	launcher := filepath.Join(fresh, "launcher")
	for _, dir := range []string{launcher, filepath.Join(fresh, "tmp"), filepath.Join(fresh, "runtime")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	b.env["TMPDIR"], b.env["TMP"], b.env["TEMP"] = filepath.Join(fresh, "tmp"), filepath.Join(fresh, "tmp"), filepath.Join(fresh, "tmp")
	b.env["PATH"] = launcher + string(os.PathListSeparator) + b.env["PATH"]
	b.env["XDG_RUNTIME_DIR"], b.env["SSH_AUTH_SOCK"] = filepath.Join(fresh, "runtime"), filepath.Join(fresh, "runtime", "agent.sock")
	b.startServices()
	if _, out, errOut := b.gate("doctor"); !strings.Contains(out+errOut, "9.9.9") {
		t.Fatalf("the gate that was started again is not the other build: %s%s", out, errOut)
	}
	code, reply := b.runJSON("b")
	if _, counts := classA(reply); code != 0 || reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 || counts["ran"].(float64) != 0 {
		t.Fatalf("the same commit, with only the launcher and ephemeral variables changed, ran again: %d %v", code, reply)
	}
	b.write("one/src/lib.rs", "pub fn f() -> u32 {\n    vend_a::a() + 1\n}\n")
	b.commit("an edit to one")
	if got := ssotCompileBuilt(t, b, "one"); ssotCompileList(got) != "[one]" {
		t.Fatalf("after only the launcher and ephemeral variables changed, an edit to one compiled: %v (the registry crate must stay warm)", got)
	}

	// The control: a variable the step list declares is an input, and says so.
	b.stopServices()
	b.env["FLAVOUR"] = "b"
	b.startServices()
	code, reply = b.runJSON("b")
	if reply["status"] != "queued" || len(reply["jobs"].([]any)) != 2 {
		t.Fatalf("a declared variable changed and the steps were not asked again: %d %v", code, reply)
	}
	_, results := b.waitJobs(reply)
	for _, result := range results {
		why, _ := result["steps"].([]any)[0].(map[string]any)["why"].(string)
		if !strings.Contains(why, "environment") {
			t.Fatalf("%v: the changed declared variable is not named as the reason to run again: %q", result["workspace"], why)
		}
	}
}

// ssotCompileStandardPinned makes the machine's standard check the real gate-standard program, as the Cargo
// lock test does, and returns nothing: the floor is the box's own.
func ssotCompileStandardPinned(t *testing.T, b *envBox) {
	t.Helper()
	standard := filepath.Join(b.tmp, "gate-standard"+exeExt)
	build := exec.Command("go", "build", "-buildvcs=false", "-trimpath", "-o", standard, "../standard")
	build.Env = append(os.Environ(), "GOPROXY=off", "GOTOOLCHAIN=local")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build gate-standard: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(standard)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	pin, _ := json.Marshal(map[string]any{"cmd": []string{standard}, "sha256": []string{hex.EncodeToString(sum[:])}})
	if err := os.WriteFile(filepath.Join(b.home, "floor.json"), pin, 0o600); err != nil {
		t.Fatal(err)
	}
}

func ssotCompileStandardSays(t *testing.T, b *envBox, why string) (int, string) {
	t.Helper()
	b.commit(why)
	code, reply := b.runJSON("check")
	said, _ := json.Marshal(reply)
	return code, string(said)
}

// L132 (SSOT 18976): stamping the commit into the context runtime's build script forced rebuilds. The one reviewed
// exception for that script holds only for its reviewed bytes, in its place, with its reviewed ledger record: the
// real standard check, run through the gate, passes it and refuses the script after any edit (even with the ledger
// edited to match), at another path, and without the ledger. The rebuilds a commit-reading build script induces
// are measured by the TestRebuilds tests, which this does not repeat.
func TestL132TheReviewedCommitReadingBuildScriptIsHeldToItsReviewedBytes(t *testing.T) {
	read := func(name string) string {
		raw, err := os.ReadFile(filepath.Join("testdata", "ssot-compile", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	script, ledger := read("rightkit-context-runtime-build.rs"), read("build-script-scope.json")
	const at = "crates/rightkit-context-runtime/build.rs"
	b := newBox(t)
	ssotCompileStandardPinned(t, b)
	b.startServices()
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"package.json"}}}})
	b.write("package.json", `{"name":"rightkit-shared"}`+"\n")
	b.write(at, script)
	b.write("ci/build-script-scope.json", ledger)
	if code, said := ssotCompileStandardSays(t, b, "the reviewed script and ledger"); code != 0 || strings.Contains(said, "B1") {
		t.Fatalf("the reviewed script, in its place, with its ledger record, was refused: %d %s", code, said)
	}
	refused := func(why string) {
		t.Helper()
		code, said := ssotCompileStandardSays(t, b, why)
		if code != 1 || !strings.Contains(said, "B1") || !strings.Contains(said, "watches or reads the commit") {
			t.Fatalf("%s: not refused with B1: %d %s", why, code, said)
		}
	}
	// One edit to the script, the ledger left as reviewed.
	b.write(at, script+"// edited\n")
	refused("an edit to the reviewed script")
	// The same edit, with the ledger record edited to the new bytes: a repository cannot approve itself.
	sum := sha256.Sum256([]byte(script + "// edited\n"))
	b.write("ci/build-script-scope.json", strings.ReplaceAll(ledger, "b6818d60ab51c8fa3b96bd7edaaa0a3b0c4a59a04062cdb61a959f6de3494d71", hex.EncodeToString(sum[:])))
	refused("the edit with a ledger edited to match")
	// The reviewed bytes at another path are not the reviewed script.
	b.write(at, script)
	b.write("ci/build-script-scope.json", ledger)
	b.write("crates/other/build.rs", script)
	refused("the reviewed bytes at another path")
	// Without the ledger the reviewed bytes are refused too.
	b.write("crates/other/build.rs", "fn main() {}\n")
	if err := os.Remove(filepath.Join(b.repo, "ci", "build-script-scope.json")); err != nil {
		t.Fatal(err)
	}
	refused("the reviewed script without its ledger")
}

// ssotCompileGenerated is a repository whose crate compiles a file that a setup step generates: seed.txt, copied by
// the generator to <name>-installed.txt in the workspace folder, where the crate's source includes it.
func ssotCompileGenerated(t *testing.T, generates string) *envBox {
	t.Helper()
	b := newBox(t)
	b.write("seed.txt", "the seed\n")
	b.write("gen/Cargo.toml", "[package]\nname = \"gen\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[workspace]\n")
	b.write("gen/src/main.rs", "fn main() {\n    print!(\"{}\", include_str!(\"../generated-installed.txt\"));\n}\n")
	cargoIn(b, filepath.Join(b.repo, "gen"), "generate-lockfile", "--offline")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "gen", "dir": "gen", "reads": []string{"gen", "seed.txt"},
			"setup": []map[string]any{{"cmd": stepCmd("setup", b.ledger, generates, "../seed.txt"), "reads": []string{"seed.txt"}, "outputs": []string{"generated-installed.txt"}}},
			"b":     []string{"cargo build --locked --offline --release"}}},
	})
	b.commit("a crate that compiles a generated file")
	b.startServices()
	return b
}

// L129 (SSOT 18973): a generate-then-compile step failed once and the report could not place the write. A step
// that generates what the compile includes is compiled against exactly the output it declared; one that writes it
// anywhere else fails at its own setup step, before any compile starts, and the step that failed is the generator.
func TestL129AGenerateThenCompileStepFailsAtTheGeneratorWhenItWritesElsewhere(t *testing.T) {
	ssotCompileNeedsCargo(t)
	good := ssotCompileGenerated(t, "generated")
	_, reply := good.runJSON("b")
	code, results := good.waitJobs(reply)
	if code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("generate then compile: %d %v", code, results)
	}
	steps := results[0]["steps"].([]any)
	if stepNamed(results[0], "setup:1")["status"] != "pass" || stepNamed(results[0], "b:1")["status"] != "pass" || len(steps) != 2 {
		t.Fatalf("the steps of the good run: %v", steps)
	}
	log, err := os.ReadFile(stepNamed(results[0], "b:1")["log"].(string))
	if err != nil || strings.Count(string(log), "Compiling gen ") != 1 {
		t.Fatalf("the crate was not compiled once (%v):\n%s", err, log)
	}
	out, err := exec.Command(filepath.Join(results[0]["target"].(string), "release", "gen"+exeExt)).Output()
	if err != nil || string(out) != "the seed\n" {
		t.Fatalf("the compiled program prints %q (%v), not what the generator wrote", out, err)
	}

	bad := ssotCompileGenerated(t, "elsewhere") // writes elsewhere-installed.txt, not the declared output
	_, reply = bad.runJSON("b")
	code, results = bad.waitJobs(reply)
	setup, build := stepNamed(results[0], "setup:1"), stepNamed(results[0], "b:1")
	if code != 1 || results[0]["status"] != "fail" || setup["status"] != "fail" ||
		!strings.Contains(fmt.Sprint(setup["tail"]), "setup did not produce every declared output") ||
		!strings.Contains(fmt.Sprint(setup["cmd"]), "elsewhere") {
		t.Fatalf("a generator that wrote elsewhere: %d %v", code, results)
	}
	if build != nil && build["status"] != "not-run" {
		t.Fatalf("the compile ran after its generator failed: %v", build)
	}
	if exists(filepath.Join(bad.repo, "gen", "generated-installed.txt")) {
		t.Fatalf("the generated file is in the commit's own folder")
	}
}

// L131 (SSOT 18975): Cargo's package verification could compile twice. Compiler unit identities are compared across
// the build and the package step of one workspace. `cargo package --no-verify` compiles nothing, so nothing is
// compiled twice. Verification would build the unpacked package in Cargo's default profile, a unit identity the
// release build never made: the gate refuses that compile, so no second set of units reaches the machine's
// build folder (the registry crate is not compiled again in another profile).
func TestL131PackageVerificationDoesNotCompileAgainWhatTheBuildCompiled(t *testing.T) {
	ssotCompileNeedsCargo(t)
	packaged := func(cmd string) (int, map[string]any, *envBox) {
		b := registryRepo(t, [2]string{"one", "vend_a"})
		b.writeConfig(map[string]any{
			"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
			"workspaces": []map[string]any{{"id": "one", "dir": "one", "reads": []string{"one", ".cargo"},
				"b":       []string{"cargo build --locked --offline --release"},
				"package": []string{cmd}}},
		})
		b.commit("a build and a package step")
		b.startServices()
		_, reply := b.runJSON("package")
		if reply["status"] != "queued" {
			t.Fatalf("the request: %v", reply)
		}
		code, results := b.waitJobs(reply)
		return code, results[0], b
	}
	logOf := func(result map[string]any, name string) string {
		step := stepNamed(result, name)
		if step == nil {
			t.Fatalf("no step %s in %v", name, result["steps"])
		}
		raw, err := os.ReadFile(step["log"].(string))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	// Good control: the build compiled vend_a and one once; packaging without verification compiles nothing.
	code, result, b := packaged("cargo package --locked --offline --allow-dirty --no-verify")
	if code != 0 || result["status"] != "pass" {
		t.Fatalf("build then package --no-verify: %d %v", code, result)
	}
	built, archived := logOf(result, "b:1"), logOf(result, "package:1")
	if strings.Count(built, "Compiling vend_a ") != 1 || strings.Count(built, "Compiling one ") != 1 {
		t.Fatalf("the build did not compile vend_a and one once each:\n%s", built)
	}
	if strings.Contains(archived, "Compiling ") || !strings.Contains(archived, "Packaged ") {
		t.Fatalf("packaging without verification compiled, or did not package:\n%s", archived)
	}
	releaseUnits := len(unitsOf(b, "vend_a"))

	// Defect arm: verification is a second compile of the package, in another profile; it is refused, exactly.
	code, result, b = packaged("cargo package --locked --offline --allow-dirty")
	verified := stepNamed(result, "package:1")
	if code != 1 || result["status"] != "fail" || verified["status"] != "fail" ||
		!strings.Contains(fmt.Sprint(verified["tail"]), "compiler admission refused during this step: only the release profile is built, and this compile is in the 'debug' profile") {
		t.Fatalf("package verification: %d %v", code, result)
	}
	if strings.Count(logOf(result, "b:1"), "Compiling vend_a ") != 1 {
		t.Fatalf("the build of the verification run did not compile vend_a once")
	}
	var found []string // a compiled product of the refused compile: Cargo's folders alone are not one
	_ = filepath.Walk(filepath.Join(b.buildDir(), "debug"), func(path string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			if name := info.Name(); !strings.HasPrefix(name, ".cargo-") && filepath.Base(filepath.Dir(path)) != "fingerprint" {
				found = append(found, path)
			}
		}
		return nil
	})
	if len(found) != 0 || len(unitsOf(b, "vend_a")) != releaseUnits {
		t.Fatalf("the refused verification left a second set of units in the build folder: %v, vend_a units %d (release build alone: %d)", found, len(unitsOf(b, "vend_a")), releaseUnits)
	}
}

// ssotCompilePlans is a Cargo workspace (core_lib and app) of one repository whose step list has three plans of the
// same crates, as an app's development, QA and feature builds are: dev builds `app`, qa builds the whole workspace
// and its tests run the binary it declares, feat builds `app` with a feature. dev and qa have equal inputs for core_lib and
// app; feat's app is another unit (its features differ).
func ssotCompilePlans(t *testing.T) *envBox {
	t.Helper()
	ssotCompileNeedsCargo(t)
	b := newBox(t)
	b.write("Cargo.toml", "[workspace]\nmembers = [\"core\", \"app\"]\nresolver = \"2\"\n")
	b.write("core/Cargo.toml", "[package]\nname = \"core_lib\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("core/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n")
	b.write("app/Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[features]\nloud = []\n\n[dependencies]\ncore_lib = { path = \"../core\" }\n")
	b.write("app/src/main.rs", "fn main() {\n    print!(\"{}\", core_lib::two());\n}\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	reads := []string{"core", "app", "Cargo.toml", "Cargo.lock"}
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{
			{"id": "dev", "dir": ".", "reads": reads, "b": []string{"cargo build --locked --release -p app"}},
			{"id": "qa", "dir": ".", "reads": reads, "b": []string{"cargo build --locked --release --workspace"},
				"tests": []string{stepCmd("capture", "app", "said.txt"), stepCmd("wants", "said.txt", "2")}},
			{"id": "feat", "dir": ".", "reads": reads, "b": []string{"cargo build --locked --release -p app --features loud"}},
		},
	})
	b.commit("three plans of the same crates")
	b.startServices()
	return b
}

// ssotCompileCompiledByJob is how many times a job's Cargo logs say they compiled each crate.
func ssotCompileCompiledByJob(t *testing.T, result map[string]any) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, raw := range result["steps"].([]any) {
		step := raw.(map[string]any)
		log, ok := step["log"].(string)
		if !ok {
			continue
		}
		text, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(text), "\n") {
			if f := strings.Fields(line); len(f) > 1 && f[0] == "Compiling" {
				counts[f[1]]++
			}
		}
	}
	return counts
}

// L67 and L71 (SSOT 9173, 9177): the broker took each job of a repository one after another, and the app's plans
// were not grouped with the package's, so units both needed were compiled for each. Three plans asked together
// compile one at a time (the machine's one compile owner) and each compatible unit once: core_lib once in all
// three, app once for dev and qa together, and the one extra compile is feat's app, which differs by its feature.
func TestL67L71CompatiblePlansAskedTogetherCompileEachUnitOnceAndTakeTurns(t *testing.T) {
	b := ssotCompilePlans(t)
	_, reply := b.runJSON("b")
	if reply["status"] != "queued" || len(jobIDs(reply)) != 3 {
		t.Fatalf("the request: %v", reply)
	}
	code, results := b.waitJobs(reply)
	if code != 0 {
		t.Fatalf("the three jobs: %v", results)
	}
	total := map[string]int{}
	for _, result := range results {
		if result["status"] != "pass" {
			t.Fatalf("%v: %v", result["workspace"], result)
		}
		for crate, n := range ssotCompileCompiledByJob(t, result) {
			total[crate] += n
		}
	}
	if total["core_lib"] != 1 || total["app"] != 2 {
		t.Fatalf("compiled across the three plans: %v; core_lib must be compiled once and app twice (dev and qa are one unit, feat another)", total)
	}
	// One compile at a time on the machine. A job is started when the compile lane is its own, and its steps that
	// are not tests run inside the lane, so the next job cannot have started before those steps had run. Only what
	// the gate recorded is compared (a start and each step's seconds): there is no margin to tune for a slow machine.
	inLane := func(result map[string]any) float64 {
		var seconds float64
		for _, raw := range result["steps"].([]any) {
			if step := raw.(map[string]any); !strings.HasPrefix(fmt.Sprint(step["name"]), "test:") {
				s, _ := step["seconds"].(float64)
				seconds += s
			}
		}
		return seconds
	}
	for _, first := range results {
		for _, next := range results {
			from, then := first["started"].(float64), next["started"].(float64)
			if from < then && then < from+inLane(first) {
				t.Fatalf("two plans compiled at the same time: %v started at %v and compiled for %vs, and %v started at %v",
					first["workspace"], from, inLane(first), next["workspace"], then)
			}
		}
	}
}

// L86 (SSOT 9192): QA recompiled the whole app for 4.7 minutes right after the development build had compiled it
// in 3. After dev is built, qa compiles nothing of what dev compiled (core_lib, app), its tests run the binary of
// its own declared build, and a plan whose unit identity differs (feat: a feature) compiles only that unit, with the
// rebuild explained and not noted as unexpected.
func TestL86QAReusesWhatDevCompiledAndItsTestsConsumeTheDeclaredBinary(t *testing.T) {
	b := ssotCompilePlans(t)
	build := func(ws, to string) map[string]any {
		t.Helper()
		_, reply := b.runJSON(to, "--workspace", ws)
		if reply["status"] != "queued" {
			t.Fatalf("%s: %v", ws, reply)
		}
		code, results := b.waitJobs(reply)
		if code != 0 || results[0]["status"] != "pass" {
			t.Fatalf("%s: %d %v", ws, code, results)
		}
		return results[0]
	}
	dev := ssotCompileCompiledByJob(t, build("dev", "b"))
	if dev["core_lib"] != 1 || dev["app"] != 1 {
		t.Fatalf("the development build compiled: %v", dev)
	}
	qa := build("qa", "build")
	if got := ssotCompileCompiledByJob(t, qa); len(got) != 0 {
		t.Fatalf("QA compiled %v of what the development build had compiled", got)
	}
	if tests := stepNamed(qa, "test:1"); tests == nil || tests["status"] != "pass" || stepNamed(qa, "test:2")["status"] != "pass" {
		t.Fatalf("QA's tests did not run the binary it declared: %v", qa["steps"])
	}
	if said, err := os.ReadFile(filepath.Join(qa["target"].(string), "said.txt")); err != nil || string(said) != "2" {
		t.Fatalf("QA's test did not capture the declared binary's output: %q %v", said, err)
	}
	feat := build("feat", "b")
	if got := ssotCompileCompiledByJob(t, feat); ssotCompileList(ssotCompileKeys(got)) != "[app]" || got["app"] != 1 {
		t.Fatalf("a plan with another feature compiled %v, not app alone", got)
	}
	for _, raw := range feat["steps"].([]any) {
		if cache, _ := raw.(map[string]any)["cache"].(map[string]any); cache != nil {
			if noted, _ := cache["unexpected"].([]any); len(noted) != 0 {
				t.Fatalf("the rebuild a different feature explains was noted as unexpected: %v", noted)
			}
		}
	}
}

func ssotCompileKeys(m map[string]int) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Break exactly one property of each pass. A valid key with a failure status
// exercises a different guard from a passing record filed under the wrong key.
// Keep slots and timing records so the reason for each miss stays observable.
func ssotCompileDamageStore(t *testing.T, b *envBox) int {
	t.Helper()
	found, _ := filepath.Glob(filepath.Join(b.home, "cache", "??", "*.json"))
	for i, path := range found {
		if i%3 == 2 {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var record map[string]any
		if err := json.Unmarshal(data, &record); err != nil || record["status"] != "pass" || record["key"] == "" || record["key"] == nil {
			t.Fatalf("expected a genuine warm cache entry %s: %s", path, data)
		}
		if i%3 == 0 {
			record["status"] = "fail"
		} else {
			record["key"] = strings.Repeat("0", 64)
		}
		data, err = json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return len(found)
}

// ssotCompileWhys is the reason each ran step and ran check of a reply and its jobs gives.
func ssotCompileWhys(t *testing.T, b *envBox, reply map[string]any) (checks []string, steps []string) {
	t.Helper()
	rows, _ := classA(reply)
	for _, row := range rows {
		if row["status"] == "pass" {
			checks = append(checks, fmt.Sprint(row["id"], ": ", row["why"]))
		}
	}
	if len(reply["jobs"].([]any)) > 0 {
		_, results := b.waitJobs(reply)
		for _, result := range results {
			for _, raw := range result["steps"].([]any) {
				if step := raw.(map[string]any); step["status"] == "pass" {
					steps = append(steps, fmt.Sprint(result["workspace"], "/", step["name"], ": ", step["why"]))
				}
			}
		}
	}
	return checks, steps
}

// L94 (SSOT 9327): a change of the gate's cache keys stopped runs one store at a time (1,158 divergences, 110 rows
// "miss: new", 41 rows blocked). A store the gate cannot use is a safe miss: every step and check runs again and
// passes, nothing is answered from it, no run is stopped, and each row says why it ran; then the rebuilt store
// answers the same commit again. A changed input is a miss that names it, a changed command and a changed
// declared variable name theirs.
func TestL94AStoreTheKeysNoLongerMatchIsASafeMissThatExplainsItself(t *testing.T) {
	b := toyPassed(t, "b")
	if n := ssotCompileDamageStore(t, b); n < 4 {
		t.Fatalf("the first build stored only %d records", n)
	}
	emptied(b)
	code, reply := b.runJSON("b")
	rows, counts := classA(reply)
	if code != 0 || reply["status"] != "queued" || counts["cached"].(float64) != 0 || counts["ran"].(float64) != float64(len(rows)) || len(reply["jobs"].([]any)) != 2 {
		t.Fatalf("a store the keys no longer match was trusted or stopped the run: %d %v", code, reply)
	}
	checks, steps := ssotCompileWhys(t, b, reply)
	for _, why := range append(append([]string{}, checks...), steps...) {
		if !strings.HasSuffix(why, ": no pass stored for these inputs") {
			t.Fatalf("a row that ran again does not say why: %q (checks %v, steps %v)", why, checks, steps)
		}
	}
	if len(checks) != 3 || len(steps) != 2 {
		t.Fatalf("what ran again: checks %v, steps %v", checks, steps)
	}
	if _, again := b.runJSON("b"); again["status"] != "pass" || len(again["jobs"].([]any)) != 0 {
		t.Fatalf("the rebuilt store does not answer the same commit: %v", again)
	}

	// A changed input is a miss that names it.
	b.write("ws1/src.txt", "ws1 edited\n")
	b.commit("an input changed")
	_, reply = b.runJSON("b")
	checks, steps = ssotCompileWhys(t, b, reply)
	if fmt.Sprint(checks) != "[ws1-clean: changed: ws1]" || fmt.Sprint(steps) != "[ws1/b:1: changed: ws1]" {
		t.Fatalf("a changed input: checks %v, steps %v", checks, steps)
	}
	// A changed command names that.
	cfg := toyConfig(b)
	cfg["workspaces"].([]any)[1].(map[string]any)["b"] = []string{stepCmd("step", b.ledger, "ws2-b2", "src.txt")}
	b.writeConfig(cfg)
	b.commit("a command changed")
	_, reply = b.runJSON("b")
	if _, steps = ssotCompileWhys(t, b, reply); fmt.Sprint(steps) != "[ws2/b:1: its command changed]" {
		t.Fatalf("a changed command: %v", steps)
	}
	// A changed declared variable names the environment (a service reads its variables when it starts).
	b.stopServices()
	b.env["GATE_TEST_SLEEP"] = "0.01"
	b.startServices()
	_, reply = b.runJSON("b")
	if _, steps = ssotCompileWhys(t, b, reply); len(steps) != 2 || !strings.Contains(steps[0], "environment") || !strings.Contains(steps[1], "environment") {
		t.Fatalf("a changed declared variable: %v", steps)
	}
}

// L130 (SSOT 18974): a disputed claim that replacing the gate invalidated everything; the opposing reproduction
// found no rerun. With the effective inputs held constant and only the gate's installation path changed (the same
// program, copied to another folder and started from there, services included), the same commit answers with
// nothing to run, and an edit to one crate compiles that crate and not the registry crate it uses. The control is
// the edit itself: a real input change does run, so a pass of "nothing ran" is not an idle gate.
func TestL130MovingTheGateToAnotherInstallationPathRerunsNothing(t *testing.T) {
	ssotCompileNeedsCargo(t)
	b := registryRepo(t)
	b.startServices()
	if got := ssotCompileBuilt(t, b, "one"); sorted(got) != "[one vend_a]" {
		t.Fatalf("the cold build compiled: %v", got)
	}
	b.stopServices()
	program, err := os.ReadFile(gateBin)
	if err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(b.tmp, "installed elsewhere", "bin", "gate"+exeExt)
	if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(moved, program, 0o755); err != nil {
		t.Fatal(err)
	}
	b.bin = moved
	b.startServices()
	code, reply := b.runJSON("b", "--workspace", "one")
	if _, counts := classA(reply); code != 0 || reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 || counts["ran"].(float64) != 0 {
		t.Fatalf("the same commit, the gate installed elsewhere, ran again: %d %v", code, reply)
	}
	b.write("one/src/lib.rs", "pub fn f() -> u32 {\n    vend_a::a() + 2\n}\n")
	b.commit("an edit to one")
	if got := ssotCompileBuilt(t, b, "one"); ssotCompileList(got) != "[one]" {
		t.Fatalf("after the gate moved, an edit to one compiled: %v (only one, not the registry crate)", got)
	}
}
