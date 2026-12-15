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
	"testing"
)

// The owner's 14 December 2026 request: an end-to-end test for every recorded failure. This file holds the
// preflight rows L138, L154, L161, L175, L180 and L192 (batch preflight-b): each recreates the triggering state on
// the real gate program, shows the work happening in a good arm, and asserts the specific refusal in the defect arm.

// ssotPreflightBPinRealStandard builds the machine's real standard check (the program the floor pins in production,
// the gate's own `standard` package) and pins it as this box's floor. A test of the controlled floor (b.pinFloor)
// cannot see a rule of the standard.
func ssotPreflightBPinRealStandard(b *envBox) string {
	b.t.Helper()
	program := filepath.Join(b.tmp, "gate-standard"+exeExt)
	c := exec.Command("go", "build", "-buildvcs=false", "-trimpath", "-o", program, "../standard")
	c.Env = append(os.Environ(), "GOPROXY=off", "GOTOOLCHAIN=local", "GOFLAGS=-buildvcs=false")
	if out, err := c.CombinedOutput(); err != nil {
		b.t.Fatalf("build gate-standard: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(program)
	if err != nil {
		b.t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	pin, _ := json.Marshal(map[string]any{"cmd": []string{program}, "sha256": []string{hex.EncodeToString(sum[:])}})
	if err := os.WriteFile(filepath.Join(b.home, "floor.json"), pin, 0o644); err != nil {
		b.t.Fatal(err)
	}
	return program
}

// ssotPreflightBStandardCheck is the standard's own verdict on the committed app: its exit code and what it prints.
func ssotPreflightBStandardCheck(b *envBox, program string) (int, string) {
	b.t.Helper()
	c := exec.Command(program)
	c.Dir = b.repo
	out, _ := c.CombinedOutput()
	return c.ProcessState.ExitCode(), strings.TrimSpace(string(out))
}

// ssotPreflightBSetupApp is a small generated app: a Class A check and one Node workspace whose frontend is
// prepared by a setup step. setup is that step as the test wants it written; the rest meets the standard.
func ssotPreflightBSetupApp(b *envBox, setup any) {
	b.t.Helper()
	b.write("lock.txt", "v1\n")
	b.write("web/src.txt", "one\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "web-clean", "cmd": stepCmd("check", b.ledger, "web-clean", "web/src.txt"), "reads": []string{"web"}}},
		"workspaces": []map[string]any{{
			"id": "web", "dir": "web", "kind": "node", "reads": []string{"web", "lock.txt"},
			"setup": []any{setup},
			"build": []string{stepCmd("step", b.ledger, "web-build", "src.txt")},
		}},
	})
}

// L138: Pulse and CodeRight wrote setup steps with no declared inputs or outputs, and nothing said so until work
// had been done on them. The standard, pinned as the machine's floor, names the missing declaration (reads or
// outputs) before anything the app supplies runs.
func TestL138ASetupStepWithNoDeclaredReadsOrOutputsIsNamedBeforeAnyWork(t *testing.T) {
	b := newBox(t)
	program := ssotPreflightBPinRealStandard(b)
	declared := map[string]any{"cmd": stepCmd("setup", b.ledger, "deps", "lock.txt"), "reads": []string{"lock.txt"}, "outputs": []string{"deps-installed.txt"}}
	ssotPreflightBSetupApp(b, declared)
	b.commit("a setup step that declares what it reads and makes")

	// Good arm: the standard itself says the app is met, and the request runs its Class A check.
	if code, said := ssotPreflightBStandardCheck(b, program); code != 0 || said != "app standard: met" {
		t.Fatalf("the standard on an app whose setup declares reads and outputs: %d %q", code, said)
	}
	code, reply := b.ciJSON("check")
	if code != 0 || reply["final"] != "pass" || checksRun(b) != "[web-clean]" {
		t.Fatalf("the declared setup step: %d %v; checks run %s", code, reply, checksRun(b))
	}

	// Defect arm 1: the setup step makes something and does not say so (no 'outputs').
	noOutputs := map[string]any{"cmd": stepCmd("setup", b.ledger, "deps", "lock.txt"), "reads": []string{"lock.txt"}}
	ssotPreflightBSetupApp(b, noOutputs)
	b.write("web/src.txt", "two\n")
	b.commit("a setup step with no outputs")
	ran := len(b.ledgerEvents(""))
	if code, said := ssotPreflightBStandardCheck(b, program); code != 1 || !strings.Contains(said, "S2 workspace web: setup step") || !strings.Contains(said, "declares no 'outputs'") {
		t.Fatalf("the standard on a setup step with no outputs: %d %q", code, said)
	}
	code, reply = b.ciJSON("check")
	if code == 0 || reply["status"] != "refused" || !strings.Contains(fmt.Sprint(reply["error"]), "not-admitted") || len(b.ledgerEvents("")) != ran {
		t.Fatalf("a request for a setup step with no outputs: %d %v; ran %d more events", code, reply, len(b.ledgerEvents(""))-ran)
	}
	if code, out, errOut := b.gate("ci", b.repo, "--to", "check"); code == 0 || !strings.Contains(out, "refused: not-admitted:") || !strings.Contains(out, "declares no 'outputs'") || len(b.ledgerEvents("")) != ran {
		t.Fatalf("the plain answer for a setup step with no outputs: %d\n%s%s", code, out, errOut)
	}

	// Defect arm 2: the setup step reads what it does not say (no 'reads'). The engine reads that as the whole
	// repository, so only the standard can name it, and it does, before anything runs.
	noReads := map[string]any{"cmd": stepCmd("setup", b.ledger, "deps", "lock.txt"), "outputs": []string{"deps-installed.txt"}}
	ssotPreflightBSetupApp(b, noReads)
	b.write("web/src.txt", "three\n")
	b.commit("a setup step with no reads")
	if code, said := ssotPreflightBStandardCheck(b, program); code != 1 || !strings.Contains(said, "S2 workspace web: setup step") || !strings.Contains(said, "declares no 'reads' of its own") {
		t.Fatalf("the standard on a setup step with no reads: %d %q", code, said)
	}
	code, reply = b.ciJSON("check")
	if code == 0 || reply["status"] != "refused" || !strings.Contains(fmt.Sprint(reply["error"]), "not-admitted") || len(b.ledgerEvents("")) != ran {
		t.Fatalf("a request for a setup step with no reads: %d %v", code, reply)
	}
	if code, out, errOut := b.gate("ci", b.repo, "--to", "check"); code == 0 || !strings.Contains(out, "refused: not-admitted:") || !strings.Contains(out, "declares no 'reads' of its own") || len(b.ledgerEvents("")) != ran {
		t.Fatalf("the plain answer for a setup step with no reads: %d\n%s%s", code, out, errOut)
	}

	// Defect arm 3: a bare command string for a setup step declares neither.
	ssotPreflightBSetupApp(b, stepCmd("setup", b.ledger, "deps", "lock.txt"))
	b.write("web/src.txt", "four\n")
	b.commit("a setup step written as a bare command")
	if code, said := ssotPreflightBStandardCheck(b, program); code != 1 || !strings.Contains(said, "declares no 'reads' of its own") || !strings.Contains(said, "declares no 'outputs'") {
		t.Fatalf("the standard on a bare setup command: %d %q", code, said)
	}
	code, reply = b.ciJSON("check")
	if code == 0 || reply["status"] != "refused" || !strings.Contains(fmt.Sprint(reply["error"]), "not-admitted") || len(b.ledgerEvents("")) != ran {
		t.Fatalf("a request for a bare setup command: %d %v", code, reply)
	}
}

// L154: the standard sweep found 5, 19 and 1 findings in three apps only after their step lists had been written,
// one at a time. The pinned standard now runs on the generated step list before anything the app supplies, and one
// refusal names every drifted field.
func TestL154ThePinnedStandardSweepsTheGeneratedListOnceAndNamesEachDriftBeforeAppCode(t *testing.T) {
	b := newBox(t)
	program := ssotPreflightBPinRealStandard(b)
	app := func(checkReads, wsReads []string, setup map[string]any) {
		b.write("lock.txt", "v1\n")
		b.write("web/src.txt", "one\n")
		b.writeConfig(map[string]any{
			"checks": []map[string]any{{"id": "web-clean", "cmd": stepCmd("check", b.ledger, "web-clean", "web/src.txt"), "reads": checkReads}},
			"workspaces": []map[string]any{{
				"id": "web", "dir": "web", "kind": "node", "reads": wsReads,
				"setup": []any{setup},
				"build": []string{stepCmd("step", b.ledger, "web-build", "src.txt")},
			}},
		})
	}
	declared := map[string]any{"cmd": stepCmd("setup", b.ledger, "deps", "lock.txt"), "reads": []string{"lock.txt"}, "outputs": []string{"deps-installed.txt"}}
	app([]string{"web"}, []string{"web", "lock.txt"}, declared)
	b.commit("the list as the generator writes it")
	if code, said := ssotPreflightBStandardCheck(b, program); code != 0 || said != "app standard: met" {
		t.Fatalf("the standard on the generated list: %d %q", code, said)
	}
	code, reply := b.ciJSON("check")
	if code != 0 || reply["final"] != "pass" || checksRun(b) != "[web-clean]" {
		t.Fatalf("the generated list: %d %v; checks run %s", code, reply, checksRun(b))
	}

	// Three fields drift at once: a check that reads the whole repository, a workspace that does, and a setup step
	// that says nothing of what it makes.
	drifted := map[string]any{"cmd": stepCmd("setup", b.ledger, "deps", "lock.txt"), "reads": []string{"lock.txt"}}
	app([]string{"."}, []string{"."}, drifted)
	b.write("web/src.txt", "two\n")
	b.commit("a list with three drifted fields")
	ran := len(b.ledgerEvents(""))
	want := []string{
		"S1 check web-clean: 'reads' must name what it reads, and not the whole repository",
		"S1 workspace web: 'reads' must name what it reads, and not the whole repository",
		"declares no 'outputs'",
	}
	code, said := ssotPreflightBStandardCheck(b, program)
	if code != 1 || !strings.Contains(said, "app standard: 3 rule(s) broken") {
		t.Fatalf("the standard's one sweep of the drifted list: %d %q", code, said)
	}
	for _, line := range want {
		if !strings.Contains(said, line) {
			t.Fatalf("the sweep does not name %q:\n%s", line, said)
		}
	}
	code, reply = b.ciJSON("check")
	tail := fmt.Sprint(reply["admission"])
	if code == 0 || reply["status"] != "refused" || !strings.Contains(fmt.Sprint(reply["error"]), "not-admitted") || len(b.ledgerEvents("")) != ran {
		t.Fatalf("the drifted list: %d %v; ran %d more events", code, reply, len(b.ledgerEvents(""))-ran)
	}
	for _, line := range want {
		if !strings.Contains(tail, line) {
			t.Fatalf("the refusal does not carry %q (one sweep, every field):\n%s", line, tail)
		}
	}

	// Through the services the answer is the same: nothing of the app's runs, and the refusal names the standard.
	b.startServices()
	code, out, errOut := b.gate("run", "--to", "check")
	if code == 0 || !strings.Contains(out, "refused: not-admitted:") || !strings.Contains(out, "FAIL standard") || !strings.Contains(out, want[0]) || strings.Contains(out, "Class A:") || len(b.ledgerEvents("")) != ran {
		t.Fatalf("plain run of the drifted list: %d\n%s%s", code, out, errOut)
	}
}

// ssotPreflightBCIApp is an app with a Class A check and one workspace, both of which log when they run, naming
// the workflow ci.yml, and with a GitHub origin (CI starts only where that is verifiable).
func ssotPreflightBCIApp(b *envBox) {
	b.t.Helper()
	b.write("app/a.txt", "1\n")
	b.writeConfig(map[string]any{
		"ci":     map[string]any{"workflow": "ci.yml"},
		"checks": []map[string]any{{"id": "c1", "cmd": stepCmd("check", b.ledger, "c1", "app/a.txt"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"},
			"b":     []string{stepCmd("step", b.ledger, "main-b", "a.txt")},
			"build": []string{stepCmd("step", b.ledger, "main-build", "a.txt")}}},
	})
}

// ssotPreflightBDispatches is the REST dispatches the mock gh was asked for.
func ssotPreflightBDispatches(ghLog string) (n int) {
	raw, _ := os.ReadFile(ghLog)
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, "/dispatches") {
			n++
		}
	}
	return n
}

// L161: a workflow the gate could not start was found only after the local compile. Whichever way the selected
// public workflow is unavailable, both CI routes (ci and ci-only), by both entries (the one-shot `gate ci` and the
// resident `gate run`), refuse before anything is compiled or dispatched, and say what the workflow lacks.
func TestL161AWorkflowTheGateCannotStartIsRefusedByBothCIRoutesBeforeAnyWork(t *testing.T) {
	b := newBox(t)
	_, ghLog := b.installMockGH()
	ssotPreflightBCIApp(b)
	b.git("remote", "add", "origin", "https://github.com/example/app.git")
	good := b.commit("a workflow the gate can start")

	// Good arm: the startable workflow lets ci-only through to exactly one dispatch of this commit.
	code, reply := b.ciJSON("ci-only")
	if code != 0 || reply["final"] != "dispatched" || reply["to"] != "ci-only" || ssotPreflightBDispatches(ghLog) != 1 || checksRun(b) != "[c1]" || stepLabels(b) != "[]" {
		t.Fatalf("ci-only with a startable workflow: %d %v; dispatches %d; checks %s; steps %s", code, reply, ssotPreflightBDispatches(ghLog), checksRun(b), stepLabels(b))
	}
	if disp, _ := reply["dispatch"].(map[string]any); disp["commit"] != good {
		t.Fatalf("the dispatch is not of the admitted commit %s: %v", good, reply["dispatch"])
	}
	ran, sent := len(b.ledgerEvents("")), ssotPreflightBDispatches(ghLog)

	workflow := func(onBlock string) string {
		return "run-name: ci ${{ inputs.request_id }}\n" + onBlock + "jobs:\n  run:\n    runs-on: ubuntu-latest\n    timeout-minutes: 5\n    steps: []\n"
	}
	inputs := "      expected_sha:\n        required: true\n      expected_tree:\n        required: true\n      request_id:\n        required: true\n"
	for n, unstartable := range []struct{ what, workflow, said string }{
		{"a workflow that is not in the commit", "", "is not in this commit"},
		{"a workflow with no workflow_dispatch trigger", workflow("on:\n  push:\n"), "needs one workflow_dispatch trigger with an inputs mapping"},
		{"a workflow that takes no expected_tree", workflow("on:\n  workflow_dispatch:\n    inputs:\n      expected_sha:\n        required: true\n      request_id:\n        required: true\n"), "lacks the input expected_tree"},
		{"a workflow whose run-name does not carry the request", strings.Replace(workflow("on:\n  workflow_dispatch:\n    inputs:\n"+inputs), "run-name: ci ${{ inputs.request_id }}", "run-name: ci", 1), "its run-name does not carry ${{ inputs.request_id }}"},
	} {
		if unstartable.workflow == "" {
			b.git("rm", "-q", ".github/workflows/ci.yml")
		} else {
			b.write(".github/workflows/ci.yml", unstartable.workflow)
		}
		b.write("app/a.txt", fmt.Sprintf("change %d\n", n))
		b.commit(unstartable.what)
		for _, route := range []string{"ci", "ci-only"} {
			code, out, errOut := b.gate("ci", b.repo, "--to", route)
			if code == 0 || !strings.Contains(out, unstartable.said) {
				t.Fatalf("%s, gate ci --to %s: %d\n%s%s", unstartable.what, route, code, out, errOut)
			}
			b.startServices()
			code, reply := b.runJSON(route)
			b.stopServices()
			if code == 0 || reply["status"] != "refused" || !strings.Contains(fmt.Sprint(reply["error"]), unstartable.said) {
				t.Fatalf("%s, gate run --to %s: %d %v", unstartable.what, route, code, reply)
			}
			if len(b.ledgerEvents("")) != ran || ssotPreflightBDispatches(ghLog) != sent {
				t.Fatalf("%s, --to %s: work was done or dispatched before the refusal: %v; dispatches %d", unstartable.what, route, b.ledgerEvents(""), ssotPreflightBDispatches(ghLog))
			}
		}
	}
}

// ssotPreflightBCargoApp is a real two-crate Cargo workspace whose one workspace entry runs b as the test says.
func ssotPreflightBCargoApp(b *envBox, buildStep string) {
	b.t.Helper()
	makeCargoWorkspace(b)
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("check", b.ledger, "ok", "core/src/lib.rs"), "reads": []string{"core", "app", "Cargo.toml", "Cargo.lock"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": ".", "reads": []string{"core", "app", "Cargo.toml", "Cargo.lock"}, "b": []string{buildStep}}},
	})
}

