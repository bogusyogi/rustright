package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stage4Box is a repository on a GitHub origin whose step list has CI, a workspace that records every step it runs
// in the ledger, and a stand-in gh on PATH. The run gh reports is the file gh-run beside it.
type stage4Box struct {
	*envBox
	gh, calls, sha string
}

func newStage4Box(t *testing.T) *stage4Box {
	t.Helper()
	b := newBox(t)
	bin, calls := b.installMockGH()
	b.git("remote", "add", "origin", "https://github.com/example/app.git")
	b.write("src.txt", "x\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("check", b.ledger, "preflight")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": ".", "reads": []string{"src.txt"},
			"b":     []string{stepCmd("step", b.ledger, "b", "src.txt", "0")},
			"build": []string{stepCmd("step", b.ledger, "build", "src.txt", "0")},
			"tests": []string{stepCmd("step", b.ledger, "test", "src.txt", "0")}}},
		"ci": map[string]any{"workflow": "ci.yml"},
	})
	s := &stage4Box{envBox: b, gh: bin, calls: calls, sha: b.commit("a repository with CI")}
	s.run("completed " + s.sha + " success")
	return s
}

// run is what gh says of the workflow run: "<status> <head_sha> [conclusion]".
func (s *stage4Box) run(says string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.gh, "gh-run"), []byte(says+"\n"), 0o644); err != nil {
		s.t.Fatal(err)
	}
}

func (s *stage4Box) flag(name string) { _ = os.WriteFile(filepath.Join(s.gh, name), nil, 0o644) }

