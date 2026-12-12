package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func toyConfig(b *envBox) map[string]any {
	ws := func(name string) map[string]any {
		return map[string]any{
			"id":    name,
			"dir":   name,
			"reads": []string{name, "shared"},
			"b":     []string{stepCmd("step", b.ledger, name+"-b", "src.txt")},
			"build": []string{stepCmd("step", b.ledger, name+"-build", "src.txt")},
			"package": []map[string]any{
				{"cmd": stepCmd("step", b.ledger, name+"-pack", "src.txt"), "outputs": []string{name + "-pack.out"}},
			},
		}
	}
	return map[string]any{
		"env": []string{"GATE_TEST_SLEEP"},
		"checks": []map[string]any{
			{"id": "ws1-clean", "cmd": stepCmd("check", b.ledger, "ws1-clean", "ws1/src.txt"), "reads": []string{"ws1"}},
			{"id": "ws2-clean", "cmd": stepCmd("check", b.ledger, "ws2-clean", "ws2/src.txt"), "reads": []string{"ws2"}},
			{"id": "docs", "cmd": stepCmd("check", b.ledger, "docs", "docs/readme.txt"), "reads": []string{"docs"}},
		},
		"workspaces": []any{ws("ws1"), ws("ws2")},
	}
}

func seedToyRepo(b *envBox) {
	b.write("ws1/src.txt", "ws1 ok\n")
	b.write("ws2/src.txt", "ws2 ok\n")
	b.write("shared/lib.txt", "shared ok\n")
	b.write("docs/readme.txt", "docs ok\n")
	b.writeConfig(toyConfig(b))
	b.commit("initial toy repo")
}

func TestCoreTheFiveInvariantsAndGateVersionStability(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)

	// 1. Failing Class A stops before any compile and reports every failing check.
	b.write("ws1/src.txt", "BAD ws1\n")
	b.write("ws2/src.txt", "BAD ws2\n")
	b.commit("two bad checks")
	b.startServices()

	code, reply := b.runJSON("build")
	if code == 0 || reply["status"] != "class-a-failed" {
		t.Fatalf("expected class-a-failed, got code=%d reply=%v", code, reply)
	}
	if jobs, _ := reply["jobs"].([]any); len(jobs) != 0 {
		t.Fatalf("failed Class A must queue zero jobs, got %v", jobs)
	}
	if len(b.ledgerEvents("step")) != 0 {
		t.Fatalf("failed Class A must run zero compile steps")
	}

	// Fix ws1 only: docs stays cached, ws1 passes, ws2 still fails.
	b.write("ws1/src.txt", "good ws1\n")
	b.commit("fix ws1")
	code, reply = b.runJSON("build")
	if code == 0 || reply["status"] != "class-a-failed" {
		t.Fatalf("expected class-a-failed with ws2 still bad, got %d %v", code, reply)
	}

	// Fix ws2: all Class A pass -> both workspaces build concurrently from one pool.
	b.write("ws2/src.txt", "good ws2\n")
	b.commit("fix ws2")
	code, reply = b.runJSON("build")
	if code != 0 || reply["status"] != "queued" {
		t.Fatalf("expected queued build, got %d %v", code, reply)
	}
	wcode, results := b.waitJobs(reply)
	if wcode != 0 || len(results) != 2 {
		t.Fatalf("expected 2 passing jobs, got code=%d results=%v", wcode, results)
	}
	for _, r := range results {
		if r["status"] != "pass" {
			t.Fatalf("workspace job did not pass: %v", r)
		}
		budget, _ := r["budget"].(map[string]any)
		if _, hasSamples := budget["samples"]; !hasSamples {
			t.Fatalf("expected host telemetry samples in budget: %v", budget)
		}
		// What the job added to the memory in use is kept for the workspace: the broker admits its next job on it.
		if found, _ := filepath.Glob(filepath.Join(b.home, "state", "memory", "*", r["workspace"].(string)+".json")); len(found) != 1 {
			t.Fatalf("the memory %s's job took was not kept: %v", r["workspace"], found)
		}
	}

	// 2. Identical repeat queues nothing and compiles nothing.
	code, reply = b.runJSON("build")
	if code != 0 || reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("identical repeat must queue nothing, got code=%d reply=%v", code, reply)
	}

	// 3. Uncommitted dirty working tree edits are NEVER read.
	b.write("ws1/src.txt", "BAD dirty uncommitted\n")
	code, reply = b.runJSON("build")
	if code != 0 || reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("uncommitted edit leaked into gate run: code=%d reply=%v", code, reply)
	}
	if uncomm, _ := reply["uncommitted"].(float64); uncomm == 0 {
		t.Fatalf("expected uncommitted count > 0, got %v", reply["uncommitted"])
	}
	b.git("checkout", "--", "ws1/src.txt")

	// 4. Commit touching undeclared file reruns nothing.
	b.write("notes/untracked-by-steps.md", "hello\n")
	b.commit("undeclared file edit")
	code, reply = b.runJSON("build")
	if code != 0 || reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("undeclared file commit must rerun nothing, got %d %v", code, reply)
	}

	// 5. Changing gate binary version invalidates NOTHING.
	b.stopServices()
	b.bin = gateAltBin
	b.startServices()
	code, reply = b.runJSON("build")
	if code != 0 || reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("gate version change invalidated cache: code=%d reply=%v", code, reply)
	}
}