// L175: a chained command escaped the Cargo command policy: the first command was release and --locked, the second
// cleaned the machine's shared build folder, chose its own target folder or built the dev profile. Every command a
// step's line runs, wrapped or not, is held to the rule, and the refusal comes before anything is scheduled.
func TestL175EveryCommandOfAChainedOrWrappedCargoStepIsHeldToThePolicy(t *testing.T) {
	b := newBox(t)
	b.env["RUSTUP_AUTO_INSTALL"] = "0"
	good := "cargo check --workspace --locked --release && cargo check --workspace --locked --release"
	ssotPreflightBCargoApp(b, good)
	b.commit("a chained step that keeps to the rule")

	// Good arm: both chained compiles really run, through the gate, to a pass.
	code, reply := b.ciJSON("b")
	if code != 0 || reply["final"] != "pass" {
		t.Fatalf("a chained step that keeps to the rule: %d %v", code, reply)
	}
	ran := len(b.ledgerEvents(""))

	for n, refused := range []struct{ cmd, said string }{
		{"cargo check --workspace --locked --release && cargo clean", "a step must not clean: Cargo's build folder is the machine's"},
		{"cargo check --workspace --locked --release; cargo clean -p core_lib", "a step must not clean"},
		{"cargo check --workspace --locked --release\ncargo clean", "a step must not clean"},
		{"env cargo clean", "a step must not clean"},
		{"cmd /c cargo clean", "a step must not clean"},
		{"sh -c \"cargo check --workspace --locked --release; cargo clean\"", "a step must not clean"},
		{"cargo check --workspace --locked --release || cargo check --workspace --locked", "only the release profile is built: add --release"},
		{"cargo check --workspace --locked --release | cargo check --workspace --locked --profile dev", "only the release profile is built"},
		{"cargo check --workspace --locked --release && cargo check --workspace --locked --release --target-dir elsewhere", "a step must not set its own target folder, job count or Cargo config (--target-dir)"},
		{"cargo check --workspace --locked --release && CARGO_TARGET_DIR=elsewhere cargo check --workspace --locked --release", "a step must not set its own target folder, profile or toolchain (CARGO_TARGET_DIR)"},
		{"cargo check --workspace --locked --release && cargo +nightly check --workspace --locked --release", "a step must not pick its own toolchain"},
	} {
		ssotPreflightBCargoApp(b, refused.cmd)
		b.write("core/src/lib.rs", fmt.Sprintf("pub fn two() -> u32 {\n    %d\n}\n", 2+n))
		b.commit(fmt.Sprintf("a step that runs %q", refused.cmd))
		code, reply := b.ciJSON("b")
		if code != 2 || reply["status"] != "bad-config" || !strings.Contains(fmt.Sprint(reply["problems"]), refused.said) {
			t.Fatalf("the step %q: %d %v", refused.cmd, code, reply)
		}
		if len(b.ledgerEvents("")) != ran {
			t.Fatalf("the step %q: work ran before the refusal: %v", refused.cmd, b.ledgerEvents(""))
		}
	}
}

