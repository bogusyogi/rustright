package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

// ssotNamesA is the names the `check` test step noted, in order.
func ssotNamesA(b *envBox) string {
	var names []string
	for _, ev := range b.ledgerEvents("check") {
		names = append(names, ev["name"].(string))
	}
	return strings.Join(names, ",")
}

// ssotAwaitA waits until the ledger holds an event with this label.
func ssotAwaitA(t *testing.T, b *envBox, label string) map[string]any {
	t.Helper()
	for end := time.Now().Add(hangGuard); ; time.Sleep(50 * time.Millisecond) {
		for _, ev := range b.ledgerEvents("") {
			if ev["label"] == label {
				return ev
			}
		}
		if time.Now().After(end) {
			t.Fatalf("the step %s never ran", label)
		}
	}
}

// ssotRustCrateA writes one crate at the repository's root, with its lock file and no step list.
func ssotRustCrateA(b *envBox, name, lib string) {
	b.write("Cargo.toml", "[package]\nname = \""+name+"\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[profile.release]\nstrip = \"symbols\"\n")
	b.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
	b.write("src/lib.rs", lib)
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
}

// L6
func TestSSOTBadFlagAndStaleInputStopBeforeAnyStep(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "committed\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "c", "cmd": stepCmd("check", b.ledger, "checked")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "reads": []string{"src.txt"}, "build": []string{stepCmd("check", b.ledger, "built")}}}})
	b.commit("committed")
	if code, out, _ := b.gate("build", "--workspace", "ws", "--bogus"); code != 2 || ssotNamesA(b) != "" {
		t.Fatalf("an invalid flag was not refused before any step: exit %d, ran %q\n%s", code, ssotNamesA(b), out)
	}
	b.write("src.txt", "stale\n")
	if code, out, errOut := b.gate("build", "--workspace", "ws"); code != 2 || ssotNamesA(b) != "" {
		t.Fatalf("a stale input was not refused before any step: exit %d, ran %q\n%s%s", code, ssotNamesA(b), out, errOut)
	}
}

// L1 L9
func TestSSOTANewerGateReplacesTheInstalledOneAndReportsItself(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "one", "cmd": stepCmd("pass")}}})
	b.commit("a commit")
	installed := filepath.Join(b.tmp, "installed", "gate"+exeExt)
	if code, _, errOut := b.gate("version", "--install-bin", "--to", installed); code != 0 {
		t.Fatalf("the first install: %d %s", code, errOut)
	}
	if code, out, _ := b.gate("preflight", "--json"); code != 0 {
		t.Fatalf("the installed version's preflight: %d %s", code, out)
	}
	pin, _ := json.Marshal(map[string]any{"cmd": []string{installed}, "sha256": []string{fileSHA(t, installed)}})
	if err := os.WriteFile(filepath.Join(b.home, "floor.json"), pin, 0o644); err != nil {
		t.Fatal(err)
	}
	before := fileSHA(t, installed)
	b.bin = gateAltBin
	if code, out, _ := b.gate("preflight", "--json"); code != 0 {
		t.Fatalf("the installed version or its pin blocked the candidate: %d %s", code, out)
	}
	if fileSHA(t, installed) != before {
		t.Fatal("running a candidate changed the installed program")
	}
	if code, _, errOut := b.gate("version", "--install-bin", "--to", installed); code != 0 {
		t.Fatalf("the installed version blocked its replacement: %d %s", code, errOut)
	}
	if fileSHA(t, installed) != fileSHA(t, gateAltBin) {
		t.Fatal("the installed bytes are not the candidate's")
	}
	b.bin = installed
	if code, out, _ := b.gate("version"); code != 0 || !strings.HasPrefix(out, "simple-gate 9.9.9 ") {
		t.Fatalf("the installed program reports another version than its bytes: %d %q", code, out)
	}
	_, _, _ = b.gate("standin", "block", b.cargoHome)
	if code, out, _ := b.gate("doctor"); code != 0 || !strings.Contains(out, "simple-gate 9.9.9") {
		t.Fatalf("doctor reports another version: %d %s", code, out)
	}
}

