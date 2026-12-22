package e2e_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Covers L0, L79.
func TestSSOTNoVerbPromptsOrWaitsOnStdin(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	reader := either(runtime.GOOS == "windows", "sort", "cat") // ends only at the end of its input
	b.writeConfig(map[string]any{
		"checks": []map[string]any{
			{"id": "reads-input", "cmd": reader, "timeout_s": 30},
			{"id": "warns", "cmd": "echo warning: not signed 1>&2"}},
		"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src.txt"}, "b": []string{stepCmd("pass")}, "build": []string{reader}}},
	})
	b.commit("steps that read their input, and one that warns")
	in, out, err := os.Pipe() // a terminal nobody types into: never written, closed only when the test ends
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); _ = out.Close() })
	run := func(args ...string) (int, string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		c := exec.CommandContext(ctx, b.bin, args...)
		c.Dir, c.Env, c.Stdin, c.WaitDelay = b.repo, b.envList(), in, 10*time.Second
		said, _ := c.CombinedOutput()
		if ctx.Err() != nil {
			t.Fatalf("gate %v waited for an answer:\n%s", args, said) // L0 no verb waits
		}
		return c.ProcessState.ExitCode(), string(said)
	}
	if code, said := run("preflight", "--json"); code != 0 {
		t.Fatalf("a step was given the caller's input, or a warning needed approval: %d %s", code, said) // L79 warning passes
	}
	if code, said := run("build", "--workspace", "app", "--json"); code != 0 {
		t.Fatalf("a build step was given the caller's input: %d %s", code, said)
	}
	for _, args := range [][]string{{"version"}, {"help"}, {"doctor"}, {"stored"}, {"status", "--folder", "."}, {"wait", "no-such-run"},
		{"cancel", "no-such-run"}, {"standard"}, {"fetch"}, {"lock", "--offline"}, {"standin", "status"}, {"standin", "unblock"},
		{"remote"}, {"ci", "--workspace", "app"}} {
		run(args...)
	}
}

// Covers L8, L110.
func TestSSOTStoredAnswersForTheExactCommitOnly(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "one\n")
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src.txt"},
		"b": []string{stepCmd("pass")}, "build": []string{stepCmd("check", b.ledger, "built")}}}})
	old := b.commit("built")
	if code, doc := gateJSON(t, b, "build", "--workspace", "app", "--json"); code != 0 {
		t.Fatalf("gate build: %d %v", code, doc)
	}
	b.write("src.txt", "two\n")
	next := b.commit("never built")
	code, doc := gateJSON(t, b, "stored", "--to", "build")
	app := doc["workspaces"].(map[string]any)["app"].(map[string]any)
	if code == 0 || doc["commit"] != next || doc["build_status"] != "missing" || app["build_status"] != "missing" || doc["build_digest"] != "" {
		t.Fatalf("an older commit's result answered for this one: %d %v", code, doc) // L8 L110 exact commit
	}
	if code, doc = gateJSON(t, b, "stored", "--commit", old, "--to", "build"); code != 0 || doc["commit"] != old || doc["build_status"] != "pass" {
		t.Fatalf("the built commit: %d %v", code, doc)
	}
}

// Covers S7.4-2.
func TestSSOTADeclaredOutputThatWasNotMadeIsNotStored(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src.txt"},
		"b": []string{stepCmd("pass")}, "build": []map[string]any{{"cmd": stepCmd("pass"), "outputs": []string{"never-written.txt"}}}}}})
	b.commit("a step that says it saves a file and does not")
	if code, doc := gateJSON(t, b, "build", "--workspace", "app", "--json"); code == 0 || doc["status"] != "fail" {
		t.Fatalf("a build without its declared output passed: %d %v", code, doc) // S7.4-2 missing file fails
	}
	code, doc := gateJSON(t, b, "stored", "--to", "build")
	app := doc["workspaces"].(map[string]any)["app"].(map[string]any)
	if missing, _ := app["not_stored"].([]any); code == 0 || len(missing) != 1 || missing[0] != "build:1" {
		t.Fatalf("a file that was never written is reported as stored: %d %v", code, doc)
	}
}

// Covers L21, LR17B-1.
func TestSSOTAnEndedRunStatesItsInterval(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "slow", "cmd": stepCmd("sleep", "2")}}})
	b.commit("a check that takes two seconds")
	id := detached(t, b, "preflight")
	if code, out, errOut := b.gate("wait", id, "--timeout", "2400"); code != 0 {
		t.Fatalf("gate wait: %d %s %s", code, out, errOut)
	}
	doc := runStatusOf(t, b, id)
	at := func(key string) time.Time {
		t.Helper()
		text, _ := doc[key].(string)
		when, err := time.Parse(time.RFC3339, text)
		if err != nil {
			t.Fatalf("an ended run has no %s: %v", key, doc) // L21 LR17B-1 timestamps
		}
		return when
	}
	if took := at("finished_at").Sub(at("started_at")); took < time.Second {
		t.Fatalf("the interval of a run of two seconds is %s: %v", took, doc)
	}
}