// L180: a package test assumed every declared check carried an inline command, so the standard's declaration
// (which has none, because the gate gives its command) was read as malformed. The valid pinned declaration is
// accepted; an ordinary check that lacks its command is refused on its own, and a standard declaration that
// brings a command is refused on its own.
func TestL180AStandardDeclarationNeedsNoCommandAndAnOrdinaryCheckStillDoes(t *testing.T) {
	b := newBox(t)
	b.write("app/a.txt", "1\n")
	ordinary := map[string]any{"id": "c1", "cmd": stepCmd("check", b.ledger, "c1", "app/a.txt"), "reads": []string{"app"}}
	list := func(checks ...any) {
		b.write("app/a.txt", fmt.Sprintf("%d\n", len(b.ledgerEvents(""))+len(checks)))
		b.writeConfig(map[string]any{"_no_standard": true, "checks": checks,
			"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("step", b.ledger, "main-b", "a.txt")}}}})
	}
	declaration := map[string]any{"id": "standard", "standard": true}

	// Good arm: the declaration without a command is accepted; the floor runs and the ordinary check runs.
	list(declaration, ordinary)
	b.commit("the standard declaration and an ordinary check")
	code, reply := b.ciJSON("check")
	if code != 0 || reply["final"] != "pass" || checksRun(b) != "[c1]" {
		t.Fatalf("a valid pinned standard declaration: %d %v; checks run %s", code, reply, checksRun(b))
	}
	if rows, _ := reply["class_a"].(map[string]any)["checks"].([]any); len(rows) != 2 || rows[0].(map[string]any)["id"] != "standard" || rows[0].(map[string]any)["status"] == "fail" {
		t.Fatalf("the standard declaration did not run as the floor: %v", rows)
	}
	ran := len(b.ledgerEvents(""))

	for _, bad := range []struct {
		what   string
		checks []any
		said   string
		not    string
	}{
		{"an ordinary check with no command", []any{declaration, map[string]any{"id": "c2", "reads": []string{"app"}}}, "checks[1] needs an 'id' and a 'cmd'", "the standard check is"},
		{"an ordinary check whose command is not text", []any{declaration, map[string]any{"id": "c2", "cmd": 7, "reads": []string{"app"}}}, "checks[1] needs an 'id' and a 'cmd'", "the standard check is"},
		{"a standard declaration with a command of its own", []any{map[string]any{"id": "standard", "standard": true, "cmd": "true"}, ordinary}, "checks[0]: the standard check is {\"id\": ..., \"standard\": true}, with no 'cmd'", "needs an 'id' and a 'cmd'"},
		{"a standard declaration that is not true", []any{map[string]any{"id": "standard", "standard": "yes"}, ordinary}, "checks[0]: the standard check is {\"id\": ..., \"standard\": true}", "needs an 'id' and a 'cmd'"},
	} {
		list(bad.checks...)
		b.commit(bad.what)
		code, reply := b.ciJSON("check")
		problems := fmt.Sprint(reply["problems"])
		if code != 2 || reply["status"] != "bad-config" || !strings.Contains(problems, bad.said) || strings.Contains(problems, bad.not) || len(b.ledgerEvents("")) != ran {
			t.Fatalf("%s: %d %v", bad.what, code, reply)
		}
	}
}

// L192: a missing unzip surfaced in native CI, in the middle of a package, after the work before it. The program a
// package step's chain extracts with is looked up before anything runs: with the extractor on the machine the
// package builds, and with it removed the request names it and runs nothing.
func TestL192AnExtractorMissingFromAPackageStepIsNamedBeforeAnythingRuns(t *testing.T) {
	b := newBox(t)
	tools := filepath.Join(b.tmp, "extractor-bin")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	extractor := filepath.Join(tools, "gate-ssot-unzip"+exeExt)
	raw, err := os.ReadFile(testStepBin)
	if err != nil || os.WriteFile(extractor, raw, 0o755) != nil {
		t.Fatal("could not put the extractor on the machine")
	}
	b.env["PATH"] = tools + string(os.PathListSeparator) + b.env["PATH"]
	b.write("app/a.txt", "1\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "c1", "cmd": stepCmd("check", b.ledger, "c1", "app/a.txt"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"},
			"b":       []string{stepCmd("step", b.ledger, "main-b", "a.txt")},
			"package": []string{stepCmd("step", b.ledger, "main-pack", "a.txt") + " && gate-ssot-unzip pass"}}},
	})
	b.commit("a package step that extracts after it packs")
	b.startServices()
	defer b.stopServices()

	// Good arm: the extractor is there, so the package runs to the end.
	code, reply := b.runJSON("package")
	if code != 0 || reply["status"] != "queued" {
		t.Fatalf("a package with its extractor on the machine: %d %v", code, reply)
	}
	if wcode, results := b.waitJobs(reply); wcode != 0 || results[0]["status"] != "pass" || !strings.Contains(stepLabels(b), "main-pack") {
		t.Fatalf("the package: %d %v; steps %s", wcode, results, stepLabels(b))
	}

	// Defect arm: the extractor is removed from the machine and the next commit is asked to package.
	if err := os.Remove(extractor); err != nil {
		t.Fatal(err)
	}
	b.write("app/a.txt", "2\n")
	b.commit("the next commit")
	ran := len(b.ledgerEvents("step"))
	code, reply = b.runJSON("package")
	b.stopServices()
	if code == 0 || reply["status"] != "error" || !strings.Contains(fmt.Sprint(reply["error"]), "nothing ran: programs the steps need are not on this machine: gate-ssot-unzip") || len(b.ledgerEvents("step")) != ran {
		t.Fatalf("a package whose extractor is gone: %d %v; ran %d more step events", code, reply, len(b.ledgerEvents("step"))-ran)
	}
	if code, out, errOut := b.gate("ci", b.repo, "--to", "package"); code == 0 || !strings.Contains(out, "gate-ssot-unzip") || len(b.ledgerEvents("step")) != ran {
		t.Fatalf("plain gate ci --to package: %d\n%s%s", code, out, errOut)
	}
	if code, out, _ := b.gate("doctor", b.repo); code == 0 || !strings.Contains(out, "missing: gate-ssot-unzip") {
		t.Fatalf("gate doctor with the extractor gone: %d\n%s", code, out)
	}
	// A request that does not reach the package step is not held up by it.
	b.startServices()
	if _, reply := b.runJSON("b"); reply["status"] == "error" {
		t.Fatalf("a request that stops before the package step was refused: %v", reply)
	}
}

