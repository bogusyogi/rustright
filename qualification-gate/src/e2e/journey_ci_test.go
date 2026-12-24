package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A public project whose release runs on GitHub, with a stand-in for `gh`: what is refused before a dispatch, and what each end means.
func TestJourneyCI(t *testing.T) {
	j := newJourney(t)
	gh, callLog := j.installMockGH()
	j.git("remote", "add", "origin", "https://github.com/example/app.git")
	j.write("src.txt", "x\n")
	j.write("flag.txt", "good\n")
	note := func(name string) string { return stepCmd("step", j.ledger, name, "src.txt", "0") }
	j.writeConfig(map[string]any{"checks": []map[string]any{check("ok", note("preflight"))},
		"workspaces": []map[string]any{space("ws", map[string]any{"reads": []string{"src.txt", "flag.txt"}, "b": []string{note("b")}, "build": []string{note("build")},
			"tests": []string{stepCmd("check", j.ledger, "test", "flag.txt")}})},
		"ci": map[string]any{"workflow": "ci.yml"}})
	custom := startableWorkflow + "  product-action:\n    runs-on: ubuntu-latest\n    timeout-minutes: 5\n    steps:\n      - run: echo keep-this-product-step\n"
	j.write(".github/workflows/ci.yml", custom)
	sha := j.commit("a project with CI")
	workflow := filepath.Join(j.repo, ".github", "workflows", "ci.yml")
	says := func(text string) { _ = os.WriteFile(filepath.Join(gh, "gh-run"), []byte(text+"\n"), 0o644) } // "<status> <head_sha> [conclusion]"
	flag := func(name string) (off func()) {
		_ = os.WriteFile(filepath.Join(gh, name), nil, 0o644)
		return func() { _ = os.Remove(filepath.Join(gh, name)) }
	}
	calls := func() string { return readOr(callLog) }
	dispatches := func() int { return strings.Count(calls(), "/dispatches") }
	remote, ci := []string{"remote", "--json"}, []string{"ci", "--workspace", "ws", "--json"}
	refused := func(t *testing.T, what, why string, asked ...[]string) {
		t.Helper()
		before := dispatches()
		for _, args := range asked {
			if code, doc := gateJSON(t, j.envBox, args...); code != 2 || doc["status"] != "refused" || !strings.Contains(fmt.Sprint(doc["error"]), why) {
				t.Errorf("gate %v on %s: %d %v", args, what, code, doc)
			}
		}
		if j.noted() != "" || dispatches() != before {
			t.Errorf("something ran before %s was refused: %s, %d dispatches", what, j.noted(), dispatches()-before)
		}
	}

	j.step("what cannot go to CI is refused before anything runs", func(t *testing.T) {
		off := flag("gh-private")
		refused(t, "a private repository", "private", remote, ci)
		off()
		off = flag("gh-unpushed")
		refused(t, "a commit nobody pushed", "not on GitHub", remote)
		off()
		j.write("src.txt", "not committed\n")
		refused(t, "files nobody committed", "commit them first", remote, ci)
		j.write("src.txt", "x\n")
	})

	j.step("a workflow Gate cannot start is refused before anything runs", func(t *testing.T) {
		for _, bad := range []struct {
			what, text string
			asked      [][]string
			why        []string
		}{
			{"no dispatch trigger", "on:\n  push:\njobs:\n  run:\n    runs-on: ubuntu-latest\n    timeout-minutes: 5\n    steps: []\n", [][]string{remote, ci}, []string{"ci.yml"}},
			{"two missing inputs", "run-name: ci ${{ inputs.request_id }}\non:\n  workflow_dispatch:\n    inputs:\n      request_id:\n        required: true\njobs: {}\n", [][]string{ci}, []string{"expected_sha", "expected_tree"}},
			{"a push trigger", strings.Replace(startableWorkflow, "on:\n", "on:\n  push:\n    branches: [main]\n", 1), [][]string{remote}, []string{""}},
			{"a pull request trigger", strings.Replace(startableWorkflow, "on:\n", "on:\n  pull_request:\n", 1), [][]string{remote}, []string{""}},
			{"no job limit", strings.Replace(startableWorkflow, "    timeout-minutes: 5\n", "", 1), [][]string{remote}, []string{""}},
			{"a job limit over an hour", strings.Replace(startableWorkflow, "timeout-minutes: 5", "timeout-minutes: 90", 1), [][]string{remote}, []string{""}},
		} {
			j.write(".github/workflows/ci.yml", bad.text)
			j.git("commit", "-q", "-am", bad.what)
			says("completed " + j.git("rev-parse", "HEAD") + " success")
			for _, why := range bad.why {
				refused(t, "a workflow with "+bad.what, why, bad.asked...)
			}
		}
		j.git("checkout", "-q", "-B", "work", sha)
	})

	j.step("remote starts the workflow and gives its conclusion", func(t *testing.T) {
		before := dispatches()
		for conclusion, want := range map[string]int{"failure": 1, "cancelled": 2, "timed_out": 2} {
			says("completed " + sha + " " + conclusion)
			code, doc := gateJSON(t, j.envBox, remote...)
			record := readResult(t, stageDir(t, j.envBox, sha), "ci")
			if code != want || at(doc, "ci", "conclusion") != conclusion || record["conclusion"] != conclusion {
				t.Errorf("a %s run: exit %d, want %d: %v", conclusion, code, want, doc)
			}
		}
		says("in_progress " + sha)
		going := j.start(j.repo, remote...)
		until(t, "the run is watched", func() bool { return strings.Count(calls(), "/actions/runs/") >= 5 })
		says("completed " + sha + " success")
		going.passes("a run that completed while it was watched")
		record := readResult(t, stageDir(t, j.envBox, sha), "ci")
		if record["schema"] != "rustright.ci/1" || record["commit"] != sha || record["status"] != "completed" || record["conclusion"] != "success" || record["route"] != "remote" ||
			record["workflow"] != "ci.yml" || record["workflow_run_id"] != float64(27100000001) || record["url"] != "https://github.com/example/app/actions/runs/27100000001" ||
			record["run_id"] == "" || record["tree"] != j.git("rev-parse", sha+"^{tree}") {
			t.Errorf("ci.json: %v", record)
		}
		if j.noted() != "preflight" || dispatches() != before+4 {
			t.Errorf("four requests ran %q and dispatched %d times", j.noted(), dispatches()-before)
		}
		says("completed " + strings.Repeat("a", 40) + " success")
		if code, doc := gateJSON(t, j.envBox, remote...); code == 0 || doc["status"] == "pass" {
			t.Errorf("a success of another commit is a pass: %d %v", code, doc)
		}
	})

	j.step("remote compiles nothing, and waits for no build of its repository", func(t *testing.T) {
		hold := j.held(filepath.Join(j.tmp, "hold-build"))
		j.git("checkout", "-q", "-B", "slow", sha)
		defer func() { j.git("checkout", "-q", "-B", "work", sha) }()
		j.writeConfig(map[string]any{"workspaces": []map[string]any{space("ws", map[string]any{"build": []string{stepCmd("hold", hold)}, "tests": []string{stepCmd("pass")}})}, "ci": map[string]any{"workflow": "ci.yml"}})
		slow := j.commit("a build that takes long")
		j.git("update-ref", "refs/remotes/origin/slow", slow)
		says("completed " + slow + " success")
		building := j.start(j.repo, "build", "--workspace", "ws")
		until(t, "the build is at work", func() bool { return readOr(hold+".pid") != "" })
		going := j.start(j.repo, remote...)
		until(t, "remote ends or waits", func() bool {
			select {
			case <-going.ended:
				return true
			default:
				return strings.Contains(going.err(), "waiting for")
			}
		})
		if strings.Contains(going.err(), "waiting for") {
			t.Errorf("gate remote stood behind a build: %s", going.err())
		}
		_ = os.Remove(hold)
		going.passes("gate remote beside a build")
		building.passes("the build beside it")
	})

	j.step("the run starts on the branch that holds the commit", func(t *testing.T) {
		says("completed " + sha + " success")
		for _, branch := range []string{"claude/one-crate", "main"} {
			j.git("update-ref", "refs/remotes/origin/"+branch, sha)
			j.ask(0, "remote")
			last := ""
			for _, call := range strings.Split(calls(), "\n") {
				last = either(strings.Contains(call, "/dispatches"), call, last)
			}
			if !strings.Contains(last, "ref="+branch) {
				t.Errorf("after origin/%s was pushed the run did not start there: %s", branch, last)
			}
		}
	})

	j.step("a fault of GitHub's is not held against the commit", func(t *testing.T) {
		off := flag("gh-dispatch-fails")
		if doc := j.ask(2, "remote"); doc["status"] != "refused" {
			t.Errorf("a failed dispatch: %v", doc)
		}
		off()
		off = flag("gh-no-run-id")
		j.ask(2, "remote")
		off()
		id := detached(t, j.envBox, "remote")
		j.say(0, "wait", id, "--timeout", "2400")
	})

	j.step("ci checks, builds and tests here and then goes to GitHub", func(t *testing.T) {
		before := dispatches()
		says("completed " + strings.Repeat("a", 40) + " success")
		if code, doc := gateJSON(t, j.envBox, ci...); code == 0 || doc["status"] == "pass" {
			t.Errorf("a success of another commit is a pass: %d %v", code, doc)
		}
		for _, name := range []string{"b", "build", "test"} {
			if !strings.Contains(j.noted(), name) {
				t.Errorf("%s did not run: %s", name, j.noted())
			}
		}
		says("completed " + sha + " success")
		if doc := j.ask(0, "ci", "--workspace", "ws"); doc["status"] != "pass" || at(doc, "ci", "conclusion") != "success" || dispatches() != before+2 {
			t.Errorf("gate ci: %v, %d dispatches", doc, dispatches()-before)
		}
		for _, name := range []string{"preflight", "build", "test", "ci"} {
			if readResult(t, stageDir(t, j.envBox, sha), name)["commit"] != sha {
				t.Errorf("%s.json is not this commit's", name)
			}
		}
		says("completed " + sha + " failure")
		id := detached(t, j.envBox, "ci", "--workspace", "ws")
		j.say(1, "wait", id, "--timeout", "2400")
		if text := calls(); strings.Contains(text, "/git/refs") || strings.Contains(text, "/git/commits") || strings.Contains(text, "rightkit-gate-starts") {
			t.Errorf("a start binding was left on GitHub: %s", text)
		}
		if got, dirty := readText(t, workflow), j.git("status", "--porcelain"); got != custom || dirty != "" {
			t.Errorf("Gate rewrote the app's workflow or its checkout: %s\n%s", dirty, got)
		}
	})

	j.step("a commit that fails here is not sent", func(t *testing.T) {
		before := dispatches()
		j.write("flag.txt", "BAD\n")
		j.commit("a failing test")
		if doc := j.ask(1, "ci", "--workspace", "ws"); doc["status"] != "fail" || doc["ci"] != nil || dispatches() != before {
			t.Errorf("gate ci with a failing test: %v, %d dispatches", doc, dispatches()-before)
		}
	})
}
