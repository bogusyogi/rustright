package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// From acceptance/test_gate.py (TheSampleWorkspaces), ported 11 December 2026. The sample
// (sample-app: two workspaces, 33 crates) with the stand-in, for what needs the services: the two
// workspaces at once, tests that hold up no other compile (G11), a second commit that queues (G12), and
// CodeRight's step list before 928dc407. qualify_test.go takes the same workspaces through cold, identical
// and six edits.

type sampleBox struct {
	*envBox
	cfg  map[string]any
	hold string // while this file is there, one of main's tests waits
}

func newSampleBox(t *testing.T) *sampleBox {
	t.Helper()
	requireCargo(t)
	sample, err := filepath.Abs(filepath.Join("..", "..", "sample-app"))
	if err != nil {
		t.Fatal(err)
	}
	b := newBox(t)
	if code, out, errOut := b.gate("standin", "install"); code != 0 {
		t.Fatalf("gate standin install: %d %s%s", code, out, errOut)
	}
	for _, name := range []string{"Cargo.toml", "Cargo.lock"} {
		raw, err := os.ReadFile(filepath.Join(sample, name))
		if err != nil {
			t.Fatal(err)
		}
		b.write(name, string(raw))
	}
	for _, name := range []string{"crates", "tools"} {
		_ = os.MkdirAll(filepath.Join(b.repo, name), 0o755)
		copyTree(t, filepath.Join(sample, name), filepath.Join(b.repo, name))
	}
	steps, err := os.ReadFile(filepath.Join(sample, "steps.json"))
	if err != nil {
		t.Fatal(err)
	}
	here := strings.ReplaceAll(strings.ReplaceAll(string(steps), "qualification-gate/sample-app/", ""), `"qualification-gate/sample-app"`, `"."`)
	s := &sampleBox{envBox: b, hold: filepath.Join(b.tmp, "hold")}
	if err := json.Unmarshal([]byte(here), &s.cfg); err != nil {
		t.Fatal(err)
	}
	s.cfg["env"] = append(s.cfg["env"].([]any), "SAMPLE_HOLD")
	b.env["SAMPLE_HOLD"], b.env["RUSTDOCFLAGS"] = s.hold, "-D warnings"
	b.write(".gitignore", "target/\n")
	b.writeConfig(s.cfg)
	b.commit("the sample")
	return s
}

// ask asks for a build and returns the reply, which must be queued or answered from what is stored.
func (s *sampleBox) ask(t *testing.T, extra ...string) map[string]any {
	t.Helper()
	_, reply := s.runJSON("build", extra...)
	if reply["status"] != "queued" && reply["status"] != "pass" {
		t.Fatalf("the request: %v", reply)
	}
	return reply
}

func (s *sampleBox) oneJob(t *testing.T, ws string) string {
	t.Helper()
	ids := jobIDs(s.ask(t, "--workspace", ws))
	if len(ids) != 1 {
		t.Fatalf("the request for %s queued: %v", ws, ids)
	}
	return ids[0]
}

func (s *sampleBox) result(t *testing.T, job string) map[string]any {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Minute); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if res := jobResult(s.envBox, job); res != nil {
			return res
		}
	}
	t.Fatalf("job %s had no result after ten minutes", job)
	return nil
}

func (s *sampleBox) inTests(job string) bool {
	return exists(filepath.Join(s.home, "state", "testing", job+".json"))
}

func (s *sampleBox) reachesItsTests(t *testing.T, job string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Minute); !s.inTests(job); time.Sleep(50 * time.Millisecond) {
		if res := jobResult(s.envBox, job); res != nil || time.Now().After(deadline) {
			t.Fatalf("job %s never reached its tests: %v", job, res)
		}
	}
}

