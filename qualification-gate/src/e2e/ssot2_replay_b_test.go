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
	"time"
)

// Round 2 of batch replay-b: the clauses the first round left unobserved (see the batch's rows.json).

// ssot2ReplayBBuildTool builds a testdata program (testdata/ssot2-replay-b/<name>) and returns the executable.
func ssot2ReplayBBuildTool(t *testing.T, name, dest string) {
	t.Helper()
	src, err := filepath.Abs(filepath.Join("testdata", "ssot2-replay-b", name, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command("go", "build", "-trimpath", "-o", dest, src)
	c.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
	if raw, err := c.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", name, err, raw)
	}
}

// ssot2ReplayBStarts is how many times the counting tool started (one file each).
func ssot2ReplayBStarts(dir string) int {
	entries, _ := os.ReadDir(dir)
	n := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "start-") {
			n++
		}
	}
	return n
}

// L147: native stand-ins of two gate homes on one PATH took each other for the real tool and started each other
// without end. Besides the call ending with the tool's own line, the real tool must be started exactly once.
func TestL147TwoHomesStandInsReachTheSelectedRealToolExactlyOnceAndNeverEachOther(t *testing.T) {
	n := newNativeBox(t)
	ssot2ReplayBBuildTool(t, "countingtool", filepath.Join(n.real, "cmake"+exeExt))
	other := filepath.Join(n.tmp, "other-home")
	install := exec.Command(n.bin, "standin", "install")
	install.Env = append(n.envList(), "GATE_HOME="+other)
	if raw, err := install.CombinedOutput(); err != nil {
		t.Fatalf("gate standin install in a second home: %v\n%s", err, raw)
	}
	if got := ssot2ReplayBStarts(n.log); got != 0 {
		t.Fatalf("the real tool started before any call: %d", got)
	}
	orders := [][]string{
		{filepath.Join(other, "bin", "native"), filepath.Join(n.home, "bin", "native")},
		{filepath.Join(n.home, "bin", "native"), filepath.Join(other, "bin", "native")},
	}
	for i, order := range orders {
		c := exec.Command(filepath.Join(order[0], "cmake"+exeExt), "--version")
		c.Env = withPathFirst(n.envBox, order...)
		var out, errOut bytes.Buffer
		c.Stdout, c.Stderr = &out, &errOut
		apart(c)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		ended := make(chan error, 1)
		go func() { ended <- c.Wait() }()
		select {
		case <-ended:
		case <-time.After(15 * time.Second):
			killAll(c)
			<-ended
			t.Fatalf("cmake --version through %v: the stand-ins of two homes were still starting each other after 15 seconds; the real tool started %d times", order, ssot2ReplayBStarts(n.log))
		}
		if c.ProcessState.ExitCode() != 0 || strings.TrimSpace(out.String()) != "counting tool 1.0" {
			t.Fatalf("cmake --version through %v: %d %s%s", order, c.ProcessState.ExitCode(), out.String(), errOut.String())
		}
		if got := ssot2ReplayBStarts(n.log); got != i+1 {
			t.Fatalf("after call %d the real tool had started %d times (want %d, once a call)", i+1, got, i+1)
		}
	}
}

// ssot2ReplayBHugeCfg is a cfg name no OS hands to a program as one argument: past the 128 KB one argument may
// have on Linux, past the 1 MB a whole line may have on macOS, and past the 32767 characters of a Windows line.
// Cargo then hands rustdoc its arguments as a response file, `@...cargo-argfile.XXXX`.
var ssot2ReplayBHugeCfg = strings.Repeat("w", 1200000)

