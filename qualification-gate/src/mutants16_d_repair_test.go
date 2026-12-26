package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The breaks of audit/unnoticed-16-D.md (commit a4327a8 numbers). The rest are named by the tests that already turn them red:
// mutants_e_repair_test.go and e2e/p054_repair_test.go. These tests turn red the breaks that no test named. A stop makes one look
// and no more, so the tests that stop an ask wait for nothing.

// Break 156: the trigger named for a workflow that starts on something besides dispatch is the first in order, every time.
func TestMutants16DCIPolicyNamesTheFirstOtherTrigger(t *testing.T) {
	wf := "name: ci\non:\n  workflow_dispatch:\n  push:\n  schedule:\n    - cron: '0 0 * * *'\njobs:\n  run:\n    runs-on: ubuntu-latest\n    timeout-minutes: 5\n    steps: []\n"
	for i := 0; i < 50; i++ {
		if got := ciPolicy(wf); !strings.Contains(got, "it also starts on push") {
			t.Fatalf("call %d named %q, want push, the first of push and schedule", i, got)
		}
	}
}

// Breaks 165 and 168: a run list that exits with a failure is no list, even when its text reads as one, and a list that is not JSON is no run.
func TestMutants16DRunListThatFailsOrIsNotJSONIsNoRun(t *testing.T) {
	keep := func(_, _ string) bool { return true }
	fakeGH(t, runList(5, "b", "queued"), 1, "", 0)
	if id, err := newestRun("o/r", "ci.yml", mutantsSHA, keep); id != 0 || err == nil {
		t.Errorf("a run list that exits 1 gave run %d and error %v, want no run and an error", id, err)
	}
	fakeGH(t, "not json", 0, "", 0)
	if id, err := newestRun("o/r", "ci.yml", mutantsSHA, keep); id != 0 || err == nil {
		t.Errorf("a run list that is not JSON gave run %d and error %v, want no run and an error", id, err)
	}
}

// Breaks 161 and 162: an attempt is settling for two minutes after it was posted, and an attempt with a readable time is judged by it.
func TestMutants16DSettlingLastsTwoMinutesAfterThePost(t *testing.T) {
	at := func(ago time.Duration) ciStart {
		return ciStart{Posted: time.Now().Add(-ago).UTC().Format(time.RFC3339Nano)}
	}
	if !settling(at(0)) || !settling(at(time.Minute)) {
		t.Errorf("an attempt posted within two minutes is not settling")
	}
	if settling(at(150 * time.Second)) {
		t.Errorf("an attempt posted two and a half minutes ago is still settling")
	}
}

// Breaks 176 and 183: when GitHub's runs cannot be read, an unreadable record is not replaced and an unknown attempt is not sent again.
func TestMutants16DUnreadRunsStopTheAskWithoutPosting(t *testing.T) {
	stopping.Store(true)
	t.Cleanup(func() { stopping.Store(false) })
	savedEnd := endOnStop
	endOnStop = false
	t.Cleanup(func() { endOnStop = savedEnd })
	_, problem, calls := ciStarts(t, "not json", "garbage", `{"workflow_run_id": 7}`, 0)
	if !strings.Contains(problem, "could not be read either") || strings.Contains(calls, "dispatches") {
		t.Errorf("an unreadable record with unreadable runs gave %q and calls %q, want the ask stopped and nothing sent", problem, calls)
	}
	_, problem, calls = ciStarts(t, postingRecord(t), "garbage", `{"workflow_run_id": 7}`, 0)
	if !strings.Contains(problem, "could not be read, so whether") || strings.Contains(calls, "dispatches") {
		t.Errorf("an unknown attempt with unreadable runs gave %q and calls %q, want the ask stopped and nothing sent", problem, calls)
	}
}

// Breaks 177 and 180: a record that cannot be read is bound to a live run of its commit when that run is number 1, and the binding is said on standard error.
func TestMutants16DLiveRunOfAnUnreadableRecordIsBoundAndSaid(t *testing.T) {
	var start ciStart
	var problem, calls string
	text := stderrOfE(t, func() {
		start, problem, calls = ciStarts(t, "not json", runList(1, "x", "queued"), `{"workflow_run_id": 8}`, 0)
	})
	if problem != "" || start.WorkflowRunID != 1 || strings.Contains(calls, "dispatches") {
		t.Errorf("a live run numbered 1 gave %+v and problem %q, and calls %q; want run 1 bound and nothing sent", start, problem, calls)
	}
	if !strings.Contains(text, "GitHub shows run 1 of this commit live") {
		t.Errorf("the binding of run 1 is not said on standard error: %q", text)
	}
}

// Break 186: a posted attempt that names its run is taken as it stands and is not sent again.
func TestMutants16DPostedAttemptNamingItsRunIsNotSentAgain(t *testing.T) {
	raw, err := json.Marshal(ciStart{Schema: "rustright.ci-start/1", Commit: mutantsSHA, Tree: "tree1", Workflow: "ci.yml", RequestID: "req1", Attempt: 1, State: "posted", WorkflowRunID: 7})
	if err != nil {
		t.Fatal(err)
	}
	start, problem, calls := ciStarts(t, string(raw), `{"workflow_runs":[]}`, `{"workflow_run_id": 8}`, 0)
	if problem != "" || start.WorkflowRunID != 7 || strings.Contains(calls, "dispatches") {
		t.Errorf("a posted attempt naming run 7 gave %+v and problem %q, and calls %q; want run 7 and nothing sent", start, problem, calls)
	}
}

// Break 190: an answer with a success code and no run id is not a refusal: GitHub's runs are looked for first. The look is stopped at once.
func TestMutants16DAnswerWithoutARunIdIsNotARefusal(t *testing.T) {
	stopping.Store(true)
	t.Cleanup(func() { stopping.Store(false) })
	savedEnd := endOnStop
	endOnStop = false
	t.Cleanup(func() { endOnStop = savedEnd })
	_, problem, calls := ciStarts(t, "", `{"workflow_runs":[]}`, "{}", 0)
	if strings.Contains(problem, "refused") || !strings.Contains(calls, "runs") || !strings.Contains(problem, "stopped while GitHub's answer to the dispatch was looked into") {
		t.Errorf("an answer with a success code and no run id gave problem %q and calls %q; want the runs looked for, not a refusal", problem, calls)
	}
}

// Break 174: a 4xx answer is a refusal, and a 5xx answer is not.
func TestMutants16DA4xxAnswerIsARefusal(t *testing.T) {
	if !refusedByGitHub("gh: Validation Failed (HTTP 422)") || !refusedByGitHub("HTTP/2.0 403 Forbidden") {
		t.Errorf("a 4xx answer is not a refusal")
	}
	if refusedByGitHub("gh: HTTP 502 (the run was started)") {
		t.Errorf("a 5xx answer is called a refusal")
	}
}

// The dispatch answer is read with its head whether the lines end CRLF, as gh prints them, or LF: the body is the run's JSON either way.
func TestMutants16DDispatchAnswerIsReadWithItsHeadCRLFOrLF(t *testing.T) {
	const body = `{"workflow_run_id": 7}`
	for _, answer := range []string{
		"HTTP/2.0 200 OK\r\nContent-Type: application/json\r\n\r\n" + body,
		"HTTP/2.0 200 OK\nContent-Type: application/json\n\n" + body,
	} {
		if got := dispatchBody(answer); got != body {
			t.Errorf("the body of %q is %q, want %q", answer, got, body)
		}
	}
}