func (s *stage4Box) ghCalls() []string {
	raw, _ := os.ReadFile(s.calls)
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

func (s *stage4Box) dispatches() (n int) {
	for _, call := range s.ghCalls() {
		if strings.Contains(call, "/dispatches") {
			n++
		}
	}
	return n
}

// startRefs are the refs and commits the old route wrote on GitHub to bind a run to its request.
func (s *stage4Box) startRefs() (n int) {
	for _, call := range s.ghCalls() {
		if strings.Contains(call, "/git/refs") || strings.Contains(call, "/git/commits") || strings.Contains(call, "rightkit-gate-starts") {
			n++
		}
	}
	return n
}

func (s *stage4Box) ran(label string) bool {
	for _, ev := range s.ledgerEvents("") {
		if ev["label"] == label || ev["name"] == label {
			return true
		}
	}
	return false
}

// A private repository is refused on both verbs at once, before the check, the compile or the dispatch.
func TestStage4PrivateRepositoryIsRefusedBeforeAnythingRuns(t *testing.T) {
	s := newStage4Box(t)
	s.flag("gh-private")
	for _, args := range [][]string{{"remote", "--json"}, {"ci", "--workspace", "ws", "--json"}} {
		code, doc := gateJSON(t, s.envBox, args...)
		if code != 2 || doc["status"] != "refused" || !strings.Contains(doc["error"].(string), "private") {
			t.Fatalf("gate %v on a private repository: %d %v", args, code, doc)
		}
	}
	if s.ran("preflight") || s.ran("b") || s.ran("build") || s.ran("test") || s.dispatches() != 0 {
		t.Fatalf("something ran before the refusal: %v, %d dispatches", s.ledgerEvents(""), s.dispatches())
	}
}

// A commit that is not on GitHub is refused the same way.
func TestStage4AnUnpushedCommitIsRefused(t *testing.T) {
	s := newStage4Box(t)
	s.flag("gh-unpushed")
	if code, doc := gateJSON(t, s.envBox, "remote", "--json"); code != 2 || !strings.Contains(doc["error"].(string), "not on GitHub") || s.dispatches() != 0 {
		t.Fatalf("an unpushed commit: %d %v", code, doc)
	}
}

// `gate remote` runs Stage 1 and compiles nothing, starts the workflow, watches it to its end and writes ci.json.
// Each conclusion is an exit code, and no gate-start ref is written on GitHub.
func TestStage4RemoteWatchesTheWorkflowToItsConclusion(t *testing.T) {
	s := newStage4Box(t)
	for conclusion, want := range map[string]int{"success": 0, "failure": 1, "cancelled": 2, "timed_out": 2} {
		s.run("completed " + s.sha + " " + conclusion)
		code, doc := gateJSON(t, s.envBox, "remote", "--json")
		if code != want {
			t.Fatalf("a %s run: exit %d, want %d: %v", conclusion, code, want, doc)
		}
		ci := readResult(t, stageDir(t, s.envBox, s.sha), "ci")
		if ci["schema"] != "rustright.ci/1" || ci["commit"] != s.sha || ci["status"] != "completed" || ci["conclusion"] != conclusion ||
			ci["route"] != "remote" || ci["workflow"] != "ci.yml" || ci["workflow_run_id"] != float64(27100000001) ||
			ci["url"] != "https://github.com/example/app/actions/runs/27100000001" || ci["run_id"] == "" || ci["tree"] != s.git("rev-parse", s.sha+"^{tree}") {
			t.Fatalf("ci.json after a %s run: %v", conclusion, ci)
		}
		if doc["ci"].(map[string]any)["conclusion"] != conclusion {
			t.Fatalf("the answer: %v", doc)
		}
	}
	if s.ran("b") || s.ran("build") || s.ran("test") {
		t.Fatalf("gate remote compiled or tested: %v", s.ledgerEvents(""))
	}
	if !s.ran("preflight") {
		t.Fatal("gate remote did not run Stage 1")
	}
	if s.startRefs() != 0 {
		t.Fatalf("gate remote left a start binding on GitHub: %v", s.ghCalls())
	}
	if s.dispatches() != 4 {
		t.Fatalf("%d dispatches for four requests", s.dispatches())
	}
	if code, _, _ := s.gate("preflight"); code != 0 {
		t.Fatal("preflight")
	}
	// The commit that heads a pushed branch starts on that branch, and on the named ref when that has it too.
	s.run("completed " + s.sha + " success")
	for _, branch := range []string{"claude/one-crate", "main"} {
		s.git("update-ref", "refs/remotes/origin/"+branch, s.sha)
		code, doc := gateJSON(t, s.envBox, "remote", "--json")
		last := ""
		for _, call := range s.ghCalls() {
			last = either(strings.Contains(call, "/dispatches"), call, last)
		}
		if code != 0 || !strings.Contains(last, "ref="+branch) {
			t.Fatalf("after origin/%s was pushed the run did not start there: %d %v %s", branch, code, doc, last)
		}
	}
}

// A run that has not completed is watched until it has.
func TestStage4RemoteWaitsForARunInProgress(t *testing.T) {
	s := newStage4Box(t)
	s.run("in_progress " + s.sha)
	go func() {
		time.Sleep(1500 * time.Millisecond)
		s.run("completed " + s.sha + " success")
	}()
	if code, doc := gateJSON(t, s.envBox, "remote", "--json"); code != 0 || doc["status"] != "pass" {
		t.Fatalf("a run that completed while it was watched: %d %v", code, doc)
	}
	if polls := len(s.ghCalls()); polls < 6 { // repo, commit, repo, commit, dispatch, and at least two reads of the run
		t.Fatalf("the run was not watched: %v", s.ghCalls())
	}
}

// A gh fault at the dispatch is not held against the commit: the next request dispatches again.
func TestStage4ATransientGhFaultDoesNotLockTheCommitOut(t *testing.T) {
	s := newStage4Box(t)
	s.flag("gh-dispatch-fails")
	if code, doc := gateJSON(t, s.envBox, "remote", "--json"); code != 2 || doc["status"] != "refused" {
		t.Fatalf("a failed dispatch: %d %v", code, doc)
	}
	if err := os.Remove(filepath.Join(s.gh, "gh-dispatch-fails")); err != nil {
		t.Fatal(err)
	}
	if code, doc := gateJSON(t, s.envBox, "remote", "--json"); code != 0 {
		t.Fatalf("the retry: %d %v", code, doc)
	}
	s.flag("gh-no-run-id")
	if code, _ := gateJSON(t, s.envBox, "remote", "--json"); code != 2 {
		t.Fatalf("an answer with no run: %d", code)
	}
}

// `gate ci` with no --to runs Stages 1 to 4 and writes the four files; --to keeps the one-shot, which dispatches nothing.
func TestStage4CIRunsEveryStageAndTheOneShotIsKept(t *testing.T) {
	s := newStage4Box(t)
	code, doc := gateJSON(t, s.envBox, "ci", "--workspace", "ws", "--json")
	if code != 0 || doc["status"] != "pass" || doc["ci"].(map[string]any)["conclusion"] != "success" {
		t.Fatalf("gate ci: %d %v", code, doc)
	}
	dir := stageDir(t, s.envBox, s.sha)
	for _, name := range []string{"preflight", "build", "test", "ci"} {
		if readResult(t, dir, name)["commit"] != s.sha {
			t.Fatalf("%s.json is not this commit's", name)
		}
	}
	for _, label := range []string{"preflight", "b", "build", "test"} {
		if !s.ran(label) {
			t.Fatalf("Stage %s did not run: %v", label, s.ledgerEvents(""))
		}
	}
	if s.startRefs() != 0 || s.dispatches() != 1 {
		t.Fatalf("gate ci: %d dispatches, %d start bindings", s.dispatches(), s.startRefs())
	}
	if code, doc := gateJSON(t, s.envBox, "ci", "--workspace", "ws", "--json"); code != 0 || doc["status"] != "pass" || s.dispatches() != 2 {
		t.Fatalf("gate ci for one workspace: %d %v (%d dispatches)", code, doc, s.dispatches())
	}
	if built := readResult(t, dir, "build")["workspaces"].(map[string]any); len(built) != 1 || built["ws"] == nil {
		t.Fatalf("the selected workspace's build: %v", built)
	}
	if code, doc := gateJSON(t, s.envBox, "ci", "--workspace", "nope", "--json"); code != 2 || !strings.Contains(doc["error"].(string), "unknown workspace") || s.dispatches() != 2 {
		t.Fatalf("gate ci for an unknown workspace: %d %v", code, doc)
	}
	if code, _, _ := s.gate("remote", "--workspace", "ws"); code != 2 {
		t.Fatalf("gate remote takes no --workspace: exit %d", code)
	}
	if err := os.Remove(filepath.Join(dir, "ci.json")); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := s.gate("ci", "--workspace", "ws", s.repo, "--to", "build"); code != 2 {
		t.Fatalf("gate ci --to is gone: exit %d", code)
	}
}

// A commit that fails a stage is not sent to CI.
func TestStage4CIStopsAtAFailedStage(t *testing.T) {
	s := newStage4Box(t)
	s.write(".gate.toml", strings.Replace(readText(t, filepath.Join(s.repo, ".gate.toml")), tomlString(stepCmd("step", s.ledger, "test", "src.txt", "0")), tomlString(stepCmd("fail", "1")), 1))
	s.git("add", "-A")
	s.git("commit", "-q", "-m", "a failing test")
	if code, doc := gateJSON(t, s.envBox, "ci", "--workspace", "ws", "--json"); code != 1 || doc["status"] != "fail" || doc["ci"] != nil || s.dispatches() != 0 {
		t.Fatalf("gate ci with a failing test: %d %v (%d dispatches)", code, doc, s.dispatches())
	}
}

// --detach on remote and ci gives a run id, and gate wait gives the exit code of the CI conclusion.
func TestStage4DetachedRunsGiveTheConclusionsExitCode(t *testing.T) {
	s := newStage4Box(t)
	s.run("completed " + s.sha + " failure")
	failed := detached(t, s.envBox, "remote")
	if code, _, _ := s.gate("wait", failed, "--timeout", "2400"); code != 1 {
		t.Fatalf("a detached remote of a failed workflow: exit %d", code)
	}
	s.run("completed " + s.sha + " success")
	passed := detached(t, s.envBox, "ci", "--workspace", "ws")
	if code, out, errOut := s.gate("wait", passed, "--timeout", "2400"); code != 0 {
		t.Fatalf("a detached ci: exit %d %s %s", code, out, errOut)
	}
}

// The gate says what version it is.
func TestStage4VersionIsSixZeroZero(t *testing.T) {
	b := newBox(t)
	if code, out, _ := b.gate("version"); code != 0 || !strings.HasPrefix(out, "simple-gate 0.6.13 ") {
		t.Fatalf("gate version: %d %q", code, out)
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