func TestCorePerStepReadsAndTargetIntegrity(t *testing.T) {
	b := newBox(t)
	feLog := filepath.Join(b.tmp, "fe.log")
	rsLog := filepath.Join(b.tmp, "rs.log")
	b.write("frontend/App.tsx", "export const v = 1;\n")
	b.write("crates/app/main.rs", "fn main() {}\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"frontend", "crates"}}},
		"workspaces": []map[string]any{{
			"id":    "desktop",
			"dir":   ".",
			"reads": []string{"frontend", "crates"},
			"b": []map[string]any{
				{"cmd": stepCmd("step", feLog, "fe", "frontend/App.tsx", "0.01"), "reads": []string{"frontend"}},
			},
			"build": []map[string]any{
				{"cmd": stepCmd("step", rsLog, "rs", "crates/app/main.rs", "0.01"), "reads": []string{"crates"}},
			},
		}},
	})
	b.commit("init")
	b.startServices()

	// Cold run: both b:1 (frontend) and build:1 (rust) run.
	code, reply := b.runJSON("build")
	if code != 0 {
		t.Fatalf("cold failed: %v", reply)
	}
	wcode, res := b.waitJobs(reply)
	if wcode != 0 {
		t.Fatalf("cold wait failed: %v", res)
	}
	countLines := func(path string) int {
		raw, _ := os.ReadFile(path)
		s := strings.TrimSpace(string(raw))
		if s == "" {
			return 0
		}
		return len(strings.Split(s, "\n"))
	}
	if countLines(feLog) != 1 || countLines(rsLog) != 1 {
		t.Fatalf("expected 1 fe and 1 rs run, got fe=%d rs=%d", countLines(feLog), countLines(rsLog))
	}

	// Stray file & cargo-timings in target MUST NOT invalidate cache.
	target := res[0]["target"].(string)
	_ = os.WriteFile(filepath.Join(target, "stray.tmp"), []byte("x"), 0o644)
	_ = os.MkdirAll(filepath.Join(target, "cargo-timings"), 0o755)
	_ = os.WriteFile(filepath.Join(target, "cargo-timings", "cargo-timing.html"), []byte("<html/>"), 0o644)
	code, reply = b.runJSON("build")
	if code != 0 || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("stray target files invalidated cache: %v", reply)
	}

	// Frontend-only edit reruns ONLY frontend (b:1), NOT Rust (build:1).
	b.write("frontend/App.tsx", "export const v = 2;\n")
	b.commit("frontend edit")
	code, reply = b.runJSON("build")
	if code != 0 {
		t.Fatalf("fe edit failed: %v", reply)
	}
	wcode, res = b.waitJobs(reply)
	if wcode != 0 {
		t.Fatalf("fe wait failed: %v", res)
	}
	if countLines(feLog) != 2 || countLines(rsLog) != 1 {
		t.Fatalf("frontend edit must not rerun rust: fe=%d rs=%d", countLines(feLog), countLines(rsLog))
	}

	// Mutating build:1's product on disk with SAME SIZE/MTIME/MODE invalidates ONLY build:1 (G3 SHA-256).
	rsOut := filepath.Join(target, "rs.out")
	st, err := os.Stat(rsOut)
	if err != nil {
		t.Fatalf("missing rs.out: %v", err)
	}
	orig, _ := os.ReadFile(rsOut)
	mut := make([]byte, len(orig))
	copy(mut, orig)
	mut[0] ^= 0x01
	_ = os.WriteFile(rsOut, mut, st.Mode())
	_ = os.Chtimes(rsOut, st.ModTime(), st.ModTime())

	code, reply = b.runJSON("build")
	if code != 0 || len(reply["jobs"].([]any)) != 1 {
		t.Fatalf("mutated same-size product was reused instead of rebuilt: %v", reply)
	}
	wcode, res = b.waitJobs(reply)
	if wcode != 0 {
		t.Fatalf("rebuild after mutation failed: %v", res)
	}
	if countLines(feLog) != 2 || countLines(rsLog) != 2 {
		t.Fatalf("expected only build:1 to rerun on rs.out mutation: fe=%d rs=%d", countLines(feLog), countLines(rsLog))
	}
}