// ssot2ReplayBWideDoctestCrate is a repository with one crate whose only doctest exists when the huge cfg is
// given to rustdoc, with a real rustdoc behind a shim that notes the response files it is handed.
func ssot2ReplayBWideDoctestCrate(t *testing.T, extraFlags string) (*envBox, string) {
	t.Helper()
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Fatalf("this test needs cargo on the PATH: %v", err)
	}
	b := newBox(t)
	if code, out, errOut := b.gate("standin", "install"); code != 0 {
		t.Fatalf("gate standin install: %d %s%s", code, out, errOut)
	}
	shimDir := filepath.Join(b.tmp, "shim-bin")
	if err := os.MkdirAll(shimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ssot2ReplayBBuildTool(t, "rustdocshim", filepath.Join(shimDir, "rustdoc"+exeExt))
	key, value := pathOf(b)
	b.env[key] = shimDir + string(os.PathListSeparator) + value
	b.env["SHIMLOG"] = filepath.Join(b.tmp, "shim-log")
	b.env["SHIMMARK"] = "--cfg=" + ssot2ReplayBHugeCfg[:64]
	if err := os.MkdirAll(b.env["SHIMLOG"], 0o755); err != nil {
		t.Fatal(err)
	}
	b.write("Cargo.toml", "[package]\nname = \"widecmd\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("src/lib.rs", "#[cfg("+ssot2ReplayBHugeCfg+")]\n/// ```\n/// assert_eq!(2 + 2, 4);\n/// ```\npub fn gated() {}\n")
	b.write(".cargo/config.toml", "[build]\nrustdocflags = [\"--cfg="+ssot2ReplayBHugeCfg+"\""+extraFlags+"]\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.writeConfig(map[string]any{
		"env":    []string{"SHIMLOG", "SHIMMARK"},
		"checks": []any{map[string]any{"id": "manifest", "reads": []any{"Cargo.toml"}, "cmd": stepCmd("needs", "Cargo.toml")}},
		"workspaces": []any{map[string]any{"id": "main", "dir": ".", "reads": []any{"Cargo.toml", "Cargo.lock", "src", ".cargo"},
			"b": []any{"cargo test --locked --release --doc"}}},
	})
	b.commit("a crate whose rustdoc line is longer than any OS takes")
	b.startServices()
	return b, b.env["SHIMLOG"]
}

// ssot2ReplayBShimCalls is what the shim noted, one line per call.
func ssot2ReplayBShimCalls(dir string) (lines []string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		raw, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		lines = append(lines, strings.TrimSpace(string(raw)))
	}
	return lines
}

// L153: the sample never produced the command lengths of a real app, so the stand-in ran Cargo's response file as a
// program (on Windows). A rustdoc line past what the OS takes makes the real Cargo hand a response file on every host;
// the stand-in must read it, keep every argument and pass it on.
func TestL153ARustdocLineLongerThanTheOSTakesReachesTheRealRustdocAsAResponseFileWithEveryArgument(t *testing.T) {
	b, shimLog := ssot2ReplayBWideDoctestCrate(t, "")
	_, reply := b.runJSON("b")
	if reply["status"] != "queued" {
		t.Fatalf("the request: %v", reply)
	}
	code, results := b.waitJobs(reply)
	step := stepNamed(results[0], "b:1")
	log, _ := os.ReadFile(fmt.Sprint(step["log"]))
	if code != 0 || results[0]["status"] != "pass" || !strings.Contains(string(log), "1 passed") {
		t.Fatalf("the doctest that exists only with the whole long line (%s): %d %v\n%s", runtime.GOOS, code, results[0]["status"], string(log[max(0, len(log)-3000):]))
	}
	want := fmt.Sprintf("argfile bytes=%d readable=true marker=true", 0)
	got := false
	for _, line := range ssot2ReplayBShimCalls(shimLog) {
		var n int
		if _, err := fmt.Sscanf(line, "argfile bytes=%d readable=true marker=true", &n); err == nil && n >= len(ssot2ReplayBHugeCfg) {
			got = true
		}
	}
	if !got {
		t.Fatalf("the real rustdoc was never handed a response file holding the whole line (%s); calls: %q (shape %q)", runtime.GOOS, ssot2ReplayBShimCalls(shimLog), want)
	}
}

