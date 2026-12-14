package e2e_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// From acceptance/test_fixes.py (Fixes), ported 11 December 2026: what the Go gate changed from simple-gate
// 0.4.0, one test per fix.

func perFileRepo(b *envBox) {
	b.write("policy/mode", "ok\n")
	b.write("src/a.txt", "one\n")
	b.write("src/b.txt", "two\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "lint", "cmd": stepCmd("lint", b.ledger), "reads": []string{"src", "policy"}, "files": []string{"*.txt"}}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "src", "reads": []string{"src"}, "b": []string{stepCmd("step", b.ledger, "ws-b", "a.txt")}}},
	})
	b.commit("first")
}

// classA is the app's own checks and their counts. The machine's standard check (mandate §6) is in every reply,
// run first by admission and answered from that run in Class A; a test of it reads the reply itself.
func classA(reply map[string]any) (checks []map[string]any, counts map[string]any) {
	ca, _ := reply["class_a"].(map[string]any)
	counts = map[string]any{}
	if all, ok := ca["counts"].(map[string]any); ok {
		for k, v := range all {
			counts[k] = v
		}
	}
	for _, c := range ca["checks"].([]any) {
		if c.(map[string]any)["id"] == "standard" {
			for _, k := range []string{"total", c.(map[string]any)["status"].(string)} {
				if n, ok := counts[k].(float64); ok {
					counts[k] = n - 1
				}
			}
			continue
		}
		checks = append(checks, c.(map[string]any))
	}
	return checks, counts
}

func TestFixesAChangedPolicyFileIsNotAnsweredWithAStalePass(t *testing.T) {
	// 0.4.0 answered the second run "cached pass": the per-file record left out every file the check reads
	// other than the matched ones.
	b := newBox(t)
	perFileRepo(b)
	b.startService("serve")
	if code, reply := b.runJSON("check"); code != 0 || reply["status"] != "pass" {
		t.Fatalf("the first check: %d %v", code, reply)
	}
	b.write("policy/mode", "strict\n")
	b.commit("the policy now fails every file; no source changed")
	code, reply := b.runJSON("check")
	checks, counts := classA(reply)
	if code != 1 || reply["status"] != "class-a-failed" || checks[0]["files"] != "2 of 2" || counts["cached"].(float64) != 0 {
		t.Fatalf("a changed policy file was answered from the old pass: %d %v", code, reply)
	}
	b.write("policy/mode", "ok\n")
	b.commit("back to the first policy")
	_, reply = b.runJSON("check")
	if _, counts = classA(reply); reply["status"] != "pass" || counts["ran"].(float64) != 0 {
		t.Fatalf("the first policy again: %v", reply)
	}
}

func TestFixesAQueuedJobIsNotRefusedBecauseAnotherCommitWasChecked(t *testing.T) {
	// 0.4.0 kept only the latest commit's files in the per-file record, so the job queued for the first commit
	// was refused at the broker's door with class-a-not-passed.
	b := newBox(t)
	perFileRepo(b)
	b.startService("serve")
	_, first := b.runJSON("b")
	if first["status"] != "queued" {
		t.Fatalf("the first request: %v", first)
	}
	b.write("src/a.txt", "one, edited\n")
	b.commit("a second commit, checked while the first job waits")
	if _, reply := b.runJSON("check"); reply["status"] != "pass" {
		t.Fatalf("the second commit's check: %v", reply)
	}
	b.startService("broker")
	if code, results := b.waitJobs(first); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the job queued for the first commit: %d %v", code, results)
	}
}

