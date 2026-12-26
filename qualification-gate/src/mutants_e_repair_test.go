package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The breaks below are the numbers of the unnoticed list (audit/unnoticed-1of3.md, commit 8a3dfa3); each test names the ones it turns red.

const mutantsSHA = "0123456789abcdef0123456789abcdef01234567"

// fakeGH puts a gh stand-in first on PATH for this test: it writes its words to the returned calls file, prints runs for a run list and
// answer for a dispatch, and exits with answerCode for a dispatch and 0 for a list, or runsCode for a list.
func fakeGH(t *testing.T, runs string, runsCode int, answer string, answerCode int) string {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls.txt")
	runsFile, answerFile := filepath.Join(dir, "runs.txt"), filepath.Join(dir, "answer.txt")
	if err := os.WriteFile(runsFile, []byte(runs), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(answerFile, []byte(answer), 0o644); err != nil {
		t.Fatal(err)
	}
	// Like gh, a call with -i prints the status line and headers first, each line ended CRLF, then an empty line (26 December 2026). A dispatch
	// is `api -i -X POST ...` and a list is `api -H ...`: -X tells them apart, wherever it stands. A URL holds "&", after which cmd would run
	// the rest as a command of its own, so no word of the call is echoed; the answer and the run list are typed from their files.
	writeFakeTool(t, dir, "gh",
		fmt.Sprintf("hdr=0; disp=0; for a in \"$@\"; do case \"$a\" in -i) hdr=1;; -X) disp=1;; esac; done\n"+
			"if [ $hdr = 1 ]; then printf 'HTTP/2.0 200 OK\\r\\nContent-Type: application/json\\r\\n\\r\\n'; fi\n"+
			"if [ $disp = 1 ]; then echo dispatches >> \"%s\"; cat \"%s\"; exit %d; fi\n"+
			"echo runs >> \"%s\"\ncat \"%s\"\nexit %d\n",
			calls, answerFile, answerCode, calls, runsFile, runsCode),
		fmt.Sprintf("@echo off\r\nset HDR=0\r\nset DISP=0\r\nif \"%%~2\"==\"-i\" set HDR=1\r\nif \"%%~3\"==\"-i\" set HDR=1\r\n"+
			"if \"%%~2\"==\"-X\" set DISP=1\r\nif \"%%~3\"==\"-X\" set DISP=1\r\n"+
			"if \"%%HDR%%\"==\"1\" (echo HTTP/2.0 200 OK& echo Content-Type: application/json& echo.)\r\n"+
			"if \"%%DISP%%\"==\"1\" goto dispatch\r\necho runs>>\"%s\"\r\ntype \"%s\"\r\nexit %d\r\n"+
			":dispatch\r\necho dispatches>>\"%s\"\r\ntype \"%s\"\r\nexit %d\r\n",
			calls, runsFile, runsCode, calls, answerFile, answerCode))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return calls
}

// ciStarts asks for the CI run of mutantsSHA with a start record (raw text, "" for none) and a GitHub as fakeGH answers it.
// It gives the record after the ask, the problem the ask gave, and the words GitHub was called with.
func ciStarts(t *testing.T, record, runs, answer string, answerCode int) (ciStart, string, string) {
	t.Helper()
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	calls := fakeGH(t, runs, 0, answer, answerCode)
	r := &stageRun{sha: mutantsSHA, tree: "tree1", rkey: "rk1"}
	if record != "" {
		if err := writeBytes(startFile(r), []byte(record)); err != nil {
			t.Fatal(err)
		}
	}
	start, problem := r.startRun("o/r", "ci.yml", "main")
	raw, _ := os.ReadFile(calls)
	return start, problem, string(raw)
}

// postingRecord is an earlier attempt whose answer is unknown: it has a request id and no run yet.
func postingRecord(t *testing.T) string {
	t.Helper()
	raw, err := json.Marshal(ciStart{Schema: "rustright.ci-start/1", Commit: mutantsSHA, Tree: "tree1", Workflow: "ci.yml", RequestID: "req1", Attempt: 1, State: "posting"})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// runList is the answer of GitHub's run list: one run of mutantsSHA with the given id, title and status.
func runList(id int64, title, status string) string {
	return fmt.Sprintf(`{"workflow_runs":[{"id":%d,"head_sha":%q,"display_title":%q,"status":%q}]}`, id, mutantsSHA, title, status)
}

// stderrOfE is what the function prints to standard error.
func stderrOfE(t *testing.T, run func()) string {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = write
	done := make(chan string)
	go func() {
		raw, _ := io.ReadAll(read)
		done <- string(raw)
	}()
	run()
	os.Stderr = saved
	_ = write.Close()
	return <-done
}

// Breaks 115: the limit that cannot be read names its job. The break names no job, so the message reads "the job  has".
func TestMutantsCIPolicyNamesTheJobWhoseLimitIsUnread(t *testing.T) {
	wf := "name: ci\non:\n  workflow_dispatch:\njobs:\n  build:\n    runs-on: ubuntu-latest\n    timeout-minutes: ${{ vars.T }}\n    steps:\n      - run: echo hi\n"
	if got := ciPolicy(wf); !strings.Contains(got, "the job build has a time limit the gate cannot read") {
		t.Errorf("a job whose limit cannot be read is not named: %q", got)
	}
}

// Break 118: a run that is queued is live (a run waiting for a runner is not ended).
func TestMutantsQueuedRunIsLive(t *testing.T) {
	for _, status := range []string{"queued", "in_progress", "waiting", "requested", "pending"} {
		if !liveStatus[status] {
			t.Errorf("a %s run is not live", status)
		}
	}
	if liveStatus["completed"] {
		t.Errorf("a completed run is live")
	}
}

// Break 121: a run list that cannot be read is no run, and says why. The break returns 1, which the look would take for a run.
func TestMutantsRunListThatCannotBeReadIsNoRun(t *testing.T) {
	fakeGH(t, "", 1, "", 0)
	id, err := newestRun("o/r", "ci.yml", mutantsSHA, func(_, _ string) bool { return true })
	if id != 0 || err == nil {
		t.Errorf("an unreadable run list gave run %d and error %v, want no run and an error", id, err)
	}
}

// Break 124: the newest run of this commit is the one taken, and a run of another commit is not. The break takes the other commit's run.
func TestMutantsNewestRunIsTheRunOfThisCommit(t *testing.T) {
	other := `{"id":22,"head_sha":"ffffffffffffffffffffffffffffffffffffffff","display_title":"b","status":"queued"}`
	mine := fmt.Sprintf(`{"id":11,"head_sha":%q,"display_title":"b","status":"queued"}`, mutantsSHA)
	fakeGH(t, `{"workflow_runs":[`+other+`,`+mine+`]}`, 0, "", 0)
	id, err := newestRun("o/r", "ci.yml", mutantsSHA, func(_, _ string) bool { return true })
	if err != nil || id != 11 {
		t.Errorf("the run of this commit is %d (error %v), want 11", id, err)
	}
}

// Break 127: a stopped step does not look again. The break keeps looking until the time is up.
func TestMutantsPollRunStopsAtOneLookWhenStopped(t *testing.T) {
	stopping.Store(true)
	defer stopping.Store(false)
	looks := 0
	id, _ := pollRun(func() (int64, error) {
		looks++
		return 0, nil
	})
	if id != 0 || looks != 1 {
		t.Errorf("a stopped look ran %d times and gave %d, want once and no run", looks, id)
	}
}

// Break 130: with no start record, GitHub's runs are not looked for by state; the request is posted. The break looks first.
func TestMutantsCIStartWithoutRecordDoesNotLookAtRuns(t *testing.T) {
	_, problem, calls := ciStarts(t, "", `{"workflow_runs":[]}`, `{"workflow_run_id": 7}`, 0)
	if problem != "" || strings.Contains(calls, "runs") {
		t.Errorf("with no record the runs were looked at (%q), or the request failed: %q", calls, problem)
	}
}

// Break 133: a record that cannot be read and is bound to a live run is bound as attempt 1, not 2.
func TestMutantsCIStartBindsALiveRunAsAttemptOne(t *testing.T) {
	start, problem, _ := ciStarts(t, "not json", runList(9, "x", "queued"), `{}`, 0)
	if problem != "" || start.WorkflowRunID != 9 || start.Attempt != 1 {
		t.Errorf("a live run was bound as %+v (problem %q), want run 9 at attempt 1", start, problem)
	}
}

// Break 136: a record that cannot be read, with no live run of this commit, says so on standard error before a new request is posted.
func TestMutantsCIStartSaysWhenItPostsANewRequest(t *testing.T) {
	var start ciStart
	var problem string
	text := stderrOfE(t, func() {
		start, problem, _ = ciStarts(t, "not json", `{"workflow_runs":[]}`, `{"workflow_run_id": 7}`, 0)
	})
	if problem != "" || start.WorkflowRunID != 7 || !strings.Contains(text, "GitHub shows no live run of this commit") {
		t.Errorf("no word that the record was replaced (%q), problem %q, run %d", text, problem, start.WorkflowRunID)
	}
}

// Break 139: an attempt whose run is found is bound to that run, and not sent again. The break does not bind run 1.
func TestMutantsCIStartBindsARunWithIdOne(t *testing.T) {
	start, problem, calls := ciStarts(t, postingRecord(t), runList(1, "req1", "completed"), `{"workflow_run_id": 8}`, 0)
	if problem != "" || start.WorkflowRunID != 1 || strings.Contains(calls, "dispatches") {
		t.Errorf("an attempt with run 1 gave %+v (problem %q) and calls %q", start, problem, calls)
	}
}

// Break 142: an attempt that is posted is not sent again. The break sends it again.
func TestMutantsCIStartPostedAttemptIsNotSentAgain(t *testing.T) {
	start, problem, calls := ciStarts(t, postingRecord(t), runList(5, "req1", "completed"), `{"workflow_run_id": 8}`, 0)
	if problem != "" || start.WorkflowRunID != 5 || strings.Contains(calls, "dispatches") {
		t.Errorf("a posted attempt was sent again: %+v (problem %q), calls %q", start, problem, calls)
	}
}

// Break 145: an answer GitHub gave with a success code is not a refusal. The break reads it as one.
func TestMutantsSuccessfulAnswerIsNotARefusal(t *testing.T) {
	_, problem, _ := ciStarts(t, "", `{"workflow_runs":[]}`, "not json", 0)
	if strings.Contains(problem, "refused") {
		t.Errorf("an answer with a success code is called a refusal: %q", problem)
	}
}

// Break 148: a posted request is recorded, and no error is given for it. The break reports an error when the record is written.
func TestMutantsPostedRequestIsRecordedWithoutError(t *testing.T) {
	start, problem, _ := ciStarts(t, "", `{"workflow_runs":[]}`, `{"workflow_run_id": 7}`, 0)
	if problem != "" || start.WorkflowRunID != 7 {
		t.Errorf("a posted request gave %+v and problem %q, want run 7 and no problem", start, problem)
	}
}

// Break 181 (pipeline.go:65): a repository whose tags are read gives the digest of its tags, with no error.
func TestMutantsTagsOfAGoodRepositoryGiveADigest(t *testing.T) {
	r := newRepo(t)
	r.write("src.txt", "x\n")
	sha := r.commit()
	ws := &Workspace{ID: "core", Dir: ".", Reads: []string{"src.txt"}, B: []Step{{Cmd: "git describe --tags"}}}
	digest, err := workspaceTagsDigest(r.dir, sha, ws)
	if err != nil || digest == "" {
		t.Errorf("the tags of a good repository gave %q and error %v", digest, err)
	}
}

// Breaks 187 (run.go:104): a line is written to the steps file, and a file that cannot be opened is an error. The first break writes nothing;
// the second panics on a closed file.
func TestMutantsRecordLineWritesOrSaysWhy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "steps.txt")
	if err := recordLine(path, "pending"); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(path); string(raw) != "pending\n" {
		t.Errorf("the steps file holds %q, want the line", raw)
	}
	if err := recordLine(filepath.Join(t.TempDir(), "absent", "steps.txt"), "pending"); err == nil {
		t.Errorf("a line that cannot be written gave no error")
	}
}