// The other arm: what a response file holds is held to the same rules as a line given in words. A line that
// writes documentation outside the gate's folders, inside a response file, is refused.
func TestL153AnOffPolicyArgumentInsideAResponseFileIsRefusedWithItsOwnReason(t *testing.T) {
	outside := filepath.ToSlash(filepath.Join(os.TempDir(), "ssot2-replay-b-outside-docs"))
	b, _ := ssot2ReplayBWideDoctestCrate(t, ", \"-o\", \""+outside+"\"")
	_, reply := b.runJSON("b")
	if reply["status"] != "queued" {
		t.Fatalf("the request: %v", reply)
	}
	code, results := b.waitJobs(reply)
	step := stepNamed(results[0], "b:1")
	log, _ := os.ReadFile(fmt.Sprint(step["log"]))
	if code == 0 || results[0]["status"] == "pass" || !strings.Contains(string(log), "this documentation is written outside the gate's target and build folders") {
		t.Fatalf("a response file that writes outside the gate's folders (%s): %d %v\n%s", runtime.GOOS, code, results[0]["status"], string(log[max(0, len(log)-3000):]))
	}
}

// ssot2ReplayBFakeRustc builds the interruptible stand-in rustc (testdata/ssot2-replay-b/interruptrustc), puts it
// first on the box's PATH and returns its folder.
func ssot2ReplayBInterruptibleRustc(t *testing.T, b *envBox) string {
	t.Helper()
	dir := filepath.Join(b.tmp, "fake-bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ssot2ReplayBBuildTool(t, "interruptrustc", filepath.Join(dir, "rustc"+exeExt))
	key, value := pathOf(b)
	b.env[key] = dir + string(os.PathListSeparator) + value
	return dir
}

// ssot2ReplayBWaitFor polls until the file exists, up to a deadline, and returns what it holds.
func ssot2ReplayBWaitFor(t *testing.T, path string, what string) string {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(raw)) != "" {
			return strings.TrimSpace(string(raw))
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s never appeared (%s)", what, path)
	return ""
}

func ssot2ReplayBKill(t *testing.T, pid int) {
	t.Helper()
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}

// L150, the part the first test could not reach: an installation that is cut short. Two homes of one machine ask for
// a toolchain the machine does not have; the first one's installer is killed half way, leaving a partial download.
// The other, waiting under the machine's one install lock, must get the lock, finish the install once (the
// partial one is repaired, not repeated by every asker), and leave exactly one completion record; the first home,
// asked again, installs nothing more. No step is ever free to install.
func TestL150AnInstallationCutShortIsRecoveredOnceUnderTheLockAndNoStepInstallsOne(t *testing.T) {
	first := newBox(t)
	fake := ssot2ReplayBInterruptibleRustc(t, first)
	first.env["RUSTUP_HOME"] = filepath.Join(first.tmp, "rustup")
	if err := os.MkdirAll(first.env["RUSTUP_HOME"], 0o755); err != nil {
		t.Fatal(err)
	}
	second := newBox(t)
	for _, k := range []string{"PATH", "RUSTUP_HOME", "XDG_CACHE_HOME", "LOCALAPPDATA", "HOME"} {
		second.env[k] = first.env[k]
	}
	if key, _ := pathOf(first); key != "PATH" {
		second.env[key] = first.env[key]
	}
	if err := os.WriteFile(filepath.Join(fake, "rustc.hang"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	boxes := []*envBox{first, second}
	for _, b := range boxes {
		b.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\n")
		ssotReplayBOneWorkspace(b, map[string]any{"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"},
			"b": []string{stepCmd("envdump", b.ledger, "main-b", "RUSTUP_AUTO_INSTALL")}}}})
		b.commit("a commit that pins a toolchain the machine does not have")
		b.startServices()
	}
	type answer struct{ out, errOut string }
	asked := make([]chan answer, 2)
	cmds := make([]*exec.Cmd, 2)
	ask := func(i int) {
		asked[i] = make(chan answer, 1)
		b := boxes[i]
		c := exec.Command(b.bin, "run", "--to", "b", "--json")
		c.Dir, c.Env = b.repo, b.envList()
		var out, errOut strings.Builder
		c.Stdout, c.Stderr = &out, &errOut
		cmds[i] = c
		go func(done chan answer) {
			_ = c.Run()
			done <- answer{out.String(), errOut.String()}
		}(asked[i])
	}
	ask(0)
	hanging := ssot2ReplayBWaitFor(t, filepath.Join(fake, "rustc.hanging"), "the first installer's note that it is half way")
	var installer, owner int
	if _, err := fmt.Sscanf(hanging, "%d %d", &installer, &owner); err != nil {
		t.Fatalf("the installer's note: %q", hanging)
	}
	ask(1) // the second home now waits for the lock the first holds
	// The second is really waiting: it has not started an install of its own.
	time.Sleep(700 * time.Millisecond)
	if n := ssotReplayBCount(ssotReplayBCalls(fake), "auto=allowed"); n != 1 {
		t.Fatalf("while the first install was under way rustup was allowed to install %d times: %v", n, ssotReplayBCalls(fake))
	}
	if err := os.Remove(filepath.Join(fake, "rustc.hang")); err != nil {
		t.Fatal(err)
	}
	ssot2ReplayBKill(t, owner)
	ssot2ReplayBKill(t, installer)
	secondAnswer := <-asked[1]
	var reply map[string]any
	if err := json.Unmarshal([]byte(secondAnswer.out), &reply); err != nil || reply["status"] != "queued" {
		t.Fatalf("the second home's request after the first install was cut short: %s%s", secondAnswer.out, secondAnswer.errOut)
	}
	if code, results := second.waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the second home's job: %d %v", code, results)
	}
	// The installer ran inside the first home's service, which died with it; its waiting request dies with it too.
	if cmds[0].Process != nil {
		_ = cmds[0].Process.Kill()
	}
	<-asked[0]
	first.startService("serve")
	if _, err := os.Stat(filepath.Join(fake, "rustc.recovered")); err != nil {
		t.Fatalf("the cut-short install was not picked up again where it was left: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fake, "rustc.partial")); err == nil {
		t.Fatal("a partial download is still there after the recovery")
	}
	// The first home, asked again, finds the install done.
	for tries := 0; ; tries++ {
		_, again := first.runJSON("b")
		if again["status"] == "pass" {
			break
		}
		if again["status"] == "queued" {
			if code, results := first.waitJobs(again); code != 0 || results[0]["status"] != "pass" {
				t.Fatalf("the first home's job: %d %v", code, results)
			}
			break
		}
		if busy, _ := again["busy"].([]any); again["status"] == "busy" && len(busy) > 0 && tries < 5 { // a job of its own request still running
			first.gate("wait", fmt.Sprint(busy[0].(map[string]any)["job"]), "--timeout", "60")
			continue
		}
		t.Fatalf("the first home's request again: %v", again)
	}
	calls := ssotReplayBCalls(fake)
	if n := ssotReplayBCount(calls, "auto=allowed"); n != 2 {
		t.Fatalf("rustup was allowed to install %d times for one install cut short and then recovered (want 2: the cut one and its recovery): %v", n, calls)
	}
	done := 0
	_ = filepath.Walk(first.tmp, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && info.Name() == ".installed" {
			done++
		}
		return nil
	})
	if done != 1 {
		t.Fatalf("the recovered install left %d completion records, want exactly 1", done)
	}
	for _, b := range boxes {
		for _, ev := range b.ledgerEvents("env") {
			if got := fmt.Sprint(ev["env"].(map[string]any)["RUSTUP_AUTO_INSTALL"]); got != "0" {
				t.Fatalf("a step was left free to install a toolchain: RUSTUP_AUTO_INSTALL=%s", got)
			}
		}
	}
}

