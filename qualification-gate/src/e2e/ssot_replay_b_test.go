package e2e_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Rows L147-L195 of the register (batch replay-b). Each test below drives the built gate through the original
// trigger of the failure it is named for; the tests that were already there for the other rows are named in the
// batch's rows.json.

// ssotReplayBFakeRustc builds a stand-in rustc (testdata/ssot-replay-b/fakerustc), puts it first on the box's PATH
// and returns its folder: rustc.version there says which version it is, rustc.calls lists each call.
func ssotReplayBFakeRustc(t *testing.T, b *envBox) string {
	t.Helper()
	src, err := filepath.Abs(filepath.Join("testdata", "ssot-replay-b", "fakerustc", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(b.tmp, "fake-bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(dir, "rustc"+exeExt), src)
	c.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
	if raw, err := c.CombinedOutput(); err != nil {
		t.Fatalf("build the stand-in rustc: %v\n%s", err, raw)
	}
	key, value := pathOf(b)
	b.env[key] = dir + string(os.PathListSeparator) + value
	return dir
}

func ssotReplayBSetVersion(t *testing.T, dir, version string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "rustc.version"), []byte(version+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// ssotReplayBCalls is what the stand-in rustc was asked, one "auto=..." line a call.
func ssotReplayBCalls(dir string) []string {
	raw, _ := os.ReadFile(filepath.Join(dir, "rustc.calls"))
	if strings.TrimSpace(string(raw)) == "" {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

func ssotReplayBCount(lines []string, want string) (n int) {
	for _, l := range lines {
		if l == want {
			n++
		}
	}
	return n
}

// ssotReplayBOneWorkspace is a repository with one Rust-kind workspace "main" in app/ whose build step notes itself
// in the ledger, and one check.
func ssotReplayBOneWorkspace(b *envBox, extra map[string]any) {
	b.write("app/a.txt", "1\n")
	cfg := map[string]any{
		"checks": []map[string]any{{"id": "c1", "cmd": stepCmd("pass"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"},
			"b": []string{stepCmd("step", b.ledger, "main-b", "a.txt", "0")}}},
	}
	for k, v := range extra {
		cfg[k] = v
	}
	b.writeConfig(cfg)
}

func ssotReplayBSteps(b *envBox) int { return len(b.ledgerEvents("step")) }

// ssotReplayBAsk asks for a stage and says whether a job had to run (and waits for it), and the reply.
func ssotReplayBAsk(t *testing.T, b *envBox, to string) (ran bool, reply map[string]any) {
	t.Helper()
	_, reply = b.runJSON(to)
	if reply["status"] == "queued" {
		if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
			t.Fatalf("the job for --to %s: %d %v", to, code, results)
		}
		return true, reply
	}
	return false, reply
}

// L150: two checks raced to install the same Rust pin; the pin is installed once, under one lock, and no step may
// install one. Two gate homes of one machine share the Rust installation and the account's cache, as two checks of
// one machine do: each is asked for a commit that pins a toolchain the machine does not have, at the same moment.
func TestL150AnAllowedMissingToolchainRequestedAtOnceIsInstalledOnceAndNoStepInstallsOne(t *testing.T) {
	first := newBox(t)
	fake := ssotReplayBFakeRustc(t, first)
	first.env["RUSTUP_HOME"] = filepath.Join(first.tmp, "rustup")
	if err := os.MkdirAll(first.env["RUSTUP_HOME"], 0o755); err != nil {
		t.Fatal(err)
	}
	second := newBox(t)
	// One account: the account's shared folder is XDG_CACHE_HOME on Linux, LOCALAPPDATA on Windows and under HOME on
	// macOS (os.UserCacheDir). Without HOME the two requests were two accounts on macOS, each with its own install lock.
	for _, k := range []string{"PATH", "RUSTUP_HOME", "XDG_CACHE_HOME", "LOCALAPPDATA", "HOME"} {
		second.env[k] = first.env[k]
	}
	if key, _ := pathOf(first); key != "PATH" {
		second.env[key] = first.env[key]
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
	answers := make([]answer, len(boxes))
	var wg sync.WaitGroup
	for i, b := range boxes {
		wg.Add(1)
		go func(i int, b *envBox) {
			defer wg.Done()
			c := exec.Command(b.bin, "run", "--to", "b", "--json")
			c.Dir, c.Env = b.repo, b.envList()
			var out, errOut strings.Builder
			c.Stdout, c.Stderr = &out, &errOut
			_ = c.Run()
			answers[i] = answer{out.String(), errOut.String()}
		}(i, b)
	}
	wg.Wait()
	for i, a := range answers {
		var reply map[string]any
		if err := json.Unmarshal([]byte(a.out), &reply); err != nil || reply["status"] != "queued" {
			t.Fatalf("request %d: %s%s", i, a.out, a.errOut)
		}
		if code, results := boxes[i].waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
			t.Fatalf("job %d: %d %v", i, code, results)
		}
	}
	calls := ssotReplayBCalls(fake)
	if n := ssotReplayBCount(calls, "auto=allowed"); n != 1 {
		t.Fatalf("rustup was allowed to install %d times for one pin asked for twice at once; calls: %v", n, calls)
	}
	if ssotReplayBCount(calls, "auto=0") == 0 {
		t.Fatalf("the gate never asked the toolchain a question with installing switched off: %v", calls)
	}
	done := 0
	_ = filepath.Walk(first.tmp, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && info.Name() == ".installed" {
			done++
		}
		return nil
	})
	if done != 1 {
		t.Fatalf("the install left %d completion records, want exactly 1", done)
	}
	for _, b := range boxes {
		seen := b.ledgerEvents("env")
		if len(seen) == 0 {
			t.Fatal("the build step never reported its environment")
		}
		for _, ev := range seen {
			if got := fmt.Sprint(ev["env"].(map[string]any)["RUSTUP_AUTO_INSTALL"]); got != "0" {
				t.Fatalf("a step was left free to install a toolchain: RUSTUP_AUTO_INSTALL=%s", got)
			}
		}
	}
}

// L152: a tool answered once for the life of the service kept an obsolete identity; a fingerprint was looked at for
// the repository's root only.
func TestL152AToolUpdatedBetweenRequestsIsSeenByTheSecondAndAFingerprintFailingForOneWorkspaceStopsTheRequest(t *testing.T) {
	b := newBox(t)
	fake := ssotReplayBFakeRustc(t, b)
	ssotReplayBSetVersion(t, fake, "1.100.1")
	ssotReplayBOneWorkspace(b, nil)
	b.commit("one workspace")
	b.startServices() // the services outlive both requests: what they learned about the tool must not
	if ran, reply := ssotReplayBAsk(t, b, "b"); !ran || ssotReplayBSteps(b) != 1 {
		t.Fatalf("the first request: ran=%v steps=%d %v", ran, ssotReplayBSteps(b), reply)
	}
	if ran, reply := ssotReplayBAsk(t, b, "b"); ran || reply["status"] != "pass" || ssotReplayBSteps(b) != 1 {
		t.Fatalf("the same request with the tool unchanged was not answered from what is stored: ran=%v steps=%d %v", ran, ssotReplayBSteps(b), reply)
	}
	ssotReplayBSetVersion(t, fake, "1.100.2") // the tool is updated between two requests
	if ran, reply := ssotReplayBAsk(t, b, "b"); !ran || ssotReplayBSteps(b) != 2 {
		t.Fatalf("the request after the tool was updated reused the old tool's result: ran=%v steps=%d %v", ran, ssotReplayBSteps(b), reply)
	}

	// A fingerprint that fails for one workspace (the one with no pinned toolchain file) blocks the request, though
	// it passes for the root's check and for the workspace that pins one.
	b.write("app/rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\n")
	b.write("other/a.txt", "2\n")
	b.writeConfig(map[string]any{
		"fingerprints": []string{stepCmd("needs", "rust-toolchain.toml")},
		"checks":       []map[string]any{{"id": "c1", "dir": "app", "cmd": stepCmd("pass"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{
			{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("step", b.ledger, "main-b", "a.txt", "0")}},
			{"id": "other", "dir": "other", "reads": []string{"other"}, "b": []string{stepCmd("step", b.ledger, "other-b", "a.txt", "0")}},
		},
	})
	b.commit("a fingerprint that fails in the second workspace's folder only")
	before := ssotReplayBSteps(b)
	code, reply := b.runJSON("b")
	if code == 0 || !strings.Contains(fmt.Sprint(reply["error"]), "fingerprint") || !strings.Contains(fmt.Sprint(reply["error"]), "other") || ssotReplayBSteps(b) != before {
		t.Fatalf("a fingerprint failing for the second workspace did not stop the request: %d %v (steps %d, was %d)", code, reply, ssotReplayBSteps(b), before)
	}
}

// L160: the machine's Cargo configuration was not in any key, so a new linker kept the old results.
func TestL160ALinkerChangedInTheMachinesCargoConfigurationVoidsAWarmResultButTheGatesOwnBlockDoesNot(t *testing.T) {
	b := newBox(t)
	ssotReplayBOneWorkspace(b, nil)
	b.commit("one workspace")
	b.startServices()
	config := filepath.Join(b.cargoHome, "config.toml")
	if ran, reply := ssotReplayBAsk(t, b, "b"); !ran || ssotReplayBSteps(b) != 1 {
		t.Fatalf("the first request: ran=%v %v", ran, reply)
	}
	if ran, reply := ssotReplayBAsk(t, b, "b"); ran || reply["status"] != "pass" {
		t.Fatalf("the warm repeat: ran=%v %v", ran, reply)
	}
	// What the gate itself writes into the file changes nothing that is compiled.
	own := "# simple-gate: begin (added by `gate standin block`)\n[build]\nrustc-wrapper = \"gate-rustc\"\n# simple-gate: end\n"
	if err := os.WriteFile(config, []byte(own), 0o644); err != nil {
		t.Fatal(err)
	}
	if ran, reply := ssotReplayBAsk(t, b, "b"); ran || reply["status"] != "pass" || ssotReplayBSteps(b) != 1 {
		t.Fatalf("the gate's own block in Cargo's configuration voided a warm result: ran=%v steps=%d %v", ran, ssotReplayBSteps(b), reply)
	}
	// The effective linker changes on an otherwise warm request.
	if err := os.WriteFile(config, []byte(own+"[target.x86_64-pc-windows-msvc]\nlinker = \"lld-link.exe\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ran, reply := ssotReplayBAsk(t, b, "b"); !ran || ssotReplayBSteps(b) != 2 {
		t.Fatalf("a new linker in the machine's Cargo configuration kept the old result: ran=%v steps=%d %v", ran, ssotReplayBSteps(b), reply)
	}
	if err := os.WriteFile(config, []byte(own+"[target.x86_64-pc-windows-msvc]\nlinker = \"link.exe\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ran, reply := ssotReplayBAsk(t, b, "b"); !ran || ssotReplayBSteps(b) != 3 {
		t.Fatalf("another linker kept the result of the one before: ran=%v steps=%d %v", ran, ssotReplayBSteps(b), reply)
	}
}

// L177: the admission estimate left out setup and queue time. One horizon of 60 minutes holds setup, queue and work.
func TestL177ARequestsSetupAndQueueTimeCountAgainstItsOneHorizon(t *testing.T) {
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "hold"))
	for _, id := range []string{"first", "second"} {
		b.write(id+"/a.txt", id+"\n")
	}
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "c1", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{
			{"id": "first", "dir": "first", "reads": []string{"first"}, "b": []string{stepCmd("hold", hold)}},
			{"id": "second", "dir": "second", "reads": []string{"second"}, "setup": []map[string]any{{"cmd": stepCmd("pass"), "reads": []string{"second"}}},
				"b": []string{stepCmd("step", b.ledger, "second-b", "a.txt", "0")}},
		}})
	b.commit("two workspaces, the second with a setup step")
	b.startServices()

	// Setup counted: nothing has run yet, so every step is estimated at its stage's longest on the machine: 2000 s
	// of setup and 1700 s of work are 3700 s of one horizon.
	b.timed("setup", 2000)
	b.timed("b", 1700)
	code, reply := b.runJSON("b", "--workspace", "second")
	if code == 0 || reply["status"] != "refused" || !strings.Contains(fmt.Sprint(reply["error"]), "over-60m: this request is estimated at 3700 s, behind 0 s of queued work") {
		t.Fatalf("setup time was left out of the estimate: %d %v", code, reply)
	}
	if left, _ := filepath.Glob(filepath.Join(b.home, "queue", "*.json")); len(left) != 0 {
		t.Fatalf("a refused request queued a job: %v", left)
	}

	// Queue counted: 2000 s of work is held, and another 2000 s behind it is 4000 s of one horizon.
	b.timed("setup", 1)
	b.timed("b", 2000)
	_, first := b.runJSON("b", "--workspace", "first")
	if first["status"] != "queued" {
		t.Fatalf("the first request: %v", first)
	}
	job := jobIDs(first)[0]
	laneState(t, b, "running", job)
	deadline := func() any {
		var rec map[string]any
		raw, _ := os.ReadFile(filepath.Join(b.home, "jobs", job, "job.json"))
		_ = json.Unmarshal(raw, &rec)
		return rec["deadline"]
	}
	was := deadline()
	if was == nil {
		t.Fatal("the job carries no deadline")
	}
	code, reply = b.runJSON("b", "--workspace", "second")
	if code == 0 || reply["status"] != "refused" || !strings.Contains(fmt.Sprint(reply["error"]), "behind 2000 s of queued work") {
		t.Fatalf("queued work was left out of the estimate: %d %v", code, reply)
	}
	// A reconnect to the request never gives it more time.
	if _, again := b.runJSON("b", "--workspace", "first"); again["status"] == "error" || deadline() != was {
		t.Fatalf("the same request asked again moved its deadline: %v -> %v (%v)", was, deadline(), again)
	}
	// Control: with the held job done and setup estimated at 1000 s, the same request fits and runs.
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := b.gate("wait", job, "--timeout", "60"); code != 0 {
		t.Fatalf("the held job: %d %s%s", code, out, errOut)
	}
	b.timed("setup", 1000)
	if ran, reply := ssotReplayBAskWorkspace(t, b, "second"); !ran {
		t.Fatalf("a request that fits one horizon was not run: %v", reply)
	}
}

func ssotReplayBAskWorkspace(t *testing.T, b *envBox, ws string) (bool, map[string]any) {
	t.Helper()
	_, reply := b.runJSON("b", "--workspace", ws)
	if reply["status"] == "queued" {
		if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
			t.Fatalf("the job: %d %v", code, results)
		}
		return true, reply
	}
	return false, reply
}

// L179: a queued result was read before its record existed: an accepted job ID answered "unknown". The ID is asked
// for the whole time from its acceptance (queued, running, in tests, done) and is never unknown.
func TestL179AnAcceptedJobIDIsNeverUnknownThroughEveryHandoff(t *testing.T) {
	b := newBox(t)
	hold := b.held(filepath.Join(b.tmp, "hold"))
	b.write("ws/src.txt", "x\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"},
			"b":     []string{stepCmd("step", b.ledger, "one-b", "src.txt", "0.05")},
			"tests": []string{stepCmd("hold", hold)}}},
	})
	b.commit("a workspace whose tests are held")
	b.startService("serve") // no broker yet: the job is accepted and waits in the queue
	_, reply := b.runJSON("b")
	if reply["status"] != "queued" {
		t.Fatalf("the request: %v", reply)
	}
	job := jobIDs(reply)[0]
	said := map[string]int{}
	ask := func() string {
		_, out, errOut := b.gate("status", job)
		text := strings.ToLower(out + errOut)
		if strings.Contains(text, "unknown") {
			t.Fatalf("an accepted job was unknown: %s%s", out, errOut)
		}
		for _, stage := range []string{"queued", "running", "testing"} {
			if strings.Contains(text, stage) {
				said[stage]++
			}
		}
		return text
	}
	for i := 0; i < 20; i++ { // in the queue, with nothing to take it yet
		ask()
	}
	b.startService("broker")
	waitFor(t, "the job's tests to be held", func() bool {
		ask() // asked at every step of the wait: queue to running to testing
		_, err := os.Stat(filepath.Join(b.home, "state", "testing", job+".json"))
		return err == nil
	})
	for i := 0; i < 20; i++ { // while its tests run outside the lane
		ask()
	}
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the job's result", func() bool { ask(); return jobResult(b, job) != nil })
	if text := ask(); !strings.Contains(text, "pass") {
		t.Fatalf("a finished job: %s", text)
	}
	if said["queued"] == 0 {
		t.Fatalf("the job was never seen queued: %v", said)
	}
}