// Break 190 (run.go:138): a command that is not plain words is refused with exit 127, and the log says why.
func TestMutantsUnplainCommandIs127(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "log.txt")
	code, _, _ := runLogged(`echo "unbalanced`, true, t.TempDir(), Env{"PATH": os.Getenv("PATH")}, logPath, 30)
	raw, _ := os.ReadFile(logPath)
	if code != 127 || !strings.Contains(string(raw), "not plain words") {
		t.Errorf("an unplain command gave exit %d and log %q, want 127 and the reason", code, raw)
	}
}

// Breaks 193 and 196 (run.go:151 and :159): a step whose owner record cannot be written does not start, and says so in its log; a step whose
// program cannot be started exits 127. Breaks 196 is the second; the first removes the message.
func TestMutantsStepThatCannotStartIs127AndSaysWhy(t *testing.T) {
	saved := stepsFile
	defer func() { stepsFile = saved }()
	stepsFile = filepath.Join(t.TempDir(), "absent", "steps.txt")
	logPath := filepath.Join(t.TempDir(), "log.txt")
	code, _, _ := runLogged("echo hi", false, t.TempDir(), Env{"PATH": os.Getenv("PATH")}, logPath, 30)
	raw, _ := os.ReadFile(logPath)
	if code != machineFaultB || !strings.Contains(string(raw), "could not start: the step's owner record could not be written") { // the disk's fault, not a missing program (run.go:155, 26 December 2026)
		t.Errorf("a step without its owner record gave exit %d and log %q", code, raw)
	}
	stepsFile = ""
	code, _, _ = runLogged("no-such-program-for-gate-test --x", true, t.TempDir(), Env{"PATH": os.Getenv("PATH")}, logPath, 30)
	raw, _ = os.ReadFile(logPath)
	if code != 127 || !strings.Contains(string(raw), "could not start") {
		t.Errorf("a program that cannot be started gave exit %d and log %q, want 127 and the reason", code, raw)
	}
}