func ssot2ReplayBCountSetup(b *envBox, name string) (n int) {
	for _, ev := range b.ledgerEvents("setup") {
		if ev["name"] == name {
			n++
		}
	}
	return n
}

// L164: a setup step that declares no outputs was taken as done on its marker alone. The first round saw a product
// removed; here the product keeps its name, its size and its time, and only its content changed.
func TestL164AProductOfASetupWithNoOutputsChangedInContentKeepingItsMarkerRunsTheSetupAndItsStepsAgain(t *testing.T) {
	b := newBox(t)
	b.write("lock.txt", "v1\n")
	b.write("ws1/src.txt", "one\n")
	cfg := setupConfig(b)
	ws := cfg["workspaces"].([]map[string]any)[0]
	ws["setup"] = []map[string]any{{"cmd": stepCmd("setup", b.ledger, "ws", "../lock.txt"), "reads": []string{"lock.txt"}}}
	b.writeConfig(cfg)
	b.commit("a setup step that declares no outputs")
	b.startServices()
	build := func(why string) {
		t.Helper()
		_, reply := b.runJSON("b")
		if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
			t.Fatalf("%s: %d %v %v", why, code, reply, results)
		}
	}
	build("the first build")
	builds, _ := filepath.Glob(filepath.Join(b.home, "builds", "*"))
	if len(builds) != 1 {
		t.Fatalf("the gate's copies: %v", builds)
	}
	product := filepath.Join(builds[0], "src", "ws1", "ws-installed.txt")
	if raw, _ := os.ReadFile(product); string(raw) != "v1\n" {
		t.Fatalf("the setup's product: %q", raw)
	}
	// Control: an edit that the setup does not read runs the build again and leaves the setup's mark standing.
	b.write("ws1/src.txt", "two\n")
	b.commit("an edit the setup step does not read")
	build("after an edit the setup step does not read")
	if got := ssot2ReplayBCountSetup(b, "ws"); got != 1 {
		t.Fatalf("with its product untouched the workspace's setup ran %d times in all, want 1 (setup ran: %s)", got, setupsRun(b))
	}
	stepsBefore := ssotReplayBSteps(b)
	// The recorded failure: same name, same size, same time, other content.
	info, err := os.Stat(product)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(product, []byte("v9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(product, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	b.write("ws1/src.txt", "three\n")
	b.commit("another edit the setup step does not read")
	build("after the setup's product changed in content")
	if got := ssot2ReplayBCountSetup(b, "ws"); got != 2 {
		t.Fatalf("a product changed in content, its marker kept: the workspace's setup ran %d times in all, want 2 (setup ran: %s)", got, setupsRun(b))
	}
	if got := ssotReplayBSteps(b); got != stepsBefore+1 {
		t.Fatalf("the build step that uses the setup's product ran %d times after it (want 1)", got-stepsBefore)
	}
	if raw, _ := os.ReadFile(product); string(raw) != "v1\n" {
		t.Fatalf("the changed product was trusted: it holds %q, want what the setup makes, \"v1\\n\"", raw)
	}
}

func ssot2ReplayBLabels(b *envBox) map[string]int {
	got := map[string]int{}
	for _, ev := range b.ledgerEvents("step") {
		got[fmt.Sprint(ev["label"])]++
	}
	return got
}

// L157, the half the first round left: with every discovered dependency among a workspace's reads, a change to a
// file of that dependency invalidates the workspace that reads it and no other; a change to another workspace's own
// file invalidates that workspace alone.
func TestL157ADependencyAmongTheReadsInvalidatesOnlyTheWorkspaceThatReadsIt(t *testing.T) {
	b := newBox(t)
	b.write("libs/shared/api.txt", "api v1\n")
	b.write("app/src.txt", "app v1\n")
	b.write("other/src.txt", "other v1\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "c1", "cmd": stepCmd("pass"), "reads": []string{"app", "other", "libs"}}},
		"workspaces": []map[string]any{
			{"id": "app", "dir": "app", "reads": []string{"app", "libs/shared"},
				"b": []string{stepCmd("step", b.ledger, "app-b", "../libs/shared/api.txt", "0")}},
			{"id": "other", "dir": "other", "reads": []string{"other"},
				"b": []string{stepCmd("step", b.ledger, "other-b", "src.txt", "0")}},
		},
	})
	b.commit("two workspaces, one of which depends on libs/shared")
	b.startServices()
	build := func(why string) {
		t.Helper()
		_, reply := b.runJSON("b")
		if reply["status"] == "queued" {
			if code, results := b.waitJobs(reply); code != 0 || len(results) == 0 || results[0]["status"] != "pass" {
				t.Fatalf("%s: %d %v", why, code, results)
			}
		}
	}
	build("the first build")
	if got := ssot2ReplayBLabels(b); got["app-b"] != 1 || got["other-b"] != 1 {
		t.Fatalf("after the first build each workspace's step ran once: %v", got)
	}
	b.write("libs/shared/api.txt", "api v2\n")
	b.commit("a change to the dependency")
	build("after the dependency changed")
	if got := ssot2ReplayBLabels(b); got["app-b"] != 2 || got["other-b"] != 1 {
		t.Fatalf("a change in libs/shared must run only the workspace that reads it again (want app-b 2, other-b 1): %v", got)
	}
	b.write("other/src.txt", "other v2\n")
	b.commit("a change to the other workspace's own file")
	build("after the other workspace changed")
	if got := ssot2ReplayBLabels(b); got["app-b"] != 2 || got["other-b"] != 2 {
		t.Fatalf("a change in other/ must run only that workspace again (want app-b 2, other-b 2): %v", got)
	}
}