func ssotReplayBWorkflow(jobs string) string {
	return "run-name: ci ${{ inputs.request_id }}\non:\n  workflow_dispatch:\n    inputs:\n      expected_sha:\n        required: true\n      expected_tree:\n        required: true\n      request_id:\n        required: true\njobs:\n" + jobs
}

// L191: the repositories assigned the workflow's deadline differently. The gate starts a workflow only if every
// job carries its own native timeout-minutes of at most 60, records the critical path those limits give, and adds
// no watcher of its own (no remote cancellation).
func TestL191AWorkflowIsStartedOnlyWithNativeJobLimitsAndItsCriticalPathIsRecordedWithNoSecondWatcher(t *testing.T) {
	b := newBox(t)
	_, ghLog := b.installMockGH()
	b.write("app/a.txt", "1\n")
	b.git("remote", "add", "origin", "https://github.com/example/app.git")
	config := map[string]any{
		"ci":         map[string]any{"workflow": "ci.yml"},
		"checks":     []map[string]any{{"id": "c1", "cmd": stepCmd("step", b.ledger, "c1", "app/a.txt", "0"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("step", b.ledger, "main-b", "a.txt", "0")}}},
	}
	withWorkflow := func(jobs, msg string) string {
		b.write(".github/workflows/ci.yml", ssotReplayBWorkflow(jobs))
		b.writeConfig(config)
		return b.commit(msg)
	}
	dispatches := func() (n int) {
		raw, _ := os.ReadFile(ghLog)
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.Contains(line, "/dispatches") {
				n++
			}
		}
		return n
	}
	for _, bad := range []struct{ jobs, name, why string }{
		{"  plan:\n    runs-on: ubuntu-latest\n    timeout-minutes: 4\n    steps: []\n  build:\n    needs: [plan]\n    runs-on: ubuntu-latest\n    steps: []\n", "a job with no native limit", "job build has no native timeout-minutes of 60 or less"},
		{"  build:\n    runs-on: ubuntu-latest\n    timeout-minutes: 61\n    steps: []\n", "a job over the 60 minutes", "job build has no native timeout-minutes of 60 or less"},
	} {
		withWorkflow(bad.jobs, bad.name)
		code, reply := b.ciJSON("ci")
		if code == 0 || !strings.Contains(fmt.Sprint(reply["error"]), bad.why) {
			t.Fatalf("%s: %d %v", bad.name, code, reply)
		}
		if ran := b.ledgerEvents(""); len(ran) != 0 || dispatches() != 0 {
			t.Fatalf("%s: work ran or CI was started: %v, %d dispatches", bad.name, ran, dispatches())
		}
	}
	withWorkflow("  plan:\n    runs-on: ubuntu-latest\n    timeout-minutes: 4\n    steps: []\n  build:\n    needs: [plan]\n    runs-on: ubuntu-latest\n    timeout-minutes: 20\n    steps: []\n  docs:\n    runs-on: ubuntu-latest\n    timeout-minutes: 30\n    steps: []\n", "native limits on every job")
	code, reply := b.ciJSON("ci")
	disp, _ := reply["dispatch"].(map[string]any)
	if code != 0 || reply["final"] != "dispatched" || disp["status"] != "dispatched" || disp["bound_minutes"] != 30.0 || dispatches() != 1 {
		t.Fatalf("a workflow with native limits: %d %v (dispatches %d)", code, reply, dispatches())
	}
	raw, _ := os.ReadFile(ghLog)
	if strings.Contains(strings.ToLower(string(raw)), "cancel") {
		t.Fatalf("the gate added a watcher of its own that cancels the run: %s", raw)
	}
}