// compiled is the crates cargo compiled in a job's steps, from their logs.
func compiledCrates(t *testing.T, result map[string]any) string {
	t.Helper()
	names := map[string]bool{}
	for _, step := range result["steps"].([]any) {
		log, _ := os.ReadFile(step.(map[string]any)["log"].(string))
		for _, line := range strings.Split(string(log), "\n") {
			if words := strings.Fields(line); len(words) > 2 && words[0] == "Compiling" {
				names[words[1]] = true
			}
		}
	}
	var out []string
	for name := range names {
		out = append(out, name)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func (s *sampleBox) edit(t *testing.T, rel, old, new string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(s.repo, filepath.FromSlash(rel)))
	if err != nil || !strings.Contains(string(raw), old) {
		t.Fatalf("%s does not hold %q: %v", rel, old, err)
	}
	s.write(rel, strings.Replace(string(raw), old, new, 1))
}

// One journey on the sample (three tests until 11 December, each building it from cold): main's tests hold up
// no other compile (G11); a second commit for the busy workspace queues and runs after (G12); both workspaces
// build at once and rebuild exactly what an edit reaches; and CodeRight's step list from before 928dc407.
func TestSampleTestsHoldUpNoOtherCompileAndTheTwoWorkspacesBuildAtOnce(t *testing.T) {
	s := newSampleBox(t)
	_ = os.WriteFile(s.hold, nil, 0o644)
	s.startServices()
	main := s.oneJob(t, "main")
	s.reachesItsTests(t, main)
	// main's tests now wait on the hold file. tools, asked for only now, compiles from cold and finishes while
	// they wait (G11).
	done := s.result(t, s.oneJob(t, "tools"))
	if done["status"] != "pass" || !strings.Contains(" "+compiledCrates(t, done)+" ", " tools_f ") {
		t.Fatalf("the tools workspace, built while main's tests ran: %v", done)
	}
	if !s.inTests(main) || jobResult(s.envBox, main) != nil {
		t.Fatal("main's tests ended before tools compiled")
	}

	// A second commit for main while its first job is in its tests: queued, not refused, and run after (G12).
	s.edit(t, "crates/l2_c/src/lib.rs", "const OWN: u64 = 7;", "const OWN: u64 = 77;")
	s.commit("a second commit")
	_, reply := s.runJSON("build", "--workspace", "main")
	if reply["status"] != "queued" || len(jobIDs(reply)) != 1 {
		t.Fatalf("a second commit for a busy workspace: %v", reply)
	}
	second := jobIDs(reply)[0]
	if _, again := s.runJSON("build", "--workspace", "main"); again["status"] != "busy" { // the identical request
		t.Fatalf("the identical request: %v", again)
	}
	time.Sleep(500 * time.Millisecond) // a second that did not wait would be compiling by now
	if res := jobResult(s.envBox, second); res != nil || s.inTests(second) {
		t.Fatalf("the second job ran while the first was in its tests: %v", res)
	}
	_ = os.Remove(s.hold)
	one, two := s.result(t, main), s.result(t, second)
	if one["status"] != "pass" || two["status"] != "pass" || two["started"].(float64) < one["ended"].(float64) {
		t.Fatalf("the two jobs: %v (ended %v), %v (started %v)", one["status"], one["ended"], two["status"], two["started"])
	}
	if got := compiledCrates(t, two); got != "app_cli app_server l2_c l3_b l3_c l4_a l4_b l4_c" {
		t.Fatalf("the second commit compiled: %s", got)
	}

	// Both workspaces at that commit, then the identical request: nothing runs.
	for _, j := range s.ask(t)["jobs"].([]any) {
		if res := s.result(t, j.(map[string]any)["job"].(string)); res["status"] != "pass" {
			t.Fatalf("both workspaces at the second commit: %v", res)
		}
	}
	code, reply := s.runJSON("build")
	cached := fmt.Sprint(reply["cached"])
	if code != 0 || reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 || (cached != "[main tools]" && cached != "[tools main]") {
		t.Fatalf("the identical request for both: %d %v", code, reply)
	}
	// An edit to a crate both use: both workspaces build at once and each rebuilds it and what uses it there,
	// and nothing else.
	s.edit(t, "crates/l2_b/src/lib.rs", "const OWN: u64 = 6;", "const OWN: u64 = 66;")
	s.commit("a crate both use")
	jobs := map[string]string{}
	for _, j := range s.ask(t)["jobs"].([]any) {
		jobs[j.(map[string]any)["workspace"].(string)] = j.(map[string]any)["job"].(string)
	}
	if len(jobs) != 2 || jobs["main"] == "" || jobs["tools"] == "" {
		t.Fatalf("the jobs for an edit both workspaces use: %v", jobs)
	}
	results := map[string]map[string]any{"main": s.result(t, jobs["main"]), "tools": s.result(t, jobs["tools"])}
	if results["main"]["status"] != "pass" || results["tools"]["status"] != "pass" {
		t.Fatalf("the two jobs: %v", results)
	}
	if got := compiledCrates(t, results["main"]); got != "app_cli app_tools l2_b l3_a l3_b l4_a l4_b" {
		t.Fatalf("main compiled: %s", got)
	}
	// tools_g watches .git/HEAD, which the new commit moved
	if got := compiledCrates(t, results["tools"]); got != "l2_b tools_a tools_b tools_c tools_d tools_e tools_f tools_g" {
		t.Fatalf("tools compiled: %s", got)
	}
	if _, reply = s.runJSON("build"); reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("the identical request after the edit: %v", reply)
	}

	// CodeRight's step list before 928dc407: a plain release build after `cargo test --no-run` rebuilt the cdylib
	// without its dev-dependency's feature, so the tests would compile it again. That holds until Cargo 1.100,
	// where both builds of the cdylib wrote one file in deps; since then each has a folder of its own, nothing is
	// compiled again, and the list passes.
	s.cfg["workspaces"].([]any)[0].(map[string]any)["build"] = []any{"cargo build --workspace --locked --release"}
	s.writeConfig(s.cfg)
	s.commit("the step list before coderight 928dc407")
	done = s.result(t, s.oneJob(t, "main"))
	test := stepNamed(done, "test:1")
	tail, _ := test["tail"].(string)
	if !exists(filepath.Join(done["target"].(string), "release", "deps")) {
		if done["status"] != "pass" || test["status"] != "pass" {
			t.Fatalf("CodeRight's old step list, with a folder for each build of the cdylib: %v", done)
		}
		return
	}
	if done["status"] != "fail" || test["status"] != "fail" || !strings.Contains(tail, "this test step tried to compile Rust") || !strings.Contains(tail, "shell") {
		t.Fatalf("CodeRight's old step list: %v", done)
	}
}