func TestFixesStepsDoNotInheritCompilerSettingsUnlessDeclared(t *testing.T) {
	names := []string{"RUSTFLAGS", "RUSTC_WRAPPER", "MAKEFLAGS", "CARGO_TARGET_DIR", "GIT_DIR", "GATE_TEST_KEEP"}
	b := newBox(t)
	cfg := map[string]any{
		"checks":     []map[string]any{{"id": "env-a", "cmd": stepCmd(append([]string{"envdump", b.ledger, "check"}, names...)...)}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "b": []string{stepCmd(append([]string{"envdump", b.ledger, "build"}, names...)...)}}},
	}
	b.writeConfig(cfg)
	b.commit("first")
	for k, v := range map[string]string{"RUSTFLAGS": "--cfg from_the_shell", "MAKEFLAGS": "-j99", "RUSTC_WRAPPER": "/nowhere/some-wrapper",
		"GIT_DIR": "/nowhere/.git", "CARGO_TARGET_DIR": "/nowhere/target", "GATE_TEST_KEEP": "kept"} {
		b.env[k] = v
	}
	b.startServices()
	seen := func() map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, e := range b.ledgerEvents("env") {
			out[e["where"].(string)] = e["env"].(map[string]any)
		}
		return out
	}
	build := func(why string) {
		t.Helper()
		_, reply := b.runJSON("b")
		if code, results := b.waitJobs(reply); reply["status"] != "queued" || code != 0 {
			t.Fatalf("%s: %v %v", why, reply, results)
		}
	}
	build("the first build")
	got := seen()
	for _, where := range []string{"check", "build"} {
		// Nothing of the caller's shell reaches a step unless the step list names it.
		for _, name := range []string{"RUSTFLAGS", "MAKEFLAGS", "GIT_DIR", "GATE_TEST_KEEP"} {
			if v := got[where][name]; v != nil {
				t.Fatalf("the %s step was given the caller's %s: %v", where, name, v)
			}
		}
		// The gate puts its own compiler guard there (it installs the guards in every home before any step runs); the caller's wrapper never.
		if v := got[where]["RUSTC_WRAPPER"]; v != filepath.Join(b.home, "bin", "gate-rustc"+exeExt) {
			t.Fatalf("the %s step was given the caller's RUSTC_WRAPPER, not the gate's guard: %v", where, v)
		}
	}
	if got["check"]["CARGO_TARGET_DIR"] != nil {
		t.Fatalf("a check was given a target folder: %v", got["check"])
	}
	if target, _ := got["build"]["CARGO_TARGET_DIR"].(string); !strings.HasPrefix(target, b.home) {
		t.Fatalf("the build's target folder is not the gate's: %v", got["build"])
	}
	// the owner declares RUSTFLAGS: it is passed on, and it is in the keys
	cfg["env"] = []string{"RUSTFLAGS", "GATE_TEST_KEEP"}
	b.writeConfig(cfg)
	delete(b.env, "GIT_DIR") // this test's own git, not the gate's, must find the repository
	b.commit("declare RUSTFLAGS")
	b.env["GIT_DIR"] = "/nowhere/.git"
	_ = os.WriteFile(b.ledger, nil, 0o644)
	build("the build with RUSTFLAGS declared")
	got = seen()
	if got["build"]["RUSTFLAGS"] != "--cfg from_the_shell" || got["build"]["GATE_TEST_KEEP"] != "kept" || got["build"]["MAKEFLAGS"] != nil {
		t.Fatalf("what the build was given once the list declares it: %v", got["build"])
	}
}