// ssotReplayBRule says which rules of the app standard a repository's committed files break: the lines the real
// gate-standard program prints, in a repository that is a clean git repository of the given files.
func ssotReplayBRule(t *testing.T, bin string, files map[string][]byte) string {
	t.Helper()
	dir := t.TempDir()
	for rel, data := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.email", "e2e@orthic.local"}, {"config", "user.name", "E2E"}, {"config", "core.autocrlf", "false"}, {"config", "commit.gpgsign", "false"}, {"add", "-A"}, {"commit", "-q", "-m", "files"}} {
		c := exec.Command("git", args...)
		c.Dir = dir
		if raw, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, raw)
		}
	}
	c := exec.Command(bin, dir)
	c.Dir = dir
	out, _ := c.Output()
	return string(out)
}

// L183: the identity exception for a build script conflicted with the rule against build scripts that read the
// commit: exactly the reviewed bytes are accepted, and one byte more restores the refusal (also with the ledger
// edited to approve it).
func TestL183TheReviewedBuildScriptIsAcceptedByItsExactBytesAndOneByteMoreIsRefused(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "gate-standard"+exeExt)
	c := exec.Command("go", "build", "-buildvcs=false", "-trimpath", "-o", bin, "../standard")
	c.Env = append(os.Environ(), "GOPROXY=off", "GOTOOLCHAIN=local")
	if raw, err := c.CombinedOutput(); err != nil {
		t.Fatalf("build gate-standard: %v\n%s", err, raw)
	}
	const script = "crates/rightkit-context-runtime/build.rs"
	reviewedScript, err := os.ReadFile(filepath.Join("testdata", "ssot-replay-b", "rightkit-context-runtime-build.rs"))
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := os.ReadFile(filepath.Join("testdata", "ssot-replay-b", "rightkit-build-script-scope.json"))
	if err != nil {
		t.Fatal(err)
	}
	repo := func(build, scope []byte) map[string][]byte {
		return map[string][]byte{"gate.json": []byte(`{"checks":[{"id":"standard","standard":true}],"workspaces":[]}`), "package.json": []byte(`{"name":"rightkit-shared"}`), "ci/build-script-scope.json": scope, script: build}
	}
	b1 := func(out string) bool { return strings.Contains(out, "B1 "+script) }

	if out := ssotReplayBRule(t, bin, repo(reviewedScript, ledger)); b1(out) {
		t.Fatalf("the reviewed build script, with its record, was refused:\n%s", out)
	}
	edited := append(append([]byte{}, reviewedScript...), '\n') // one byte more
	if out := ssotReplayBRule(t, bin, repo(edited, ledger)); !b1(out) {
		t.Fatalf("a one-byte edit of the reviewed script was accepted:\n%s", out)
	}
	sum := sha256.Sum256(edited)
	selfApproved := strings.Replace(string(ledger), "b6818d60ab51c8fa3b96bd7edaaa0a3b0c4a59a04062cdb61a959f6de3494d71", hex.EncodeToString(sum[:]), 1)
	if out := ssotReplayBRule(t, bin, repo(edited, []byte(selfApproved))); !b1(out) {
		t.Fatalf("the edited script, approved by an edit of the ledger in the same commit, was accepted:\n%s", out)
	}
	if out := ssotReplayBRule(t, bin, repo(reviewedScript, []byte(`{"exceptions":[]}`))); !b1(out) {
		t.Fatalf("the reviewed script with no record was accepted:\n%s", out)
	}
}