func TestCoreClassAEditIsolationAndEnvScrubbing(t *testing.T) {
	b := newBox(t)
	envOut := filepath.Join(b.tmp, "env.txt")
	b.write("app/a.txt", "clean\n")
	b.writeConfig(map[string]any{
		"env": []string{"KEEP_VAR"},
		"checks": []map[string]any{
			{"id": "clean-check", "cmd": stepCmd("pass"), "reads": []string{"app"}},
			{"id": "dirty-check", "cmd": stepCmd("edit", "app/a.txt", "mutated\n"), "reads": []string{"app"}},
		},
		"workspaces": []map[string]any{{
			"id": "main", "dir": "app", "reads": []string{"app"},
			"b": []string{stepCmd("env", envOut, "KEEP_VAR", "VITE_API_URL", "CARGO_PROFILE_RELEASE_OPT_LEVEL", "RUSTFLAGS")},
		}},
	})
	b.commit("dirty check")
	b.startServices()

	// Class A check that edits a tracked file fails and never mutates developer repo.
	code, reply := b.runJSON("check")
	if code == 0 || reply["status"] != "class-a-failed" {
		t.Fatalf("expected class-a-failed on tracked file edit, got %d %v", code, reply)
	}
	devText, _ := os.ReadFile(filepath.Join(b.repo, "app", "a.txt"))
	if string(devText) != "clean\n" {
		t.Fatalf("developer repo was modified by Class A check: %q", devText)
	}

	// Replace with clean check and verify env allowlist scrubbing (B1).
	b.writeConfig(map[string]any{
		"env": []string{"KEEP_VAR"},
		"checks": []map[string]any{
			{"id": "clean-check", "cmd": stepCmd("pass"), "reads": []string{"app"}},
		},
		"workspaces": []map[string]any{{
			"id": "main", "dir": "app", "reads": []string{"app"},
			"b": []string{stepCmd("env", envOut, "KEEP_VAR", "VITE_API_URL", "CARGO_PROFILE_RELEASE_OPT_LEVEL", "RUSTFLAGS")},
		}},
	})
	b.commit("clean check")
	b.stopServices()
	b.env["KEEP_VAR"] = "ok"
	b.env["VITE_API_URL"] = "https://leaked.example"
	b.env["CARGO_PROFILE_RELEASE_OPT_LEVEL"] = "0"
	b.env["RUSTFLAGS"] = "--cfg leaked"
	b.startServices()

	code, reply = b.runJSON("b")
	if code != 0 {
		t.Fatalf("expected pass/queued: %v", reply)
	}
	wcode, res := b.waitJobs(reply)
	if wcode != 0 {
		t.Fatalf("wait failed: %v", res)
	}
	gotEnv, _ := os.ReadFile(envOut)
	if string(gotEnv) != "ok:::" {
		t.Fatalf("undeclared env vars leaked into step: got %q, want %q", string(gotEnv), "ok:::")
	}
}