// L200: stale workspace locks passed checks that used metadata without resolving dependencies. A member added
// without refreshing the lock turns the lock check red, offline and without rewriting the lock; refreshing the lock
// turns it green again.
func TestL200AMemberAddedWithoutRefreshingTheLockIsARedPreflightUntilTheLockIsRefreshed(t *testing.T) {
	b := newBox(t)
	program := ssotPreflightBPinRealStandard(b)
	_ = program
	b.env["RUSTUP_AUTO_INSTALL"] = "0"
	b.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"clippy\", \"rustfmt\"]\n")
	b.write("Cargo.toml", "[workspace]\nmembers = [\"core\"]\nresolver = \"2\"\n\n[profile.release]\nstrip = \"symbols\"\n")
	b.write("core/Cargo.toml", "[package]\nname = \"core_lib\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("core/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline") // fails here, not in the gate, where there is no toolchain
	reads := []string{"Cargo.toml", "Cargo.lock", "rust-toolchain.toml", "core", "extra"}
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "cargo-lock", "cmd": "cargo metadata --locked --offline --format-version 1", "reads": reads}},
		"workspaces": []map[string]any{{"id": "main", "dir": ".", "reads": reads,
			"b":     []string{"cargo clippy --workspace --release --locked", "cargo test --workspace --no-run --release --locked"},
			"tests": []string{}}},
	})
	lock := filepath.Join(b.repo, "Cargo.lock")
	row := func(msg string) (int, map[string]any, map[string]any) {
		t.Helper()
		sha := b.commit(msg)
		code, reply := b.ciJSON("check")
		rows, _ := classA(reply)
		if reply["commit"] != sha || len(rows) != 1 || rows[0]["id"] != "cargo-lock" {
			t.Fatalf("%s: no lock check for %s: %d %v", msg, sha, code, reply)
		}
		return code, reply, rows[0]
	}
	if code, reply, row := row("a workspace whose lock is whole"); code != 0 || reply["final"] != "pass" || row["status"] != "pass" {
		t.Fatalf("the lock of the workspace as it is: %d %v", code, reply)
	}

	// A member is added to the workspace and the lock is left as it was.
	before, err := os.ReadFile(lock)
	if err != nil {
		t.Fatal(err)
	}
	b.write("Cargo.toml", "[workspace]\nmembers = [\"core\", \"extra\"]\nresolver = \"2\"\n\n[profile.release]\nstrip = \"symbols\"\n")
	b.write("extra/Cargo.toml", "[package]\nname = \"extra_lib\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("extra/src/lib.rs", "pub fn three() -> u32 {\n    3\n}\n")
	code, reply, red := row("a member added, the lock not refreshed")
	tail, _ := red["tail"].(string)
	_, diagnostic, _ := strings.Cut(tail, "error:")
	if code != 1 || reply["status"] != "class-a-failed" || reply["final"] != "fail" || red["status"] != "fail" || red["exit"] != 101.0 ||
		!strings.Contains(diagnostic, "--locked") || !strings.Contains(diagnostic, "Cargo.lock") || !strings.Contains(diagnostic, "update") {
		t.Fatalf("a member added without refreshing the lock: %d %v", code, reply)
	}
	if now, _ := os.ReadFile(lock); string(now) != string(before) || red["edited"] != nil {
		t.Fatalf("the lock check rewrote the lock: %v", red)
	}

	// The lock is refreshed offline and the same list is green again.
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	if code, reply, row := row("the lock refreshed for the new member"); code != 0 || reply["final"] != "pass" || row["status"] != "pass" {
		t.Fatalf("after the lock was refreshed: %d %v", code, reply)
	}
}