// Covers L30, L89, L92, S7.4-3.
func TestSSOTEveryIndependentFailureIsReportedInOneRun(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	ws := func(id string) map[string]any {
		return map[string]any{"id": id, "dir": ".", "reads": []string{"src.txt"}, "b": []string{stepCmd("pass")}, "tests": []string{stepCmd("fail", "1")}}
	}
	spaces := []map[string]any{ws("alpha"), ws("beta")}
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "first", "cmd": stepCmd("fail", "1")}, {"id": "second", "cmd": stepCmd("fail", "1")}}, "workspaces": spaces})
	b.commit("two failing checks")
	code, doc := gateJSON(t, b, "preflight", "--json")
	if rows := checkRows(doc); code != 1 || rows["first"]["status"] != "fail" || rows["second"]["status"] != "fail" {
		t.Fatalf("not every failing check was reported: %d %v", code, doc) // L30 every check
	}
	b.writeConfig(map[string]any{"workspaces": spaces})
	sha := b.commit("two workspaces whose tests fail")
	if code, doc := gateJSON(t, b, "build", "--workspace", "alpha", "--workspace", "beta", "--json"); code != 1 {
		t.Fatalf("gate build: %d %v", code, doc)
	}
	record := readResult(t, stageDir(t, b, sha), "test")
	if counts := record["counts"].(map[string]any); counts["total"] != float64(2) || counts["fail"] != float64(2) {
		t.Fatalf("a run stopped at the first failure: %v", record) // L89 L92 every workspace
	}
	for _, row := range record["outcomes"].([]any) {
		log, _ := row.(map[string]any)["log"].(string)
		if raw, err := os.ReadFile(filepath.FromSlash(log)); err != nil || !strings.Contains(string(raw), "fail") {
			t.Fatalf("a failed test names no log of what ran: %v %v", row, err) // S7.4-3 failing log
		}
	}
}

// Covers L106, S12.4-6.
func TestSSOTOneCommitHasOneRecordOfEveryWorkspaceBuilt(t *testing.T) {
	b := newBox(t)
	b.write("src.txt", "x\n")
	ws := func(id, step string) map[string]any {
		return map[string]any{"id": id, "dir": ".", "reads": []string{"src.txt"}, "b": []string{stepCmd("pass")}, "build": []string{step}}
	}
	b.writeConfig(map[string]any{"workspaces": []map[string]any{ws("alpha", stepCmd("pass")), ws("beta", stepCmd("pass")), ws("broken", stepCmd("fail", "1"))}})
	sha := b.commit("two good workspaces and an unrelated broken one")
	build := func(id string, want int) map[string]any {
		t.Helper()
		if code, doc := gateJSON(t, b, "build", "--workspace", id, "--json"); code != want {
			t.Fatalf("gate build %s: %d %v", id, code, doc) // S12.4-6 unrelated failure does not block
		}
		return readResult(t, stageDir(t, b, sha), "build")
	}
	build("alpha", 0)
	record := build("beta", 0)
	if spaces := record["workspaces"].(map[string]any); spaces["alpha"] == nil || spaces["beta"] == nil || record["status"] != "pass" {
		t.Fatalf("the second build wrote over the first: %v", record) // L106 one record
	}
	build("broken", 1)
	if record = build("alpha", 0); record["status"] != "fail" || record["workspaces"].(map[string]any)["broken"] == nil {
		t.Fatalf("a later pass hid an earlier failure of this commit: %v", record)
	}
}

// Covers L199, S7.4-8.
func TestSSOTHelpAndAMistypedFlagStartNothing(t *testing.T) {
	b := newBox(t)
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "one", "cmd": stepCmd("check", b.ledger, "one")}}})
	b.commit("a repository")
	for _, verb := range []string{"preflight", "build", "ci", "remote", "wait", "status", "cancel", "stored", "standard", "fetch", "lock", "doctor", "standin", "version"} {
		if code, out, errOut := b.gate(verb, "--help"); code != 0 || !strings.Contains(out, "Exit codes:") {
			t.Errorf("gate %s --help is not the usage: %d %s %s", verb, code, out, errOut) // L199 help is help
		}
	}
	for _, verb := range []string{"preflight", "build", "stored", "lock"} {
		if code, out, errOut := b.gate(verb, "--mistyped"); code != 2 || !strings.Contains(out+errOut, "gate "+verb) {
			t.Errorf("gate %s with an unknown flag does not say how it is called: %d %s %s", verb, code, out, errOut) // S7.4-8 invocation explained
		}
	}
	if ran := b.ledgerEvents("check"); len(ran) != 0 || exists(filepath.Join(b.home, "results")) {
		t.Fatalf("help or a refused call ran a stage: %v", ran)
	}
}