func TestCoreTestsOutsideBrokerCancelAndTrim(t *testing.T) {
	b := newBox(t)
	b.write("ws1/src.txt", "ok\n")
	b.write("ws2/src.txt", "ok\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"ws1", "ws2"}}},
		"workspaces": []map[string]any{
			{
				"id": "ws1", "dir": "ws1", "reads": []string{"ws1"},
				"b":     []string{stepCmd("step", b.ledger, "ws1-b", "src.txt", "0.05")},
				"tests": []string{stepCmd("step", b.ledger, "ws1-test", "src.txt", "8.0")},
			},
			{
				"id": "ws2", "dir": "ws2", "reads": []string{"ws2"},
				"b": []string{stepCmd("step", b.ledger, "ws2-b", "src.txt", "0.05")},
			},
		},
	})
	b.commit("tests outside broker")
	b.startServices()

	// G11: ws2 builds and finishes while ws1 is executing its slow tests (without compile lease).
	c1, r1 := b.runJSON("b", "--workspace", "ws1")
	if c1 != 0 {
		t.Fatalf("ws1 failed: %v", r1)
	}
	// Wait until ws1 enters testing state.
	ws1Job := r1["jobs"].([]any)[0].(map[string]any)["job"].(string)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(b.home, "state", "testing", ws1Job+".json")); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	c2, r2 := b.runJSON("b", "--workspace", "ws2")
	if c2 != 0 {
		t.Fatalf("ws2 failed: %v", r2)
	}
	w2, _ := b.waitJobs(r2)
	w1, _ := b.waitJobs(r1)
	if w1 != 0 || w2 != 0 {
		t.Fatalf("expected both jobs to pass: w1=%d w2=%d", w1, w2)
	}
	tests := b.ledgerEvents("test")
	steps := b.ledgerEvents("step")
	var ws1Test, ws2B map[string]any
	for _, e := range tests {
		if e["label"] == "ws1-test" {
			ws1Test = e
		}
	}
	for _, e := range steps {
		if e["label"] == "ws2-b" {
			ws2B = e
		}
	}
	if ws1Test == nil || ws2B == nil {
		t.Fatalf("missing ledger events: tests=%v steps=%v", tests, steps)
	}
	if ws1Test["lease"] != "" || ws1Test["lane"] != "test" {
		t.Fatalf("tests must run without compile lease in test lane: %v", ws1Test)
	}
	if ws2B["end"].(float64) >= ws1Test["end"].(float64) {
		logText, _ := os.ReadFile(filepath.Join(b.home, "logs", "broker.log"))
		t.Fatalf("ws2 build did not finish while ws1 tests were running: ws2.end=%v ws1Test.end=%v\nbroker: %s\nr2: %v", ws2B["end"], ws1Test["end"], logText, r2)
	}

	// Cancel a running job by name, then verify gate trim works when idle.
	b.write("ws1/src.txt", "slow2\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"ws1"}}},
		"workspaces": []map[string]any{{
			"id": "ws1", "dir": "ws1", "reads": []string{"ws1"},
			"b": []string{stepCmd("step", b.ledger, "ws1-slow", "src.txt", "15.0")},
		}},
	})
	b.commit("slow job for cancel")
	c3, r3 := b.runJSON("b")
	if c3 != 0 {
		t.Fatalf("slow job failed to queue: %v", r3)
	}
	slowJob := r3["jobs"].([]any)[0].(map[string]any)["job"].(string)
	time.Sleep(400 * time.Millisecond)

	// Trim must refuse while a job is running.
	tcode, _, _ := b.gate("trim", "--days", "1")
	if tcode == 0 {
		t.Fatal("gate trim succeeded while a job was running")
	}

	ccode, cout, cerr := b.gate("cancel", slowJob)
	if ccode != 0 {
		t.Fatalf("gate cancel failed (%d): %s %s", ccode, cout, cerr)
	}
	w3, res3 := b.waitJobs(r3)
	if w3 == 0 || res3[0]["status"] != "cancelled" {
		t.Fatalf("expected cancelled job, got w3=%d res=%v", w3, res3)
	}

	// Now idle: gate trim succeeds.
	tcode, tout, terr := b.gate("trim", "--days", "14")
	if tcode != 0 {
		t.Fatalf("gate trim failed when idle (%d): %s %s", tcode, tout, terr)
	}
}