// L162, the build-script side effects: a build script that downloads, or that writes files without naming OUT_DIR,
// breaks rule B2 of its own and no other rule; one that only reads and writes under OUT_DIR is clean.
func TestL162ABuildScriptThatDownloadsOrWritesIntoTheSourceBreaksRuleB2Alone(t *testing.T) {
	bin := ssotReplayBStandardBinary(t)
	base := ssotReplayBApp(nil)
	ssotReplayBExpect(t, bin, base, "the app as the standard says")
	script := func(body string) map[string][]byte {
		return ssotReplayBWith(base, map[string]string{"app/crates/core/build.rs": body})
	}
	ssotReplayBExpect(t, bin, script("fn main() {\n    println!(\"cargo:rerun-if-changed=build.rs\");\n}\n"), "a build script that does nothing but name itself")
	ssotReplayBExpect(t, bin, script("fn main() {\n    let out = std::env::var(\"OUT_DIR\").unwrap();\n    std::fs::write(format!(\"{out}/gen.rs\"), \"\").unwrap();\n}\n"), "a build script that writes under OUT_DIR")
	downloads := script("use std::process::Command;\nfn main() {\n    Command::new(\"curl\").arg(\"https://example.invalid/x\").status().unwrap();\n}\n")
	ssotReplayBExpect(t, bin, downloads, "a build script that runs curl", "B2")
	if _, _, out := ssotReplayBRules(t, bin, downloads); !strings.Contains(out, "downloads: a build reads only the commit and its locked dependencies") {
		t.Fatalf("the download is not named:\n%s", out)
	}
	library := script("fn main() {\n    let _ = reqwest::blocking::get(\"https://example.invalid/x\");\n}\n")
	ssotReplayBExpect(t, bin, library, "a build script that calls an HTTP library", "B2")
	writes := script("fn main() {\n    std::fs::write(\"src/generated.rs\", \"\").unwrap();\n}\n")
	ssotReplayBExpect(t, bin, writes, "a build script that writes into the source", "B2")
	if _, _, out := ssotReplayBRules(t, bin, writes); !strings.Contains(out, "writes files and never names OUT_DIR: it writes into the source") {
		t.Fatalf("the write into the source is not named:\n%s", out)
	}
}

