package main

// The scope of the gate, pinned.
//
// The old gate grew by one rule, guard and option at a time. This test fails
// when this one grows: a new command, a new setting, a new step-list key, a
// dependency, another thousand lines, or a new way to stop a running step.
// Growing it is allowed, but it takes an edit to the lists below, in a file
// the owner protects, so it is a decision somebody made and not a drift.

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func sourceFiles(t *testing.T) map[string]string {
	t.Helper()
	names, _ := filepath.Glob("*.go")
	out := map[string]string{}
	for _, name := range names {
		if !strings.HasSuffix(name, "_test.go") {
			out[name] = readText(name)
		}
	}
	if len(out) == 0 {
		t.Fatal("no source files found; run from the src folder")
	}
	return out
}

func found(re string, files map[string]string) []string {
	seen := map[string]bool{}
	for _, text := range files {
		for _, m := range regexp.MustCompile(re).FindAllStringSubmatch(text, -1) {
			seen[m[1]] = true
		}
	}
	var out []string
	for s := range seen {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func TestScopeNoDependencies(t *testing.T) {
	mod := readText("go.mod")
	if strings.Contains(mod, "require") {
		t.Fatal("go.mod requires a module. The gate uses the standard library only.")
	}
	for name, text := range sourceFiles(t) {
		if m := regexp.MustCompile(`"(github\.com|golang\.org|gopkg\.in)/[^"]+"`).FindString(text); m != "" {
			t.Fatalf("%s imports %s", name, m)
		}
	}
}

func TestScopeSize(t *testing.T) {
	// Lines of Go, comments and platform files included. 5,000 when first
	// pinned. On 5 December 2026 Adrian's rulings added tests outside the
	// broker, the overlap refusal, cancel by name, the rebuild stop and
	// jobs that run together from one token pool; the machine measurements
	// came out. 5,135 lines after that. The consolidation of the same day
	// ported in, from GPT's 0.8.0 and Gemini's 2.3.1: output and commit
	// integrity, the Blueprint row, the release-only rule, signed owner
	// lists, `gate ci` and a git folder for the copies. 5,750 lines. The
	// review of that candidate put memory back as an admission rule (on
	// three systems) and added the commit-identity and owner-key checks.
	// 6 December 2026: target validation now records size, modification time
	// and mode. Shared planning and lifecycle code keeps the original cap.
	// 6 December 2026, approved by Adrian for the trust work of handoff item
	// 2 only, as one final figure costed beforehand (755 to 985 lines on
	// 6,097): signed receipts and publication claims made and checked in Go,
	// remembered enrolment, caller-bound authorisation, a final result from
	// `gate ci`, validated reuse, and waiting on the same job. 7,100.
	// 10 December 2026, Adrian, to the agent of the branch qualification/claude,
	// when told that reusing compiled crates between build folders was 28 lines
	// over: "Don't worry about the cap. Just get the goal met without looping".
	// Set to 7,400 for that work (DECISIONS.md, "The branch qualification/claude"):
	// 7,200 first, 7,300 for a workspace's first build waiting for its
	// repository's, then 7,400 for asking git less on Windows. It is still a cap.
	// 7,500 for `gate ci --to ci` (the owner's third command, 10 December), before
	// the build signing his design drops comes out.
	// 10 December 2026: that signing taken out (receipts, enrolment, signed
	// step lists; 6,890 lines), and the cap brought down to 7,000.
	// 11 December 2026: the other branches' fail-closed fixes taken in after the owner lifted the
	// rule against reading them (CROSS-CHECK.md): 7,400. "the gate cap doesn't apply to you" (10 December).
	const limit = 7400
	total := 0
	for _, text := range sourceFiles(t) {
		total += strings.Count(text, "\n")
	}
	if total > limit {
		t.Fatalf("the gate is %d lines, over its limit of %d. Take something out, or raise the limit on purpose.", total, limit)
	}
}

func TestScopeCommands(t *testing.T) {
	text := readText("cli.go")
	body := text[strings.Index(text, "func cliMain("):]
	var got []string
	for _, m := range regexp.MustCompile(`case ((?:"[^"]+"(?:, )?)+):`).FindAllStringSubmatch(body, -1) {
		got = append(got, strings.Trim(strings.Split(m[1], ", ")[0], `"`))
	}
	sort.Strings(got)
	// "ci" added on 5 December 2026: one request to its end on a machine
	// with no resident gate.
	// "enrol" and "verify-receipt" added on 6 December 2026, approved by Adrian
	// with signed receipts: the owner's enrolment of a machine, and the
	// offline check of a receipt.
	// "authorize" added the same day, approved with caller-bound authority
	// (RR-3): a step's process asks whether it may compile or sign.
	// "trim" added on 7 December 2026, approved by Adrian with RR-8 (DECISIONS.md G5): a way to
	// trim the gate's home.
	// "enrol" and "verify-receipt" taken out on 10 December 2026, with signed receipts: the owner's
	// design of that day has no signing in the build (DECISIONS.md, "three commands").
	want := []string{"_inspect", "_runner", "authorize", "broker", "cancel", "ci", "doctor", "help", "run", "serve",
		"standin", "status", "trim", "verdict-path", "version", "wait"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the commands changed.\n got  %v\n want %v", got, want)
	}
}

func TestScopeSettings(t *testing.T) {
	got := found(`"(GATE_[A-Z_]+)"`, sourceFiles(t))
	want := []string{
		// read by the services
		"GATE_CORE_SHARE", "GATE_HOME",
		// (GATE_OWNER_KEY went with signing, and GATE_OWNER_ONLY with owner
		// step lists, 10 December 2026: Rev 5)
		// set for steps
		"GATE_COMMIT", "GATE_JOBS", "GATE_LANE", "GATE_LEASE", "GATE_REFUSAL_WITNESS", "GATE_TARGET_DIR", "GATE_WORKSPACE",
		// from the broker to a job's runner: the shared token pool (5 December 2026)
		"GATE_TOKENS"}
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the settings changed.\n got  %v\n want %v", got, want)
	}
}

func TestScopeStepListKeys(t *testing.T) {
	base := `{"checks": [{"id": "a", "cmd": "x"}]`
	// "ci" added on 10 December 2026: the workflow `gate ci --to ci` starts, the owner's third command
	for _, key := range []string{"workspaces", "setup", "fingerprints", "env"} {
		if _, err := parseConfig(base+`, "`+key+`": []}`, configFile); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
	}
	// the gate holds no rules of its own: there is nowhere to put one
	for _, key := range []string{"rules", "guards", "limits", "stop_after", "approvals"} {
		if _, err := parseConfig(base+`, "`+key+`": []}`, configFile); err == nil {
			t.Fatalf("an unknown key %q was accepted", key)
		}
	}
	if !reflect.DeepEqual(stages, []string{"check", "b", "build", "package"}) {
		t.Fatalf("the stages changed: %v", stages)
	}
}

// The owner's rule: no guard, no measurement and no idle timer reaches a
// running step. Two things end one: its wall-clock cap, and, since his
// ruling of 5 December 2026 ("rejected so agent can decide to cancel and
// rerun"), `gate cancel <job>` asked for that job by name. Both go through
// the same single place. The places that can end a process are counted here.
func TestScopeOnlyTheTimeCapStopsAStep(t *testing.T) {
	files := sourceFiles(t)
	count := func(name, needle string) int { return strings.Count(files[name], needle) }
	for what, pair := range map[string][2]int{
		// runLogged, after a step has exited or hit its cap
		"run.go calls tree.endAll": {count("run.go", "tree.endAll("), 2},
		// the broker, for what a dead runner left behind: once for its
		// build step, once for its test step
		"broker.go calls endGroup": {count("broker.go", "endGroup("), 2},
		// a short question to a tool (a version command, a Blueprint
		// query) that gives no answer in its time: its whole tree is ended
		"run.go kills a process": {count("run.go", "Process.Kill()"), 0},
		// the cancel file is looked for in one place, and honoured in one
		"run.go asks whether the job was cancelled":    {count("run.go", "if cancelAsked()"), 1},
		"broker.go asks whether the job was cancelled": {count("broker.go", "cancelAsked()"), 1},
		"the cancel file is named in one place":        {count("broker.go", "cancelFile = ") + count("classa.go", "cancelFile") + count("service.go", "cancelFile") + count("setup.go", "cancelFile"), 1},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s: %d places, expected %d", what, pair[0], pair[1])
		}
	}
	for name, text := range files {
		if name == "proc_unix.go" || name == "proc_windows.go" || name == "run.go" || name == "broker.go" {
			continue
		}
		for _, needle := range []string{"endGroup(", "endAll(", "Process.Kill", "syscall.Kill", "taskkill", "os.Exit(1)"} {
			if strings.Contains(text, needle) {
				t.Errorf("%s contains %q: a new way to stop something", name, needle)
			}
		}
	}
	if _, err := os.Stat("guard.go"); err == nil {
		t.Error("guard.go exists")
	}
}