// Break 313 (testexe.go:333): the ignored tests of a Rust log are counted as ignored. The break counts the filtered ones instead, and a log
// where only ignored tests were left out has nothing left out.
func TestMutantsIgnoredTestsAreCounted(t *testing.T) {
	log := "test result: ok. 0 passed; 0 failed; 2 ignored; 0 measured; 0 filtered out\n"
	if problem, _ := testsRan(log); problem == "" {
		t.Errorf("two ignored tests and none ran passed as a step: they are left out and none ran")
	}
}

// Break 175 (lints.go:44): the first crate's plan decides whether it joins the lint. The break reads a second plan step, which a crate with
// one step does not have.
func TestMutantsJointLintReadsTheFirstPlanStep(t *testing.T) {
	r := newRepo(t)
	r.write("src.txt", "x\n")
	sha := r.commit()
	cfg, err := parseConfig(`{"checks": [{"id": "a", "cmd": "x"}], "workspaces": [{"id": "core", "dir": ".", "reads": ["src.txt"], `+
		`"b": ["cargo clippy -p core --all-targets --no-deps --locked --release -- -D warnings"]}]}`, "plan.json")
	if err != nil {
		t.Fatal(err)
	}
	run := &stageRun{repo: r.dir, sha: sha, cfg: cfg}
	jobs := []M{{}}
	run.lintTogether("build", []*Workspace{&cfg.Workspaces[0]}, jobs)
	if jobs[0]["lint_with"] == nil {
		t.Errorf("a crate with one lint step did not join the joint lint")
	}
}