func agedAMonth(t *testing.T, paths ...string) {
	t.Helper()
	old := time.Now().Add(-30 * 24 * time.Hour)
	for _, path := range paths {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

func TestFixesTrimRemovesOnlyWhatIsOldAndNeverWhileAJobWaits(t *testing.T) {
	// RR-8, DECISIONS.md G5.
	b, target := builtToy(t)
	var job string
	found, _ := filepath.Glob(filepath.Join(b.home, "jobs", "*", "result.json"))
	for _, path := range found {
		var res map[string]any
		raw, _ := os.ReadFile(path)
		if json.Unmarshal(raw, &res) == nil && res["workspace"] == "ws1" {
			job = filepath.Dir(path)
		}
	}
	if code, out, errOut := b.gate("trim"); code != 0 || !exists(job) || !exists(target) {
		t.Fatalf("gate trim of a home built a moment ago: %d %s%s", code, out, errOut)
	}
	for _, root := range []string{"jobs", "builds", "cache", "verdicts", "artifacts"} {
		_ = filepath.Walk(filepath.Join(b.home, root), func(path string, _ os.FileInfo, err error) error {
			if err == nil && path != filepath.Join(b.home, root) {
				agedAMonth(t, path)
			}
			return nil
		})
	}
	shared := filepath.Join(b.buildDir(), "release", "build", "kept", "0123", "unit")
	_ = os.MkdirAll(filepath.Dir(shared), 0o755)
	_ = os.WriteFile(shared, []byte("x"), 0o644)
	agedAMonth(t, shared)
	b.stopServices() // so no broker takes the job that waits below
	waiting := filepath.Join(b.home, "queue", "someone.json")
	_ = os.WriteFile(waiting, []byte("{}"), 0o644)
	if code, out, errOut := b.gate("trim"); code != 1 || !strings.Contains(out+errOut, "a job is queued") || !exists(job) {
		t.Fatalf("gate trim while a job waits: %d %s%s", code, out, errOut)
	}
	_ = os.Remove(waiting)
	if code, out, errOut := b.gate("trim", "--days", "14"); code != 0 {
		t.Fatalf("gate trim of an idle home: %d %s%s", code, out, errOut)
	}
	copies, _ := filepath.Glob(filepath.Join(b.home, "builds", "*", "src"))
	if exists(job) || exists(target) || len(copies) != 0 {
		t.Fatalf("gate trim left what was a month old: job %v, target %v, copies %v", exists(job), exists(target), copies)
	}
	if !exists(shared) {
		t.Fatal("gate trim took a unit of the machine's build folder by its age (RR-02)")
	}
	_ = filepath.Walk(filepath.Join(b.home, "verdicts"), func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			t.Fatalf("gate trim left a verdict: %s", path)
		}
		return nil
	})
	// what was removed is made again when asked for
	b.startServices()
	_, reply := b.runJSON("build")
	if code, results := b.waitJobs(reply); reply["status"] != "queued" || code != 0 {
		t.Fatalf("the build after the trim: %v %v", reply, results)
	}
	if got, _ := os.ReadFile(filepath.Join(target, "ws1-build.out")); string(got) != "ws1 ok\n" {
		t.Fatalf("the product after the trim: %q", got)
	}
}

func TestFixesTrimKeepsWhatIsAnsweredFromToday(t *testing.T) {
	// Trim goes by the last use, not the last write: a workspace answered from what is stored every day is in
	// use, however long ago it was built.
	b := newBox(t)
	seedToyRepo(b)
	b.startServices()
	_, reply := b.runJSON("package")
	if code, results := b.waitJobs(reply); reply["status"] != "queued" || code != 0 {
		t.Fatalf("the first package: %v %v", reply, results)
	}
	// everything trim goes by is a month old; the products themselves are as they were left
	for _, pattern := range []string{"jobs/*", "cache/*/*", "artifacts/*", "builds/*", "builds/*/src", "builds/*/out/*/.gate-last-built.json"} {
		paths, _ := filepath.Glob(filepath.Join(b.home, filepath.FromSlash(pattern)))
		if strings.HasPrefix(pattern, "builds/") && len(paths) == 0 {
			t.Fatalf("no current workspace paths matched %s", pattern)
		}
		agedAMonth(t, paths...)
	}
	stored := func(why string) {
		t.Helper()
		if _, reply := b.runJSON("package"); reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 {
			t.Fatalf("%s: %v", why, reply)
		}
	}
	stored("asked for today, before the trim") // asked for today, answered from what is stored
	if code, out, errOut := b.gate("trim"); code != 0 {
		t.Fatalf("gate trim: %d %s%s", code, out, errOut)
	}
	_ = os.WriteFile(b.ledger, nil, 0o644)
	stored("after the trim")
	if ran := b.ledgerEvents(""); len(ran) != 0 { // no check and no step ran again
		t.Fatalf("after the trim something ran again: %v", ran)
	}
	packs, _ := filepath.Glob(filepath.Join(b.home, "builds", "*", "out", "ws1", "ws1-pack.out"))
	if len(packs) != 1 {
		t.Fatalf("the package's product after the trim: %v", packs)
	}
	if got, _ := os.ReadFile(packs[0]); string(got) != "ws1 ok\n" {
		t.Fatalf("the package's product after the trim: %q", got)
	}
	// Seed 11: only the private outputs go cold next. Losing the checkout here
	// would give unchanged sources new timestamps and force a full rebuild.
	markers, err := filepath.Glob(filepath.Join(b.home, "builds", "*", "out", "*", ".gate-last-built.json"))
	if err != nil || len(markers) == 0 {
		t.Fatalf("missing workspace markers: %v %v", markers, err)
	}
	agedAMonth(t, markers...)
	if code, out, errOut := b.gate("trim"); code != 0 {
		t.Fatalf("trim of idle outputs: %d %s%s", code, out, errOut)
	}
	for _, marker := range markers {
		target := filepath.Dir(marker)
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Fatalf("trim left idle outputs at %s: %v", target, err)
		}
		repo := filepath.Dir(filepath.Dir(target))
		for _, part := range []string{"src", "index"} {
			if !exists(filepath.Join(repo, part)) {
				t.Fatalf("trim discarded a recently used checkout: %s", part)
			}
		}
	}
}