// L177, the part that needs the hour to be over: the request's one horizon ends a step that is running, and what it
// leaves behind is cleaned up inside it. The hour itself cannot be waited for, so the deadline the gate recorded for
// the queued job is brought to a few seconds ahead (as L96's test does for a job still queued); the job then starts
// with only those seconds left, its step is cut at the horizon, nothing of it is left, and the next request is
// served.
func TestL177ARunningStepIsEndedAtTheRequestsHorizonAndNothingIsLeftBehind(t *testing.T) {
	b := newBox(t)
	busyHold := b.held(filepath.Join(b.tmp, "hold-busy"))
	lateHold := b.held(filepath.Join(b.tmp, "hold-late"))
	for _, id := range []string{"busy", "late", "next"} {
		b.write(id+"/a.txt", id+"\n")
	}
	step := func(id string, hold string) []string {
		if hold != "" {
			return []string{stepCmd("hold", hold)}
		}
		return []string{stepCmd("step", b.ledger, id+"-b", "a.txt", "0")}
	}
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "c1", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{
			{"id": "busy", "dir": "busy", "reads": []string{"busy"}, "b": step("busy", busyHold)},
			{"id": "late", "dir": "late", "reads": []string{"late"}, "b": step("late", lateHold)},
			{"id": "next", "dir": "next", "reads": []string{"next"}, "b": step("next", "")},
		}})
	b.commit("three workspaces")
	b.startServices()
	_, first := b.runJSON("b", "--workspace", "busy")
	busyJob := jobIDs2(first)
	if len(busyJob) != 1 {
		t.Fatalf("the first request: %v", first)
	}
	laneState(t, b, "running", busyJob[0])
	_, second := b.runJSON("b", "--workspace", "late")
	lateJob := jobIDs2(second)
	if len(lateJob) != 1 {
		t.Fatalf("the second request: %v", second)
	}
	// The horizon of the second request is a few seconds off.
	path := filepath.Join(b.home, "queue", lateJob[0]+".json")
	var queued map[string]any
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &queued) != nil {
		t.Fatalf("the queued job's record: %v %s", err, raw)
	}
	horizon := float64(time.Now().Add(8*time.Second).UnixNano()) / 1e9
	queued["deadline"] = horizon
	raw, _ = json.Marshal(queued)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(busyHold); err != nil {
		t.Fatal(err)
	}
	state := laneState(t, b, "running", lateJob[0])
	pid, _ := state["step_pid"].(float64)
	res := resultOf(t, b, lateJob[0])
	if time.Now().Before(time.Unix(0, int64(horizon*1e9)).Add(-100 * time.Millisecond)) {
		t.Fatalf("the job's step ended before its horizon: %v", res)
	}
	cut := stepNamed(res, "b:1")
	if res["status"] != "fail" || cut == nil || cut["status"] != "fail" || cut["exit"] != 124.0 {
		t.Fatalf("a step running at the end of the request's horizon was not ended by it (want fail, exit 124): job %v, step %v", res["status"], cut)
	}
	waitFor(t, "the cut step's process to be gone", func() bool { return pid == 0 || !pidAlive(int(pid)) })
	// The runner writes the result first, then takes the job out of its lanes and lets go of the job's lock: what is left
	// behind is read once it has let go (15 December 2026, Windows: the running lane was read between the two, while the
	// runner's removal of the record was still being retried).
	waitFor(t, "the cut job's runner to let go of it", func() bool {
		release, ok := holdLock(filepath.Join(b.home, "jobs", lateJob[0], "run.lock"))
		if ok {
			release()
		}
		return ok
	})
	nothingLeft(t, b, lateJob[0])
	// Cleanup finished: the lane is free, and the next request is served and passes.
	if ran2, reply := ssotReplayBAskWorkspace(t, b, "next"); !ran2 {
		t.Fatalf("the request after the expired one was not run: %v", reply)
	}
}

