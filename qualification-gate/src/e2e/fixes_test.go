package e2e_test

import (
	"bytes"
	"encoding/json"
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
		for _, name := range []string{"RUSTFLAGS", "MAKEFLAGS", "RUSTC_WRAPPER", "GIT_DIR", "GATE_TEST_KEEP"} {
			if v := got[where][name]; v != nil {
				t.Fatalf("the %s step was given the caller's %s: %v", where, name, v)
			}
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
	shared := filepath.Join(b.home, "cargo-build", "release", "build", "kept", "0123", "unit")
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
	for _, pattern := range []string{"jobs/*", "cache/*/*", "artifacts/*", "builds/*/ws/*", "builds/*/target/*/.gate-last-built.json"} {
		paths, _ := filepath.Glob(filepath.Join(b.home, filepath.FromSlash(pattern)))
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