func TestFixesACheckThatEditsATrackedFileFailsAndNoCheckIsRunTwice(t *testing.T) {
	// G2: each check runs once in a request. When files were edited, every check of that run fails and stores
	// no pass; none is run again to find which check did it.
	b := newBox(t)
	seedToyRepo(b)
	runs := filepath.Join(b.tmp, "runs.txt")
	cfg := toyConfig(b)
	cfg["checks"] = append(cfg["checks"].([]map[string]any),
		map[string]any{"id": "fixer", "reads": []string{"ws1"}, "cmd": stepCmd("edit", "ws1/src.txt", "rewritten by a check")},
		map[string]any{"id": "counted", "reads": []string{"docs"}, "cmd": stepCmd("append", runs, "ran")})
	b.writeConfig(cfg)
	b.commit("add a check that rewrites a tracked file")
	b.startServices()
	code, reply := b.runJSON("build")
	if code != 1 || reply["status"] != "class-a-failed" {
		t.Fatalf("a check edited a tracked file: %d %v", code, reply)
	}
	if got, _ := os.ReadFile(runs); string(got) != "ran\n" { // once, not again to name the editor
		t.Fatalf("the counted check ran: %q", got)
	}
	checks, _ := classA(reply)
	byID := map[string]map[string]any{}
	for _, c := range checks {
		byID[c["id"].(string)] = c
	}
	for _, id := range []string{"fixer", "counted", "ws1-clean", "ws2-clean", "docs"} {
		if byID[id]["status"] != "fail" || fmt.Sprint(byID[id]["edited"]) != "[ws1/src.txt]" {
			t.Fatalf("check %s after the edit: %v", id, byID[id])
		}
	}
	if tail, _ := byID["fixer"]["tail"].(string); !strings.Contains(tail, "must leave tracked files") {
		t.Fatalf("the fixer's log does not say why: %q", tail)
	}
	if len(reply["jobs"].([]any)) != 0 || len(b.ledgerEvents("step")) != 0 {
		t.Fatalf("a job was queued or a step ran: %v %v", reply["jobs"], b.ledgerEvents("step"))
	}
	// the copy was put back, and the developer's repository never touched
	copies, _ := filepath.Glob(filepath.Join(b.home, "builds", "*", "check-src", "ws1", "src.txt"))
	for _, path := range append(copies, filepath.Join(b.repo, "ws1", "src.txt")) {
		if got, _ := os.ReadFile(path); string(got) != "ws1 ok\n" {
			t.Fatalf("%s is not as committed: %q", path, got)
		}
	}
	if len(copies) != 1 || b.git("status", "--porcelain") != "" {
		t.Fatalf("the copy: %v; the repository: %q", copies, b.git("status", "--porcelain"))
	}
	// no pass was stored for any of them, so all run and fail again
	_, reply = b.runJSON("check")
	if _, counts := classA(reply); reply["status"] != "class-a-failed" || counts["cached"].(float64) != 0 {
		t.Fatalf("the same request again: %v", reply)
	}
	if got, _ := os.ReadFile(runs); string(got) != "ran\nran\n" {
		t.Fatalf("the counted check ran: %q", got)
	}
	if _, out, errOut := b.gate("run"); !strings.Contains(out+errOut, "changed tracked files") {
		t.Fatalf("the plain answer does not say what happened: %s%s", out, errOut)
	}
}