func TestCoreNativeBlueprintCrossPlatformWitness(t *testing.T) {
	// Runs natively on Windows, macOS, and Linux (no POSIX shell script skip!).
	b := newBox(t)
	bpDir := filepath.Join(b.tmp, "bp-bin")
	_ = os.MkdirAll(bpDir, 0o755)
	membraneBin := filepath.Join(bpDir, "membrane"+exeExt)
	rawExe, err := os.ReadFile(testStepBin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(membraneBin, rawExe, 0o755); err != nil {
		t.Fatal(err)
	}
	bpStatus := filepath.Join(bpDir, "bp-status.json")
	bpFindings := filepath.Join(bpDir, "bp-findings.json")
	b.write("app/a.txt", "hello\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"app"}}},
		"blueprint": map[string]any{
			"argv":       []string{membraneBin, "blueprint"},
			"tool_files": []string{membraneBin},
			"extensions": []string{".txt"},
		},
		"workspaces": []map[string]any{{
			"id": "main", "dir": "app", "reads": []string{"app"},
			"b": []string{stepCmd("pass")},
		}},
	})
	sha := b.commit("blueprint commit")
	b.startServices()

	makeStatus := func(state string, fresh bool, head string) []byte {
		raw, _ := json.Marshal(map[string]any{
			"Schema": "membrane.blueprint.v1", "Operation": "status",
			"State": state, "Fresh": fresh, "Complete": true,
			"GenerationID": "gen-1", "SourceHash": "src-1", "RepoRoot": "__ROOT__",
			"TruncationReasonCount": 0, "TruncationReasonsOmitted": 0,
			"SourceObservation": map[string]any{"Head": head, "Dirty": false},
			"FreshnessReceipt": map[string]any{
				"Schema": "BlueprintFreshnessReceiptV1", "Freshness": state,
				"GenerationID": "gen-1", "ObservationMode": "live_observation", "LiveSourceObserved": true,
				"Current":    map[string]any{"Available": true, "Dirty": false, "vcs_revision": head},
				"Generation": map[string]any{"indexed_revision": head},
			},
		})
		return raw
	}
	makeFindings := func(findings []any) []byte {
		raw, _ := json.Marshal(map[string]any{
			"Schema": "membrane.blueprint.v1", "Kind": "findings.get",
			"Freshness": "current", "GenerationID": "gen-1", "Root": "__ROOT__",
			"Coverage":             map[string]any{"FilesParsed": 1, "FilesScanned": 1, "OmissionCount": 0},
			"Findings":             findings,
			"Omissions":            []any{},
			"PerFileContentHashes": map[string]string{"app/a.txt": "h1"},
		})
		return raw
	}

	// 1. Stale Blueprint answer MUST be refused before any compile.
	_ = os.WriteFile(bpStatus, makeStatus("stale", false, sha), 0o644)
	_ = os.WriteFile(bpFindings, makeFindings([]any{}), 0o644)
	code, reply := b.runJSON("b")
	if code == 0 || reply["status"] != "class-a-failed" {
		t.Fatalf("stale blueprint must fail Class A, got %d %v", code, reply)
	}

	// 2. Wrong commit head MUST be refused.
	_ = os.WriteFile(bpStatus, makeStatus("fresh", true, "0000000000000000000000000000000000000000"), 0o644)
	code, reply = b.runJSON("b")
	if code == 0 || reply["status"] != "class-a-failed" {
		t.Fatalf("wrong-head blueprint must fail Class A, got %d %v", code, reply)
	}

	// 3. Blueprint finding MUST fail Class A.
	_ = os.WriteFile(bpStatus, makeStatus("fresh", true, sha), 0o644)
	_ = os.WriteFile(bpFindings, makeFindings([]any{map[string]any{"id": "F1"}}), 0o644)
	code, reply = b.runJSON("b")
	if code == 0 || reply["status"] != "class-a-failed" {
		t.Fatalf("blueprint finding must fail Class A, got %d %v", code, reply)
	}

	// 4. Fresh Blueprint matching commit with zero findings passes and caches.
	_ = os.WriteFile(bpFindings, makeFindings([]any{}), 0o644)
	code, reply = b.runJSON("b")
	if code != 0 || reply["status"] != "queued" {
		t.Fatalf("fresh blueprint should pass, got %d %v", code, reply)
	}
	wcode, res := b.waitJobs(reply)
	if wcode != 0 {
		t.Fatalf("job after fresh blueprint failed: %v", res)
	}
}