// L195, the other half of the trim: the last private output of a repository expires after a shared hit, and the
// checkout and the repository's control files (index, setup, audit, sync.json) stay; only when the checkout itself
// has been idle for the whole period does the trim take it with every one of those control files.
func TestL195ACheckoutAndItsControlFilesGoOnlyWhenTheRepositoryIsIdleAndStayWhileItsOutputExpires(t *testing.T) {
	b := newBox(t)
	b.write("lock.txt", "v1\n")
	b.write("ws1/src.txt", "one\n")
	b.writeConfig(setupConfig(b))
	b.commit("a repository with setup steps")
	b.startServices()
	_, reply := b.runJSON("b")
	if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the first build: %v %v", reply, results)
	}
	if _, again := b.runJSON("b"); again["status"] != "pass" || len(again["jobs"].([]any)) != 0 { // the shared hit
		t.Fatalf("the same request again: %v", again)
	}
	repos, _ := filepath.Glob(filepath.Join(b.home, "builds", "*"))
	if len(repos) != 1 {
		t.Fatalf("the gate's copies: %v", repos)
	}
	repo := repos[0]
	// What the trim of an idle repository removes is src, index, setup, audit and sync.json; "audit" holds a step's
	// mark only while a step has not ended, so it is there or not as the build left it.
	var parts []string
	for _, part := range []string{"src", "index", "setup", "audit", "sync.json"} {
		if exists(filepath.Join(repo, part)) {
			parts = append(parts, part)
		}
	}
	for _, need := range []string{"src", "index", "setup", "sync.json"} {
		if !exists(filepath.Join(repo, need)) {
			t.Fatalf("a built repository has no %s in %s (has %v)", need, repo, parts)
		}
	}
	b.stopServices() // trim is refused while a service holds work; nothing is queued or running
	// 1. Only the private outputs go cold: the outputs go, the checkout and its control files stay.
	markers, _ := filepath.Glob(filepath.Join(repo, "out", "*", ".gate-last-built.json"))
	if len(markers) == 0 {
		t.Fatalf("no workspace output marker in %s", repo)
	}
	agedAMonth(t, markers...)
	if code, out, errOut := b.gate("trim"); code != 0 {
		t.Fatalf("trim of idle outputs: %d %s%s", code, out, errOut)
	}
	for _, marker := range markers {
		if exists(filepath.Dir(marker)) {
			t.Fatalf("the idle output was kept: %s", filepath.Dir(marker))
		}
	}
	for _, part := range parts {
		if !exists(filepath.Join(repo, part)) {
			t.Fatalf("expiring the last private output took %s with it", part)
		}
	}
	// 2. Control: the checkout is recent, the repository's folder is old: still nothing of the checkout goes.
	agedAMonth(t, repo)
	if code, out, errOut := b.gate("trim"); code != 0 {
		t.Fatalf("trim with a recent checkout: %d %s%s", code, out, errOut)
	}
	for _, part := range parts {
		if !exists(filepath.Join(repo, part)) {
			t.Fatalf("a recently used checkout lost %s", part)
		}
	}
	// 3. The checkout is idle too: it goes, and with it every control file.
	agedAMonth(t, filepath.Join(repo, "src"), repo)
	if code, out, errOut := b.gate("trim"); code != 0 {
		t.Fatalf("trim of an idle repository: %d %s%s", code, out, errOut)
	}
	for _, part := range parts {
		if exists(filepath.Join(repo, part)) {
			t.Fatalf("trim left %s of a repository idle for a month", part)
		}
	}
	// What was removed is made again when asked for.
	b.startServices()
	_, reply = b.runJSON("b")
	if code, results := b.waitJobs(reply); reply["status"] != "queued" || code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the build after the trim: %v %v", reply, results)
	}
}