func TestFixesASingleCheckThatEditsATrackedFileFails(t *testing.T) {
	b := newBox(t)
	b.write("a.txt", "as committed\n")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "fixer", "cmd": stepCmd("edit", "a.txt", "rewritten by a check")}}})
	b.commit("first")
	b.startService("serve")
	code, reply := b.runJSON("check")
	checks, _ := classA(reply)
	if code != 1 || reply["status"] != "class-a-failed" || fmt.Sprint(checks[0]["edited"]) != "[a.txt]" {
		t.Fatalf("a single check edited a tracked file: %d %v", code, reply)
	}
}

func TestFixesTheStandInRefusesWhateverIsNotAQuestion(t *testing.T) {
	// 0.4.0's stand-in refused only a command line naming a crate, so a bare compile of one file went through.
	// Now anything that is not a question about the compiler needs a lease.
	b := newBox(t)
	if code, out, errOut := b.gate("standin", "install"); code != 0 {
		t.Fatalf("gate standin install: %d %s%s", code, out, errOut)
	}
	wrapper := filepath.Join(b.home, "bin", "gate-rustc"+exeExt)
	run := func(lease string, args ...string) (int, string, string) {
		c := exec.Command(wrapper, args...)
		c.Env = append(b.envList(), "GATE_LEASE="+lease)
		if lease == "" {
			c.Env = b.envList()
		}
		var out, errOut bytes.Buffer
		c.Stdout, c.Stderr = &out, &errOut
		_ = c.Run()
		return c.ProcessState.ExitCode(), out.String(), errOut.String()
	}
	compile := []string{testStepBin, "say", "compiled", "main.rs"}
	code, out, errOut := run("", compile...)
	if code != 1 || !strings.Contains(errOut, "only allowed inside the gate") || strings.Contains(out, "compiled") {
		t.Fatalf("a bare compile with no lease: %d %s%s", code, out, errOut)
	}
	if log, _ := os.ReadFile(filepath.Join(b.home, "logs", "refused.log")); strings.Count(string(log), "\n") != 1 {
		t.Fatalf("the refusal log: %q", log)
	}
	if code, _, errOut = run("", testStepBin, "--version"); code != 0 {
		t.Fatalf("a question about the compiler was refused: %d %s", code, errOut)
	}
	if code, _, _ = run(strings.Repeat("ab", 16), compile...); code != 1 {
		t.Fatalf("a made-up lease was taken: %d", code)
	}
	lease := strings.Repeat("cd", 16)
	leaseFile := filepath.Join(b.home, "leases", lease)
	_ = os.MkdirAll(filepath.Dir(leaseFile), 0o755)
	// a lease file written by hand is not a lease (RR-3, 6 December 2026)
	_ = os.WriteFile(leaseFile, []byte("a job\n"), 0o644)
	if code, out, _ = run(lease, compile...); code != 1 || strings.Contains(out, "compiled") {
		t.Fatalf("a lease file written by hand was taken: %d %s", code, out)
	}
	// Ask the broker for a real step lease. Its process identity, folders and
	// lifetime must match the command the stand-in actually sees.
	b.write("app/main.rs", "fn main() {}")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "app", "dir": "app", "reads": []string{"app"},
			"b": []string{q(wrapper) + " " + stepCmd("check", b.ledger, "leased", "main.rs")}}},
	})
	b.commit("exercise the stand-in inside a leased step")
	b.startServices()
	code, reply := b.runJSON("b")
	if code != 0 || reply["status"] != "queued" {
		t.Fatalf("lease admission: %d %v", code, reply)
	}
	code, results := b.waitJobs(reply)
	events := b.ledgerEvents("check")
	if code != 0 || len(results) != 1 || len(events) != 1 || events[0]["name"] != "leased" {
		t.Fatalf("a compile inside a leased step: %d %v %v", code, results, events)
	}
}