// The Dell review, 1.6: a job does not start, and seeds nothing, when the gate's disk is under the floor. It ends
// refused at once and says how much is free and what to do; nothing of the workspace is built or copied.
func TestCoreAJobIsRefusedWhenTheGatesDiskIsUnderTheFloor(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	b.env["GATE_DISK_FLOOR_MB"] = "1e12" // more than any disk has
	b.startServices()
	code, reply := b.runJSON("build")
	if code != 0 || reply["status"] != "queued" {
		t.Fatalf("expected queued build, got %d %v", code, reply)
	}
	_, results := b.waitJobs(reply)
	for _, r := range results {
		if reason, _ := r["reason"].(string); r["status"] != "refused" || !strings.Contains(reason, "under the floor") {
			t.Fatalf("a job started with the disk under the floor: %v", r)
		}
	}
	if len(results) == 0 || len(b.ledgerEvents("step")) != 0 {
		t.Fatalf("steps ran with the disk under the floor: %d results, %d steps", len(results), len(b.ledgerEvents("step")))
	}
	if built, _ := filepath.Glob(filepath.Join(b.home, "builds", "*", "out", "*", "release")); len(built) != 0 {
		t.Fatalf("a build folder was made: %v", built)
	}
}

// Tests hold no place and run beside other jobs' compiles (G11). Their threads are held to the budget, not to every
// core, so a test run does not take the share the gate leaves the machine (D41; the audit of 11 December, R1). A
// step list that names its own number keeps it.
func TestCoreTestsRunOnTheBudgetsThreadsNotEveryCore(t *testing.T) {
	for _, own := range []string{"", "3"} {
		b := newBox(t)
		out := filepath.Join(b.tmp, "threads.txt")
		b.write("app/a.txt", "one\n")
		cfg := map[string]any{
			"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"app"}}},
			"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"},
				"b": []string{stepCmd("pass")}, "tests": []string{stepCmd("env", out, "RUST_TEST_THREADS", "GATE_JOBS")}}},
		}
		if own != "" {
			cfg["env"] = []string{"RUST_TEST_THREADS"}
			b.env["RUST_TEST_THREADS"] = own
		}
		b.writeConfig(cfg)
		b.commit("tests that say their threads")
		b.startServices()
		_, reply := b.runJSON("b")
		if code, res := b.waitJobs(reply); code != 0 {
			t.Fatalf("the job failed: %v", res)
		}
		got, _ := os.ReadFile(out)
		threads, jobs, _ := strings.Cut(string(got), ":")
		want := jobs
		if own != "" {
			want = own
		}
		if threads != want || jobs == "" {
			t.Fatalf("the tests ran on %q threads; the budget is %q, the step list asked %q", threads, jobs, own)
		}
	}
}