// L11 L67 (and the hardcoded build folder)
func TestSSOTTheBuildFolderIsHardcodedAndCallersSettingsAreIgnored(t *testing.T) {
	b := newBox(t)
	mine := filepath.Join(b.tmp, "mine")
	for _, name := range []string{"CARGO_TARGET_DIR", "CARGO_BUILD_TARGET_DIR", "CARGO_BUILD_BUILD_DIR", "GATE_CACHE_DIR", "GATE_BUILD_DIR", "GATE_TARGET_DIR"} {
		b.env[name] = mine
	}
	b.env["CARGO_BUILD_JOBS"] = "1"
	b.write("src.txt", "x\n")
	standardStub(b.write)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "kind": "cargo", "reads": []string{"src.txt"}, "b": []string{stepCmd("pass")},
			"build": []string{stepCmd("step", b.ledger, "build", "src.txt", "0")}, "tests": []string{stepCmd("pass")}}}})
	b.commit("a build that says where it builds")
	if code, out, errOut := b.gate("build", "--workspace", "ws"); code != 0 {
		t.Fatalf("the build: %d %s%s", code, out, errOut)
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(me.HomeDir, ".cache", "RustRight")
	at := map[string][2]string{"darwin": {"/Volumes/D", "/Volumes/D/RustRight/cache"}, "windows": {`D:\`, `D:\RustRightGate\cache`}}[runtime.GOOS]
	if disk, err := os.Stat(at[0]); at[0] != "" && err == nil && disk.IsDir() {
		root = filepath.FromSlash(at[1])
	}
	ev := ssotAwaitA(t, b, "build")
	if ev["build_dir"] != filepath.Join(root, "cargo-build") {
		t.Fatalf("the build folder is not the hardcoded one: %v, want %s", ev["build_dir"], filepath.Join(root, "cargo-build"))
	}
	if target, _ := ev["target"].(string); !strings.HasPrefix(target, filepath.Join(b.home, "builds")) {
		t.Fatalf("the target folder is the caller's, not the gate's: %v", ev["target"])
	}
	jobs := max(1, runtime.NumCPU()*8/10)
	if runtime.GOOS == "linux" && os.Getenv("GITHUB_ACTIONS") == "true" {
		jobs = runtime.NumCPU()
	}
	if ev["jobs"] != fmt.Sprint(jobs) {
		t.Fatalf("Cargo's parallelism is not the machine budget: %v, want %d", ev["jobs"], jobs)
	}
}

// L19
func TestSSOTAKilledRunnerDoesNotBlockTheNextBuild(t *testing.T) {
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "hold"))
	b.write("src.txt", "x\n")
	standardStub(b.write)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "kind": "cargo", "reads": []string{"src.txt"}, "b": []string{stepCmd("pass")},
			"build": []string{stepCmd("step", b.ledger, "build", "src.txt", "0") + " && " + stepCmd("hold", hold)}}}})
	b.commit("a build that waits")
	id := detached(t, b, "build", "--workspace", "ws")
	ssotAwaitA(t, b, "build")
	pid := int(runStatusOf(t, b, id)["pid"].(float64))
	runner, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.Kill(); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(hangGuard); pidAlive(pid); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the runner did not die")
		}
	}
	_ = os.Remove(hold)
	if code, out, errOut := b.gate("build", "--workspace", "ws"); code != 0 {
		t.Fatalf("a dead owner blocked the next build: %d %s%s", code, out, errOut)
	}
}

// L22
func TestSSOTDiscoveredCommandsReachCargoUnchanged(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	ssotRustCrateA(b, "ssot_argv", "pub fn one() -> u32 {\n    1\n}\n")
	b.commit("a crate with no step list")
	calls := cargoCalls(t, b)
	if code, out, errOut := b.gate("build", "--workspace", "root"); code != 0 {
		t.Fatalf("the build: %d %s%s", code, out, errOut)
	}
	var got []string
	raw, _ := os.ReadFile(calls)
	for _, line := range strings.Split(string(raw), "\n") {
		if parts := strings.SplitN(line, "|", 3); len(parts) == 3 {
			if verb, _, _ := strings.Cut(parts[2], " "); verb == "build" || verb == "test" || verb == "clippy" {
				got = append(got, parts[2])
			}
		}
	}
	want := []string{
		"clippy -p ssot_argv --all-targets --no-deps --locked --release -- -D warnings",
		"test -p ssot_argv --locked --release --no-run --lib --bins --tests --message-format=json-diagnostic-rendered-ansi",
		"test --doc -p ssot_argv --release",
		"build -p ssot_argv --locked --release",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the final Cargo arguments:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// L25 L28
func TestSSOTGitProcessCountDoesNotGrowWithFiles(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "reads", "cmd": stepCmd("pass"), "reads": []string{"src"}}}})
	trace := filepath.Join(b.tmp, "git-trace.log")
	count := func(files int) int {
		t.Helper()
		for i := 0; i < files; i++ {
			b.write(fmt.Sprintf("src/f%d.rs", i), fmt.Sprintf("// %d of %d\n", i, files))
		}
		b.commit(fmt.Sprintf("%d files", files))
		_ = os.Remove(trace)
		b.env["GIT_TRACE"] = trace
		code, out, errOut := b.gate("preflight", "--json")
		delete(b.env, "GIT_TRACE")
		if code != 0 {
			t.Fatalf("preflight of %d files: %d %s%s", files, code, out, errOut)
		}
		return strings.Count(readText(t, trace), "trace: built-in: git ")
	}
	few, many := count(3), count(300)
	if few == 0 || many > few {
		t.Fatalf("git processes grew with the files: %d for 3 files, %d for 300", few, many)
	}
}

// L26
func TestSSOTEphemeralEnvironmentKeepsPassedWorkWarm(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "c", "cmd": stepCmd("check", b.ledger, "checked"), "reads": []string{"src.txt"}}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "reads": []string{"src.txt"}, "build": []string{stepCmd("check", b.ledger, "built")}}}})
	b.commit("work to keep")
	if code, out, errOut := b.gate("build", "--workspace", "ws"); code != 0 {
		t.Fatalf("the first build: %d %s%s", code, out, errOut)
	}
	other := filepath.Join(b.tmp, "another-launcher")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	b.env["SSOT_SESSION_ID"], b.env["TMPDIR"], b.env["TMP"], b.env["TEMP"] = "another", other, other, other
	b.env["PATH"] = other + string(os.PathListSeparator) + b.env["PATH"]
	if code, out, errOut := b.gate("build", "--workspace", "ws"); code != 0 || ssotNamesA(b) != "checked,built" {
		t.Fatalf("a launcher's paths and variables made passed work run again: %d, ran %q\n%s%s", code, ssotNamesA(b), out, errOut)
	}
}

// L31
func TestSSOTARunFromANestedFolderUsesTheWorkspaceFolder(t *testing.T) {
	b := newBox(t)
	b.write("apps/a/deep/here.txt", "a\n")
	b.write("apps/b/only-b.txt", "b\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "b", "dir": "apps/b", "reads": []string{"apps/b"}, "build": []string{stepCmd("needs", "only-b.txt")}}}})
	sha := b.commit("two folders")
	code, doc := gateJSONIn(t, b, filepath.Join(b.repo, "apps", "a", "deep"), "build", "--workspace", "b", "--json")
	if code != 0 || doc["status"] != "pass" || doc["commit"] != sha {
		t.Fatalf("a build asked from a nested folder did not use the named workspace's folder: %d %v", code, doc)
	}
}

// L33
func TestSSOTAChangedDependencyReachesEveryReader(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	root := func(members string) {
		b.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = ["+members+"]\n\n[profile.release]\nstrip = \"symbols\"\n")
	}
	root(`"app"`)
	b.write("app/Cargo.toml", "[package]\nname = \"ssot_reader_app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("app/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.commit("one crate")
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 {
		t.Fatalf("the first preflight: %d %v", code, doc)
	}
	root(`"app", "extra"`)
	b.write("extra/Cargo.toml", "[package]\nname = \"ssot_dep_extra\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("extra/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.write("app/Cargo.toml", "[package]\nname = \"ssot_reader_app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\nssot_dep_extra = { path = \"../extra\" }\n")
	b.write("app/src/lib.rs", "pub fn two() -> u32 {\n    ssot_dep_extra::one() + 1\n}\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.commit("a new dependency")
	_, plan, _ := b.gate("preflight", "--dry-run")
	var doc struct {
		Workspaces []struct {
			ID    string
			Reads []string
		}
	}
	if err := json.Unmarshal([]byte(plan), &doc); err != nil {
		t.Fatalf("the dry run: %v\n%s", err, plan)
	}
	reads := map[string]string{}
	for _, ws := range doc.Workspaces {
		reads[ws.ID] = "," + strings.Join(ws.Reads, ",") + ","
	}
	if reads["ssot_dep_extra"] == "" || !strings.Contains(reads["ssot_reader_app"], ",extra,") {
		t.Fatalf("the dry run did not see the new dependency: %v", reads)
	}
	if code, out, _ := b.gate("build", "--json"); code != 2 || !strings.Contains(out, "ssot_dep_extra") {
		t.Fatalf("build did not see the new crate: %d %s", code, out)
	}
	if code, _, errOut := b.gate("stored", "--workspace", "ssot_dep_extra", "--to", "build"); code == 2 && strings.Contains(errOut, "unknown workspace") {
		t.Fatalf("stored did not see the new crate: %s", errOut)
	}
	code, pre := gateJSON(t, b, "preflight", "--json")
	rows := checkRows(pre)
	if code != 0 || rows["lock-root"]["cached"] != false || rows["fmt-ssot_dep_extra"] == nil {
		t.Fatalf("preflight did not see the new dependency: %d %v", code, rows)
	}
}

// L36
func TestSSOTBrokenStandardBlocksBuildAndAChangedCheckerRunsAgain(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	standardStub(b.write)
	b.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.50.0\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "kind": "cargo", "reads": []string{"src.txt"}, "b": []string{stepCmd("check", b.ledger, "app-code")}}}})
	b.commit("a broken rule")
	if code, out, _ := b.gate("build", "--workspace", "ws"); code != 1 || ssotNamesA(b) != "" {
		t.Fatalf("a broken rule was advice, not a block: exit %d, ran %q\n%s", code, ssotNamesA(b), out)
	}
	standardStub(b.write)
	b.commit("the rule met")
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 {
		t.Fatalf("preflight: %d %v", code, doc)
	}
	b.bin = gateAltBin
	code, doc := gateJSON(t, b, "preflight", "--json")
	if code != 0 || checkRows(doc)["standard"]["cached"] != false {
		t.Fatalf("a changed checker reused the old checker's pass: %d %v", code, checkRows(doc)["standard"])
	}
}

// L38
func TestSSOTAnUnrelatedLiveProcessHoldsNothing(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "reads": []string{"src.txt"}, "build": []string{stepCmd("pass")}}}})
	sha := b.commit("a commit")
	folder, err := filepath.EvalSymlinks(b.repo)
	if err != nil {
		t.Fatal(err)
	}
	// records of a run whose lock nobody holds, naming a process that is alive and is no gate: this test
	rec, _ := json.Marshal(map[string]any{"run_id": "ssot", "route": "build", "commit": sha, "folder": folder, "pid": os.Getpid(),
		"repo_key": stageKey(t, b), "workspaces": []string{"ws"}})
	for _, dir := range []string{"running", "asked"} {
		if err := os.MkdirAll(filepath.Join(b.home, dir), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(b.home, dir, "ssot.json"), rec, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if code, doc := gateJSON(t, b, "status", "--folder", b.repo, "--json"); code != 0 || len(doc["running"].([]any)) != 0 {
		t.Fatalf("an unrelated live process was taken for a running gate: %d %v", code, doc)
	}
	if code, out, errOut := b.gate("build", "--workspace", "ws"); code != 0 {
		t.Fatalf("an unrelated live process held up a build: %d %s%s", code, out, errOut)
	}
}

// L40
func TestSSOTUnknownStagesAreRefusedAndThePackagingPathRuns(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "c", "cmd": stepCmd("check", b.ledger, "checked")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "reads": []string{"src.txt"},
			"build": []string{stepCmd("check", b.ledger, "built")}, "package": []string{stepCmd("check", b.ledger, "packaged")}}}})
	b.commit("a package step")
	for _, args := range [][]string{{"build", "--workspace", "ws", "--to", "publish"}, {"build", "--workspace", "ws", "--to", "test"},
		{"ci", "--workspace", "ws", "--to", "package"}, {"package", "--workspace", "ws"}} {
		if code, out, _ := b.gate(args...); code != 2 || ssotNamesA(b) != "" {
			t.Fatalf("gate %v was not refused before anything ran: %d, ran %q\n%s", args, code, ssotNamesA(b), out)
		}
	}
	if code, out, errOut := b.gate("build", "--workspace", "ws", "--to", "package"); code != 0 || ssotNamesA(b) != "checked,built,packaged" {
		t.Fatalf("the packaging call was refused: %d, ran %q\n%s%s", code, ssotNamesA(b), out, errOut)
	}
}

// L41
func TestSSOTASigningHookIsRefusedBeforeCompile(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "reads": []string{"src.txt"}, "build": []string{stepCmd("check", b.ledger, "built")}}}})
	refused := func(what string) {
		t.Helper()
		b.commit(what)
		if code, out, errOut := b.gate("build", "--workspace", "ws"); code != 1 || ssotNamesA(b) != "" {
			t.Fatalf("%s: not refused before compilation: exit %d, ran %q\n%s%s", what, code, ssotNamesA(b), out, errOut)
		}
		_, doc := gateJSON(t, b, "preflight", "--json")
		if log := readText(t, checkRows(doc)["standard"]["log"].(string)); !strings.Contains(log, "R4 ") {
			t.Fatalf("%s: the refusal does not name R4:\n%s", what, log)
		}
	}
	b.write("scripts/sign.sh", "signtool sign /a app.exe\n")
	refused("a signing script")
	if err := os.Remove(filepath.Join(b.repo, "scripts", "sign.sh")); err != nil {
		t.Fatal(err)
	}
	b.write("src-tauri/tauri.conf.json", `{"bundle":{"windows":{"signCommand":"signtool sign /a %1"}}}`)
	refused("a signing hook of the bundler")
}

// L42
func TestSSOTACachedCompileStillGivesPackagingItsTarget(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "reads": []string{"src.txt"},
			"build":   []any{map[string]any{"cmd": stepCmd("made", "bin.txt", "built"), "outputs": []string{"bin.txt"}}, stepCmd("check", b.ledger, "compiled")},
			"package": []string{stepCmd("wants", "bin.txt", "built")}}}})
	sha := b.commit("a build and its packaging")
	digest := func() string {
		t.Helper()
		code, out, _ := b.gate("stored", "--workspace", "ws", "--to", "build")
		var doc struct {
			Workspaces map[string]struct {
				Stored []struct {
					Folder string
					Sha256 map[string]string
				}
			}
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil || code != 0 || len(doc.Workspaces["ws"].Stored) != 1 {
			t.Fatalf("no packaging target is stored: %d %s", code, out)
		}
		kept := doc.Workspaces["ws"].Stored[0]
		if got := fileSHA(t, filepath.Join(kept.Folder, "bin.txt")); got != kept.Sha256["bin.txt"] {
			t.Fatalf("the stored target is not the recorded one: %s %s", got, kept.Sha256["bin.txt"])
		}
		return kept.Sha256["bin.txt"]
	}
	if code, out, errOut := b.gate("build", "--workspace", "ws"); code != 0 {
		t.Fatalf("cold: %d %s%s", code, out, errOut)
	}
	cold := digest()
	if code, out, errOut := b.gate("build", "--workspace", "ws", "--to", "package"); code != 0 || ssotNamesA(b) != "compiled" {
		t.Fatalf("packaging after a cached compile: %d, compiled %q\n%s%s", code, ssotNamesA(b), out, errOut)
	}
	if warm := digest(); warm != cold {
		t.Fatalf("the warm target differs: %s %s", warm, cold)
	}
	rows := readResult(t, stageDir(t, b, sha), "build")["workspaces"].(map[string]any)["ws"].(map[string]any)["steps"].([]any)
	if sums := rows[0].(map[string]any)["sha256"].(map[string]any); sums["bin.txt"] != cold {
		t.Fatalf("a cached compile returned no target in build.json: %v", rows[0])
	}
}

// L47 L91
func TestSSOTPreflightRunsChecksOnlyAndClaimsNoRelease(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "c", "cmd": stepCmd("check", b.ledger, "checked")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "reads": []string{"src.txt"},
			"build": []string{stepCmd("check", b.ledger, "built")}, "package": []string{stepCmd("check", b.ledger, "packaged")},
			"tests": []string{stepCmd("check", b.ledger, "tested")}}}})
	b.commit("checks and a release")
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 || ssotNamesA(b) != "checked" {
		t.Fatalf("preflight packed or built to run its checks: %d %v, ran %q", code, doc, ssotNamesA(b))
	}
	code, out, _ := b.gate("stored", "--to", "package")
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil || code == 0 || doc["build_status"] != "missing" || doc["tests_status"] != "missing" {
		t.Fatalf("a preflight pass reads as release readiness: %d %s", code, out)
	}
}

// L48
func TestSSOTAWorkspaceWithNoTestsOnThisSystemIsRefused(t *testing.T) {
	b := newBox(t)
	other := either(runtime.GOOS == "windows", "linux", "windows")
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "reads": []string{"src.txt"}, "build": []string{stepCmd("check", b.ledger, "built")},
			"tests": []any{map[string]any{"cmd": stepCmd("pass"), "systems": []string{other}}}}}})
	b.commit("tests for another system only")
	if code, out, _ := b.gate("build", "--workspace", "ws", "--json"); code != 2 || !strings.Contains(out, "has no tests for") || ssotNamesA(b) != "" {
		t.Fatalf("zero applicable tests satisfied a required case: %d %s, ran %q", code, out, ssotNamesA(b))
	}
}

// L53
func TestSSOTAHeadMovedDuringARunStoresNoPass(t *testing.T) {
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "hold"))
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "reads": []string{"src.txt"},
			"build": []string{stepCmd("step", b.ledger, "build", "src.txt", "0") + " && " + stepCmd("hold", hold)}}}})
	sha := b.commit("the selected commit")
	ended, said := make(chan int, 1), new(string)
	go func() {
		code, out, errOut := b.gate("build", "--workspace", "ws")
		*said = out + errOut
		ended <- code
	}()
	ssotAwaitA(t, b, "build")
	b.write("other.txt", "moved\n")
	b.commit("HEAD moves while the run works")
	_ = os.Remove(hold)
	if code := <-ended; code != 1 || !strings.Contains(*said, "files changed while this step ran: other.txt") {
		t.Fatalf("a run whose HEAD moved was admitted: %d\n%s", code, *said)
	}
	if code, out, _ := b.gate("stored", "--commit", sha, "--to", "build"); code == 0 {
		t.Fatalf("its result is stored as the commit's: %s", out)
	}
}

// L57
func TestSSOTAFailedClippyKeepsItsCommandAndReason(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	ssotRustCrateA(b, "ssot_lint", "pub fn one() -> u32 {\n    return 1;\n}\n")
	b.commit("a lint clippy refuses")
	code, out, errOut := b.gate("build", "--workspace", "root")
	found := regexp.MustCompile(`log: (.+)`).FindStringSubmatch(out)
	if code != 1 || found == nil {
		t.Fatalf("a refused clippy: %d %s%s", code, out, errOut)
	}
	log := readText(t, strings.TrimSpace(found[1]))
	if !strings.Contains(log, "$ cargo clippy -p ssot_lint") || !strings.Contains(log, "needless") {
		t.Fatalf("the invocation or its reason was not kept:\n%s", log)
	}
	if !strings.Contains(out, "not-run  b:2") || !strings.Contains(out, "not-run  build:1") {
		t.Fatalf("another build ran after the refusal:\n%s", out)
	}
}

// L71
func TestSSOTAUnitSharedByTheBuildAndPackagePlansCompilesOnce(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	b.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"base\", \"app\"]\n")
	b.write("base/Cargo.toml", "[package]\nname = \"ssot_batch_base\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("base/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.write("app/Cargo.toml", "[package]\nname = \"ssot_batch_app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\nssot_batch_base = { path = \"../base\" }\n")
	b.write("app/src/lib.rs", "pub fn two() -> u32 {\n    ssot_batch_base::one() + 1\n}\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	compile := "cargo build --release --locked --offline -p ssot_batch_app"
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "app", "dir": ".", "kind": "cargo", "b": []string{compile}, "package": []string{compile}}}})
	b.commit("an app and its package")
	code, out, errOut := b.gate("build", "--workspace", "app", "--to", "package")
	if code != 0 || !regexp.MustCompile(`b:1 .*crates: 2 built, 0 reused`).MatchString(out) ||
		!regexp.MustCompile(`package:1 .*crates: 0 built, 2 reused`).MatchString(out) {
		t.Fatalf("the package plan compiled a compatible unit again: %d\n%s%s", code, out, errOut)
	}
}

// L75
func TestSSOTALaterRequestIsRefusedByNameWhileTheFolderIsHeld(t *testing.T) {
	b := newBox(t)
	hold := filepath.Join(b.tmp, "hold")
	b.write("src.txt", "a\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "reads": []string{"src.txt"},
			"build": []string{stepCmd("step", b.ledger, "build", "src.txt", "0") + " && " + stepCmd("hold", hold)}}}})
	first := b.commit("first")
	b.write("src.txt", "b\n")
	b.commit("second")
	_ = b.held(hold)
	running := detached(t, b, "build", "--workspace", "ws")
	ssotAwaitA(t, b, "build")
	code, out, errOut := b.gate("build", "--commit", first, "--workspace", "ws")
	if code != 2 || !strings.Contains(out+errOut, "gate cancel "+running) {
		t.Fatalf("a request for another commit of a busy workspace: %d %s%s", code, out, errOut)
	}
	_ = os.Remove(hold)
	if code, out, errOut := b.gate("wait", running, "--timeout", "2400"); code != 0 {
		t.Fatalf("the accepted job was lost: %d %s%s", code, out, errOut)
	}
	b.git("checkout", "-q", first)
	if code, out, errOut := b.gate("build", "--workspace", "ws"); code != 0 || len(b.ledgerEvents("step")) != 2 {
		t.Fatalf("after release the next job did not run once: %d, %d runs\n%s%s", code, len(b.ledgerEvents("step")), out, errOut)
	}
}

// L81
func TestSSOTACacheRecordNamesItsOwnerAndKey(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "owned", "cmd": stepCmd("pass")}}})
	sha := b.commit("a pass to attribute")
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 {
		t.Fatalf("preflight: %d %v", code, doc)
	}
	files, _ := filepath.Glob(filepath.Join(b.home, "cache", "*", "*.json"))
	owners := map[string]bool{}
	for _, file := range files {
		var rec map[string]any
		if err := json.Unmarshal([]byte(readText(t, file)), &rec); err != nil {
			t.Fatal(err)
		}
		if rec["key"] != strings.TrimSuffix(filepath.Base(file), ".json") || rec["first_commit"] != sha {
			t.Fatalf("a cache record without its key or commit: %s %v", file, rec)
		}
		owners[fmt.Sprint(rec["id"])] = true
	}
	if !owners[stageKey(t, b)+"/owned"] || !owners[stageKey(t, b)+"/standard"] {
		t.Fatalf("cache records do not name their owners: %v", owners)
	}
}

// L82
func TestSSOTPathsWithSpacesResolveAndBadScopesAreRefused(t *testing.T) {
	b := newBox(t)
	b.repo = filepath.Join(b.tmp, "repo with spaces")
	if err := os.MkdirAll(b.repo, 0o755); err != nil {
		t.Fatal(err)
	}
	b.git("init", "-q")
	for _, kv := range [][2]string{{"user.email", "e2e@orthic.local"}, {"user.name", "E2E"}, {"commit.gpgsign", "false"}, {"core.autocrlf", "false"}} {
		b.git("config", kv[0], kv[1])
	}
	b.write("sub dir/in there.txt", "one\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "spaced", "dir": "sub dir", "reads": []string{"sub dir"},
			"build": []string{stepCmd("needs", "in there.txt"), stepCmd("check", b.ledger, "built")}}}})
	sha := b.commit("paths with spaces")
	code, doc := gateJSONIn(t, b, b.tmp, "build", b.repo, "--workspace", "spaced", "--json")
	if code != 0 || doc["commit"] != sha || ssotNamesA(b) != "built" {
		t.Fatalf("a valid path with spaces did not resolve: %d %v", code, doc)
	}
	b.write("sub dir/in there.txt", "two\n")
	next := b.commit("new work")
	for _, scope := range [][]string{{"--workspace", "no such"}, {"--workspace", " "}, {"--workspace", "spaced", "--workspace", "spaced"}} {
		if code, out, _ := b.gate(append([]string{"build"}, scope...)...); code != 2 || ssotNamesA(b) != "built" {
			t.Fatalf("an invalid scope %q did work: %d %s, ran %q", scope, code, out, ssotNamesA(b))
		}
	}
	if exists(filepath.Join(stageDir(t, b, next), "preflight.json")) {
		t.Fatal("an invalid scope ran preflight before it was refused")
	}
}

// L83
func TestSSOTBadMetadataStopsBeforeCompileAndARefusalKeepsTheHold(t *testing.T) {
	requireCargo(t)
	stale := newBox(t)
	ssotRustCrateA(stale, "ssot_meta", "pub fn one() -> u32 {\n    1\n}\n")
	stale.write("dep/Cargo.toml", "[package]\nname = \"ssot_meta_dep\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	stale.write("dep/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n")
	stale.write("Cargo.toml", readText(t, filepath.Join(stale.repo, "Cargo.toml"))+"\n[dependencies]\nssot_meta_dep = { path = \"dep\" }\n")
	sha := stale.commit("a manifest its lock does not have")
	if code, out, errOut := stale.gate("build", "--workspace", "root"); code != 1 || exists(filepath.Join(stageDir(t, stale, sha), "build.json")) {
		t.Fatalf("bad package metadata reached the compile: %d %s%s", code, out, errOut)
	}

	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "hold"))
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "reads": []string{"src.txt"},
			"build": []string{stepCmd("step", b.ledger, "build", "src.txt", "0") + " && " + stepCmd("hold", hold)}}}})
	b.commit("a held build")
	id := detached(t, b, "build", "--workspace", "ws")
	ssotAwaitA(t, b, "build")
	if code, _, _ := b.gate("build", "--workspace", "ws"); code != 2 {
		t.Fatalf("a second owner was taken: %d", code)
	}
	code, doc := gateJSON(t, b, "status", "--folder", b.repo, "--json")
	runs, _ := doc["running"].([]any)
	if code != 0 || len(runs) != 1 || runs[0].(map[string]any)["run_id"] != id {
		t.Fatalf("the hold was overwritten or lost: %d %v", code, doc)
	}
	_ = os.Remove(hold)
	if code, out, errOut := b.gate("wait", id, "--timeout", "2400"); code != 0 {
		t.Fatalf("the holder: %d %s%s", code, out, errOut)
	}
}

// L87
func TestSSOTABuildAccountsForItsWallTime(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "reads": []string{"src.txt"},
			"build": []string{stepCmd("sleep", "1")}, "tests": []string{stepCmd("sleep", "1")}}}})
	sha := b.commit("two steps that take a second")
	code, doc := gateJSON(t, b, "build", "--workspace", "ws", "--json")
	rows := readResult(t, stageDir(t, b, sha), "build")["workspaces"].(map[string]any)["ws"].(map[string]any)["steps"].([]any)
	if code != 0 || rows[0].(map[string]any)["seconds"].(float64) < 0.9 {
		t.Fatalf("a step's time: %d %v", code, rows)
	}
	if total, ok := doc["seconds"].(float64); !ok || total < 2 {
		t.Fatalf("the run does not report its whole time, so what no step or wait explains cannot be seen: %v", doc["seconds"])
	}
}

// L90
func TestSSOTAFailingUnitTestStopsPacking(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "reads": []string{"src.txt"},
			"package": []string{stepCmd("check", b.ledger, "packed")}, "tests": []string{stepCmd("fail", "1")}}}})
	b.commit("a failing unit")
	if code, out, errOut := b.gate("build", "--workspace", "ws", "--to", "package"); code != 1 {
		t.Fatalf("a failing unit: %d %s%s", code, out, errOut)
	}
	if code, out, _ := b.gate("stored", "--to", "package"); code == 0 {
		t.Fatalf("a failing unit did not prevent publication: %s", out)
	}
	if ssotNamesA(b) != "" {
		t.Fatalf("packing ran before the unit tests had passed: %q", ssotNamesA(b))
	}
}

// L93
func TestSSOTAHistoryCheckRunsForEveryNewCommit(t *testing.T) {
	b := newBox(t)
	b.write("src/a.txt", "one\n")
	b.write(".gate.toml", "[[check]]\nid = \"history\"\ncmd = '"+stepCmd("check", b.ledger, "history")+"'\nreads = [\"src\"]\nreads_commit = true\n")
	b.commit("a check of the history")
	for i := 0; i < 2; i++ {
		if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 {
			t.Fatalf("preflight: %d %v", code, doc)
		}
	}
	b.git("commit", "-q", "--allow-empty", "-m", "a new message, the same files")
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 || ssotNamesA(b) != "history,history" {
		t.Fatalf("the pending range was not checked, or the same commit twice: %d %v, ran %q", code, doc, ssotNamesA(b))
	}
}

// L94
func TestSSOTAPassUnderAnotherKeySchemaIsRecomputed(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "c", "cmd": stepCmd("check", b.ledger, "checked")}}})
	b.commit("a pass to age")
	if code, doc := gateJSON(t, b, "preflight", "--json"); code != 0 {
		t.Fatalf("preflight: %d %v", code, doc)
	}
	files, _ := filepath.Glob(filepath.Join(b.home, "cache", "*", "*.json"))
	if len(files) == 0 {
		t.Fatal("no pass was stored")
	}
	for _, file := range files {
		var rec map[string]any
		if err := json.Unmarshal([]byte(readText(t, file)), &rec); err != nil {
			t.Fatal(err)
		}
		rec["key"] = "made-under-another-schema"
		raw, _ := json.Marshal(rec)
		if err := os.WriteFile(file, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	code, doc := gateJSON(t, b, "preflight", "--json")
	if code != 0 || checkRows(doc)["c"]["cached"] != false || ssotNamesA(b) != "checked,checked" {
		t.Fatalf("a stale record was trusted, or the miss was not safe: %d %v, ran %q", code, doc, ssotNamesA(b))
	}
}
