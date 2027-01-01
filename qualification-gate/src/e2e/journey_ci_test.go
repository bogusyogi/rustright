package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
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
			"tests":   []string{stepCmd("check", j.ledger, "test", "flag.txt")},
			"package": []any{makes(note("package")+" && "+stepCmd("made", "archive", "packed"), "archive")}})},
		"ci": map[string]any{"workflow": "ci.yml"}})
	custom := strings.Replace(startableWorkflow, "inputs.request_id }}", "inputs.request_id || github.event_name }}", 1) + "  product-action:\n    runs-on: ubuntu-latest\n    timeout-minutes: 5\n    steps:\n      - run: echo keep-this-product-step\n"
	custom = strings.Replace(custom, "expected_sha:\n", "expected_sha:\n        type: string\n", 1)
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
			{"a run-name that renders a boolean instead of the request ID", strings.Replace(startableWorkflow, "inputs.request_id }}", "inputs.request_id == 'fixed' }}", 1), [][]string{remote, ci}, []string{"run-name"}},
			{"a push trigger", strings.Replace(startableWorkflow, "on:\n", "on:\n  push:\n    branches: [main]\n", 1), [][]string{remote}, []string{""}},
			{"a Boolean input for a commit SHA", strings.Replace(startableWorkflow, "expected_sha:\n", "expected_sha:\n        type: boolean\n", 1), [][]string{remote, ci}, []string{"expected_sha"}},
			{"a pull request trigger", strings.Replace(startableWorkflow, "on:\n", "on:\n  pull_request:\n", 1), [][]string{remote}, []string{""}},
			{"no job limit", strings.Replace(startableWorkflow, "    timeout-minutes: 5\n", "", 1), [][]string{remote}, []string{""}},
			{"a job limit over an hour", strings.Replace(startableWorkflow, "timeout-minutes: 5", "timeout-minutes: 90", 1), [][]string{remote}, []string{""}},
			{"a job timeout expression evaluating above an hour", strings.Replace(startableWorkflow, "timeout-minutes: 5", "timeout-minutes: ${{ 90 }}", 1), [][]string{remote, ci}, []string{"timeout"}},
			{"no timeout below a YAML jobs key with separator whitespace", strings.Replace(strings.Replace(startableWorkflow, "jobs:\n", "jobs :\n", 1), "    timeout-minutes: 5\n", "", 1), [][]string{remote, ci}, []string{""}},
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
			record := readResult(t, stageDir(t, j.envBox, sha), "ci-"+sha)
			if code != want || at(doc, "ci", "conclusion") != conclusion || record["conclusion"] != conclusion {
				t.Errorf("a %s run: exit %d, want %d: %v", conclusion, code, want, doc)
			}
		}
		preflightPath := filepath.Join(stageDir(t, j.envBox, sha), "preflight.json")
		admitted := fileSHA(t, preflightPath)
		says("in_progress " + sha)
		going := j.start(j.repo, remote...)
		until(t, "the run is watched", func() bool { return strings.Count(calls(), "/actions/runs/") >= 5 })
		// Same commit, genuine standalone preflight readback: cache provenance
		// differs even though checks do not execute again.
		j.ask(0, "preflight", "--workspace", "ws")
		if current := fileSHA(t, preflightPath); current == admitted {
			t.Fatal("fixture did not replace the admitted preflight while the run was pending")
		}
		says("completed " + sha + " success")
		going.passes("a run that completed while it was watched")
		record := readResult(t, stageDir(t, j.envBox, sha), "ci-"+sha)
		if record["schema"] != "rustright.ci/1" || record["commit"] != sha || record["status"] != "completed" || record["conclusion"] != "success" || record["route"] != "remote" ||
			record["workflow"] != "ci.yml" || record["workflow_run_id"] != float64(27100000001) || record["url"] != "https://github.com/example/app/actions/runs/27100000001" ||
			record["run_id"] == "" || record["tree"] != j.git("rev-parse", sha+"^{tree}") {
			t.Errorf("the receipt: %v", record)
		}
		if record["preflight_digest"] != admitted || record["build_digest"] != nil || record["test_digest"] != nil {
			t.Errorf("remote receipt must bind only its local preflight: %v", record)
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
		letGo(t, hold)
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
		dir := stageDir(t, j.envBox, sha)
		path := filepath.Join(dir, "ci-"+sha+".json")
		earlierBytes := fileSHA(t, path)
		earlierID, _ := readResult(t, dir, "ci-"+sha)["run_id"].(string)
		if len(earlierBytes) != 64 || earlierID == "" {
			t.Fatal("fixture requires an earlier observed hosted attempt")
		}
		lastDispatch := func() (last string) {
			for _, call := range strings.Split(calls(), "\n") {
				if strings.Contains(call, "/dispatches") {
					last = call
				}
			}
			return last
		}
		for _, fault := range []string{"gh-dispatch-fails", "gh-no-run-id"} {
			off := flag(fault)
			before, seen := dispatches(), strings.Count(calls(), "/actions/runs/")
			doc := j.ask(2, "remote")
			off()
			id, _ := at(doc, "ci", "request_id").(string)
			why, _ := at(doc, "ci", "error").(string)
			last := lastDispatch()
			if doc["status"] != "refused" || id == "" || !strings.Contains(why, "verify request "+id+" before retrying") ||
				!strings.Contains(last, "inputs[request_id]="+id+" ") || dispatches() != before+1 || strings.Count(calls(), "/actions/runs/") != seen || fileSHA(t, path) != earlierBytes {
				t.Errorf("ambiguous %s lost its one dispatch identity or pretended known completion: %v; call=%q", fault, doc, last)
			}
		}
		before := dispatches()
		id := detached(t, j.envBox, "remote")
		j.say(0, "wait", id, "--timeout", "2400")
		success := readResult(t, dir, "ci-"+sha)
		request, _ := success["run_id"].(string)
		if request == "" || request == earlierID || !strings.Contains(lastDispatch(), "inputs[request_id]="+request+" ") ||
			success["workflow_run_attempt"] != float64(1) || success["conclusion"] != "success" || dispatches() != before+1 {
			t.Errorf("following acknowledged dispatch was not linked to its own successful attempt: %v", success)
		}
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
		read := strings.Count(calls(), "/actions/runs/")
		says("in_progress " + sha)
		going := j.start(j.repo, ci...)
		until(t, "CI watches after its local pair was persisted", func() bool { return strings.Count(calls(), "/actions/runs/") > read })
		dir := stageDir(t, j.envBox, sha)
		admitted := map[string]string{}
		for _, stage := range []string{"preflight", "build", "test"} {
			admitted[stage] = fileSHA(t, filepath.Join(dir, stage+".json"))
		}
		// The hosted observation no longer holds local workspace/receipt
		// leases. An ordinary real fixture build writes a new local pair.
		j.ask(0, "build", "--workspace", "ws")
		// That build can legitimately reuse the exact preflight bytes. Change
		// only whitespace in the disposable latest slot so Stage 1 retention
		// is exercised independently of newly authored Build/Test receipts.
		latest := filepath.Join(dir, "preflight.json")
		if err := os.WriteFile(latest, append([]byte(readText(t, latest)), '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, stage := range []string{"preflight", "build", "test"} {
			if fileSHA(t, filepath.Join(dir, stage+".json")) == admitted[stage] {
				t.Fatalf("fixture did not replace the admitted %s receipt", stage)
			}
		}
		says("completed " + sha + " success")
		going.passes("the originally dispatched attempt completed")
		var doc map[string]any
		if err := json.Unmarshal([]byte(going.out()), &doc); err != nil {
			t.Fatalf("CI JSON: %v: %q", err, going.out())
		}
		if doc["status"] != "pass" || at(doc, "ci", "conclusion") != "success" || dispatches() != before+2 {
			t.Errorf("gate ci: %v, %d dispatches", doc, dispatches()-before)
		}
		if strings.Contains(j.noted(), "package") {
			t.Errorf("CI ran a declared package step outside its local build/test contract: %s", j.noted())
		}
		for _, name := range []string{"preflight", "build", "test", "ci-" + sha} {
			if readResult(t, stageDir(t, j.envBox, sha), name)["commit"] != sha {
				t.Errorf("%s.json is not this commit's", name)
			}
		}
		receipt := readResult(t, dir, "ci-"+sha)
		for _, stage := range []string{"preflight", "build", "test"} {
			key, want := stage+"_digest", admitted[stage]
			if receipt[key] != want || doc[key] != want {
				t.Errorf("CI receipt does not bind the admitted %s bytes: stored %v, presented %v, want %s", stage, receipt[key], doc[key], want)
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
		failing := j.commit("a failing test")
		j.git("update-ref", "refs/remotes/origin/main", failing) // the local test must be reached after branch admission
		if doc := j.ask(1, "ci", "--workspace", "ws"); doc["status"] != "fail" || doc["ci"] != nil || dispatches() != before {
			t.Errorf("gate ci with a failing test: %v, %d dispatches", doc, dispatches()-before)
		}
	})
}

// Watchdog sent the tips of 12 branches to CI, and Gate refused the second until the first had ended on GitHub (25 December 2026).
func TestJourneyRemoteRunsSideBySide(t *testing.T) {
	j := newJourney(t)
	gh, callLog := j.installMockGH()
	j.git("remote", "add", "origin", "https://github.com/example/app.git")
	j.write("src.txt", "one\n")
	j.writeConfig(map[string]any{"checks": []map[string]any{check("ok", stepCmd("pass"))},
		"workspaces": []map[string]any{space("ws", map[string]any{"build": []string{stepCmd("pass")}, "tests": []string{stepCmd("pass")}})}, "ci": map[string]any{"workflow": "ci.yml"}})
	j.write(".github/workflows/ci.yml", startableWorkflow)
	_ = os.WriteFile(filepath.Join(gh, "gh-by-commit"), nil, 0o644)
	runOf := func(sha string) int64 { id, _ := strconv.ParseInt(sha[:8], 16, 64); return id + 1 } // as the stand-in numbers it
	says := func(sha, text string) {
		at := filepath.Join(gh, fmt.Sprintf("gh-run-%d", runOf(sha)))
		_ = os.WriteFile(at+".new", []byte(text), 0o644)
		until(t, "the run's state is told", func() bool { return os.Rename(at+".new", at) == nil })
	}
	sent := func(sha string) (n int) {
		for _, call := range strings.Split(readOr(callLog), "\n") {
			if strings.Contains(call, "/dispatches") && strings.Contains(call, "expected_sha]="+sha) {
				n++
			}
		}
		return n
	}
	watched := func(sha string) bool {
		return strings.Contains(readOr(callLog), fmt.Sprintf("/actions/runs/%d", runOf(sha)))
	}
	trees := 0
	ask := func(sha string) *run {
		trees++
		dir := filepath.Join(j.tmp, fmt.Sprintf("tree-%d", trees))
		j.git("worktree", "add", "-q", "--detach", dir, sha)
		return j.start(dir, "remote", "--json")
	}

	first := j.commit("one")
	j.write("src.txt", "two\n")
	second := j.commit("two")
	j.git("commit", "-q", "--allow-empty", "-m", "the same files as two")
	third := j.git("rev-parse", "HEAD")
	j.write("src.txt", "four\n")
	fourth := j.commit("four")

	// Publish the fixture refs before any reader starts. Rewriting the same
	// head for every request can truncate it during another request's read.
	for _, sha := range []string{first, second, third, fourth} {
		branch := "branch-" + sha
		j.git("update-ref", "refs/remotes/origin/"+branch, sha)
		if err := os.WriteFile(filepath.Join(gh, "gh-"+branch+"-head"), []byte(sha+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	ends := []struct {
		sha, conclusion string
		exit            int
		going           *run
	}{{first, "success", 0, nil}, {second, "failure", 1, nil}, {third, "cancelled", 2, nil}}
	// Different commits are watched at the same time. They start outside a step, whose end would stop them.
	for i := range ends {
		says(ends[i].sha, "in_progress "+ends[i].sha)
		ends[i].going = ask(ends[i].sha)
	}
	for _, e := range ends {
		until(t, "the run of "+e.sha+" is watched or has ended", func() bool {
			select {
			case <-e.going.ended:
				return true
			default:
				return watched(e.sha)
			}
		})
		if !watched(e.sha) {
			t.Fatalf("a run was not sent beside another commit's: %s%s", e.going.out(), e.going.err())
		}
	}

	j.step("of one commit asked for at the same moment, one is sent and the others name it", func(t *testing.T) {
		says(fourth, "in_progress "+fourth)
		var same []*run
		for range 5 {
			same = append(same, ask(fourth))
		}
		var going *run
		refused, named := 0, ""
		until(t, "all but one have ended", func() bool {
			refused, going = 0, nil
			for _, r := range same {
				select {
				case <-r.ended:
					refused++
				default:
					going = r
				}
			}
			return refused >= 4
		})
		until(t, "the one is watched", func() bool { return watched(fourth) })
		for _, r := range same {
			if r == going {
				continue
			}
			said := r.out() + r.err()
			id := cancelNamed.FindStringSubmatch(said)
			if r.ends() != 2 || !strings.Contains(said, "same-build") || id == nil || named != "" && named != id[1] {
				t.Errorf("a second run of a commit: %s", said)
			} else {
				named = id[1]
			}
		}
		if going == nil || sent(fourth) != 1 {
			t.Fatalf("%d of 5 were refused and %d were sent", refused, sent(fourth))
		}
		says(fourth, "completed "+fourth+" success")
		going.passes("the one that was sent")
		ask(fourth).passes("the same commit once its run has ended")
		if sent(fourth) != 2 {
			t.Errorf("asked for again it was sent %d times", sent(fourth))
		}
	})

	j.step("each run ends with its own result and keeps its own receipt", func(t *testing.T) {
		for i := len(ends) - 1; i >= 0; i-- { // not in the order they were asked for
			says(ends[i].sha, "completed "+ends[i].sha+" "+ends[i].conclusion)
		}
		ids := map[any]bool{}
		for _, e := range ends {
			code, doc := e.going.ends(), map[string]any{}
			_ = json.Unmarshal([]byte(e.going.out()), &doc)
			if code != e.exit || sent(e.sha) != 1 {
				t.Fatalf("%s ended with %d, want %d, and was sent %d times: %v %s", e.conclusion, code, e.exit, sent(e.sha), doc, e.going.err())
			}
			receipt := readResult(t, stageDir(t, j.envBox, e.sha), "ci-"+e.sha)
			for what, said := range map[string]any{"answer": doc["ci"], "receipt": receipt} {
				of, _ := said.(map[string]any)
				if of["commit"] != e.sha || of["conclusion"] != e.conclusion || of["workflow_run_id"] != float64(runOf(e.sha)) || of["run_id"] != receipt["run_id"] {
					t.Errorf("the %s of %s (%s) is another run's: %v", what, e.sha, e.conclusion, said)
				}
			}
			ids[receipt["run_id"]] = true
		}
		if len(ids) != len(ends) {
			t.Errorf("runs share an id: %v", ids)
		}
	})
}

// GitHub limited this account's requests while a run was watched, Gate gave up after five reads, and the run passed unseen (25 December 2026).
func TestJourneyAWatchedRunOutlastsALimit(t *testing.T) {
	j := newJourney(t)
	gh, callLog := j.installMockGH()
	j.git("remote", "add", "origin", "https://github.com/example/app.git")
	j.write("src.txt", "x\n")
	j.writeConfig(map[string]any{"checks": []map[string]any{check("ok", stepCmd("pass"))},
		"workspaces": []map[string]any{space("ws", map[string]any{"build": []string{stepCmd("pass")}, "tests": []string{stepCmd("pass")}})}, "ci": map[string]any{"workflow": "ci.yml"}})
	j.write(".github/workflows/ci.yml", startableWorkflow)
	sha := j.commit("a project with CI")
	_ = os.WriteFile(filepath.Join(gh, "gh-run"), []byte("completed "+sha+" success"), 0o644)
	next := func(answers ...string) { // what GitHub says to the next reads, before the run's own state
		for i, text := range answers {
			if err := os.WriteFile(filepath.Join(gh, fmt.Sprintf("gh-says-%02d", i)), []byte(strings.ReplaceAll(text, "\n", "\r\n")), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	count := func(what string) int { return strings.Count(readOr(callLog), what) }
	limit := func(headers string) string {
		return "HTTP/2.0 403 Forbidden\n" + headers + "\n" + `{"message":"API rate limit exceeded for user ID 1.","status":"403"}`
	}
	const denied = "HTTP/2.0 403 Forbidden\nX-Ratelimit-Remaining: 4000\n\n" + `{"message":"Resource not accessible by personal access token","status":"403"}`

	j.step("more refusals than Gate forgives a fault are waited out, and the run is sent once", func(t *testing.T) {
		soon := func() string {
			return fmt.Sprintf("X-Ratelimit-Remaining: 0\nX-Ratelimit-Reset: %d\n", time.Now().Unix())
		}
		next(limit("Retry-After: 1\n"), limit(soon()), limit("Retry-After: 0\nX-Ratelimit-Remaining: 0\nX-Ratelimit-Reset: 1\n"), limit(soon()), limit(soon()), limit(soon()), limit(soon()))
		sent, read := count("/dispatches"), count("/actions/runs/")
		going := j.start(j.repo, "remote", "--json")
		going.passes("a run watched through seven limits")
		if count("/dispatches") != sent+1 || count("/actions/runs/") != read+8 {
			t.Errorf("sent %d times and read %d times", count("/dispatches")-sent, count("/actions/runs/")-read)
		}
		contains(t, "what Gate says while it waits", going.err(), "GitHub limits requests", "/actions/runs/27100000001")
		if receipt := readResult(t, stageDir(t, j.envBox, sha), "ci-"+sha); receipt["conclusion"] != "success" || receipt["workflow_run_id"] != float64(27100000001) {
			t.Errorf("the receipt: %v", receipt)
		}
	})

	j.step("a refusal for want of a right is no limit, and names the run that was sent", func(t *testing.T) {
		next(denied, denied, denied, denied, denied)
		sent := count("/dispatches")
		code, doc := gateJSON(t, j.envBox, "remote", "--json")
		if code != 2 || doc["status"] != "refused" || at(doc, "ci", "workflow_run_id") != float64(27100000001) || !strings.Contains(fmt.Sprint(at(doc, "ci", "url")), "/actions/runs/27100000001") {
			t.Errorf("a denied read: exit %d, %v", code, doc)
		}
		contains(t, "why it stopped", fmt.Sprint(at(doc, "ci", "error")), "five times running", "not accessible")
		if count("/dispatches") != sent+1 {
			t.Errorf("sent %d times", count("/dispatches")-sent)
		}
	})

	j.step("a wait of an hour can be cancelled, and names the run", func(t *testing.T) {
		next(limit(fmt.Sprintf("X-Ratelimit-Remaining: 0\nX-Ratelimit-Reset: %d\n", time.Now().Add(time.Hour).Unix())))
		read := count("/actions/runs/")
		going := j.start(j.repo, "remote")
		until(t, "Gate waits for GitHub", func() bool { return strings.Contains(going.err(), "GitHub limits requests") })
		time.Sleep(2 * time.Second)
		if n := count("/actions/runs/") - read; n != 1 {
			t.Errorf("GitHub was asked %d times during the wait", n)
		}
		began := time.Now()
		j.say(0, "cancel", asked(t, j.home, j.repo))
		if code := going.ends(); code == 0 || time.Since(began) > 30*time.Second {
			t.Errorf("a cancelled wait: exit %d after %s", code, time.Since(began))
		}
		contains(t, "what a person is told", going.out(), "stopped watching run 27100000001", "the run is at https://github.com/example/app/actions/runs/27100000001")
	})
}