// L170: the door only switched the checks and named workspaces that do not exist. Each of the four public routes
// does its own work on the real gate (preflight checks only, compile also builds, ci adds the dispatch, ci-only
// dispatches with no local build), and a selector that cannot match the requested scope is refused before any work.
func TestL170EachPublicRouteDoesItsOwnWorkAndASelectorThatCannotMatchIsRefused(t *testing.T) {
	b := newBox(t)
	_, ghLog := b.installMockGH()
	ssotPreflightBCIApp(b)
	b.git("remote", "add", "origin", "https://github.com/example/app.git")
	for n, route := range []struct {
		to       string
		steps    string
		dispatch int
	}{{"preflight", "[]", 0}, {"compile", "[main-b main-build]", 0}, {"ci", "[main-b main-build]", 1}, {"ci-only", "[]", 1}} {
		b.write("app/a.txt", fmt.Sprintf("route %d\n", n))
		sha := b.commit("a commit for " + route.to)
		stepsBefore, sentBefore := len(b.ledgerEvents("step")), ssotPreflightBDispatches(ghLog)
		code, reply := b.ciJSON(route.to)
		var steps []string
		for _, e := range b.ledgerEvents("step")[stepsBefore:] {
			steps = append(steps, e["label"].(string))
		}
		wantFinal := ssotPreflightBEither(route.dispatch == 1, "dispatched", "pass")
		if code != 0 || reply["final"] != wantFinal || reply["commit"] != sha || fmt.Sprint(steps) != route.steps || ssotPreflightBDispatches(ghLog)-sentBefore != route.dispatch {
			t.Fatalf("--to %s: %d %v; steps %v; dispatches %d", route.to, code, reply["final"], steps, ssotPreflightBDispatches(ghLog)-sentBefore)
		}
	}

	b.write("app/a.txt", "selectors\n")
	b.commit("a commit for the selectors")
	ran, sent := len(b.ledgerEvents("")), ssotPreflightBDispatches(ghLog)
	for _, bad := range []struct {
		args []string
		said string
	}{
		{[]string{"b", "--workspace", "nope"}, "refused: unknown workspace: nope"},
		{[]string{"b", "--workspace", "main", "--workspace", "nope"}, "refused: unknown workspace: nope"},
		{[]string{"b", "--workspace", ""}, "refused: unknown workspace: "},
		{[]string{"ci", "--workspace", "main"}, "refused: CI qualifies the whole repository: drop --workspace"},
		{[]string{"ci-only", "--workspace", "main"}, "refused: CI qualifies the whole repository: drop --workspace"},
	} {
		code, out, errOut := b.gate(append([]string{"ci", b.repo, "--to"}, bad.args...)...)
		if code == 0 || !strings.Contains(out, bad.said) || len(b.ledgerEvents("")) != ran || ssotPreflightBDispatches(ghLog) != sent {
			t.Fatalf("%v: %d\n%s%s", bad.args, code, out, errOut)
		}
	}
	// A single valid selector still runs exactly once after the refused duplicate.
	code, reply := b.ciJSON("b", "--workspace", "main", "--workspace", "main")
	if code != 2 || reply["error"] != "duplicate workspace selector" || len(b.ledgerEvents("")) != ran {
		t.Fatalf("duplicate selector started work or failed for the wrong reason: %d %v", code, reply)
	}
	code, reply = b.ciJSON("b", "--workspace", "main")
	if jobs, _ := reply["jobs"].([]any); code != 0 || reply["final"] != "pass" || len(jobs) != 1 {
		t.Fatalf("one workspace: %d %v", code, reply)
	}
}

func ssotPreflightBEither(ok bool, a, b string) string {
	if ok {
		return a
	}
	return b
}
