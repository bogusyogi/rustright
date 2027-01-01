package main

import (
	"strings"
	"testing"
)

func TestCompletionEventIsRequestBoundDurableAndIdempotent(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	const request = "request-completion-fixture"
	receiptPath := p("results", "fixture", "tree", "ci-sha.json")
	receipt := M{"schema": "rustright.ci/1", "request_id": request, "run_id": request, "repo": "fixture", "commit": strings.Repeat("a", 40), "tree": strings.Repeat("b", 40), "route": "remote", "workflow": "ci.yml", "workflow_run_id": int64(42), "workflow_run_attempt": 1, "status": "completed", "conclusion": "success"}
	if err := writeJSON(receiptPath, receipt); err != nil {
		t.Fatal(err)
	}
	if err := publishCompletionEvent(receiptPath, receipt); err != nil {
		t.Fatal(err)
	}
	event := readJSON(completionEventFile(request))
	if str(event, "schema") != completionEventSchema || str(event, "request_id") != request || str(event, "status") != "pass" || event["terminal"] != true {
		t.Fatalf("event did not preserve durable request identity: %v", event)
	}
	firstID, firstDigest := str(event, "event_id"), str(event, "receipt_sha256")
	if err := publishCompletionEvent(receiptPath, receipt); err != nil {
		t.Fatal("same receipt must be idempotent: ", err)
	}
	event = readJSON(completionEventFile(request))
	if str(event, "event_id") != firstID || str(event, "receipt_sha256") != firstDigest {
		t.Fatalf("duplicate publish changed event identity: %v", event)
	}
	receipt["status"] = "failure"
	if err := writeJSON(receiptPath, receipt); err != nil {
		t.Fatal(err)
	}
	if err := publishCompletionEvent(receiptPath, receipt); err == nil || !strings.Contains(err.Error(), "conflicting completion event") {
		t.Fatalf("conflicting terminal receipt was accepted: %v", err)
	}
}

func TestCompletionPendingKeepsHostedIdentityAcrossWatcherStop(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	const request = "request-pending-fixture"
	if err := writeCompletionPending(request, M{"status": "submitted", "repo": "fixture", "commit": "abc", "tree": "def", "workflow": "ci.yml"}); err != nil {
		t.Fatal(err)
	}
	if err := writeCompletionPending(request, M{"status": "unobserved", "workflow_run_id": int64(12345678901), "workflow_run_attempt": 1}); err != nil {
		t.Fatal(err)
	}
	if err := writeCompletionPending(request, M{"status": "unobserved", "workflow_run_id": int64(12345678901)}); err != nil {
		t.Fatal(err)
	}
	pending := readJSON(completionPendingFile(request))
	if str(pending, "schema") != completionPendingSchema || str(pending, "request_id") != request || str(pending, "status") != "unobserved" || str(pending, "repo") != "fixture" || str(pending, "commit") != "abc" || pending["terminal"] == true || pending["workflow_run_id"] != float64(12345678901) {
		t.Fatalf("pending hosted identity was not recoverable: %v", pending)
	}
}

func TestRecoverEventAfterHostedReceiptBeforePublish(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	for _, id := range []string{"watch-one", "watch-two"} {
		if err := writeJSON(p("events", "links", id+".json"), M{"request_id": id + "-ci"}); err != nil {
			t.Fatal(err)
		}
		if err := repairCompletion(id, M{"status": "refused"}); err == nil || exists(completionEventFile(id)) {
			t.Fatal("watcher treated as hosted result")
		}
		ci := M{"schema": "rustright.ci/1", "request_id": id + "-ci", "commit": "same", "status": "completed", "conclusion": "success", "workflow_run_id": int64(12345678901), "workflow_run_attempt": 1}
		if err := writeJSON(p("events", "receipts", id+"-ci.json"), ci); err != nil {
			t.Fatal(err)
		}
		if err := repairCompletion(id, nil); err != nil {
			t.Fatal(err)
		}
		if ev := readJSON(completionEventFile(id + "-ci")); str(ev, "attempt_id") != "12345678901/1" || str(ev, "status") != "pass" {
			t.Fatalf("lost hosted result: %v", ev)
		}
	}
}

func TestHostedRecoveryKeepsFirstReceiptRepairsSlotAndFollowsWatch(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	id, watch := newID(), newID()
	ci := M{"schema": "rustright.ci/1", "request_id": id, "run_id": id, "repo_key": "fixture", "tree": "tree", "commit": "sha", "workflow_run_id": int64(12345678901), "workflow_run_attempt": 1, "status": "completed", "conclusion": "success", "url": "first"}
	path := p("events", "receipts", id+".json")
	if err := writeCompletionPending(id, M{"repo_key": "fixture", "tree": "tree", "commit": "sha"}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(path, ci); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(p("events", "links", watch+".json"), M{"request_id": id}); err != nil {
		t.Fatal(err)
	}
	if code := cmdStatus([]string{watch, "--json"}); code != exitOK {
		t.Fatalf("status %d", code)
	}
	slot := resultFile("fixture", "tree", "ci-sha")
	if str(readJSON(slot), "request_id") != id || !exists(completionEventFile(id)) {
		t.Fatal("did not repair interrupted publication")
	}
	ci["url"] = "different"
	if err := retainHosted(ci); err != nil || str(readJSON(path), "url") != "first" {
		t.Fatal("immutable receipt replaced", err)
	}
	if err := writeJSON(slot, M{"request_id": "later", "workflow_run_id": int64(12345678902)}); err != nil {
		t.Fatal(err)
	}
	if _, err := recoverHosted(id, readJSON(completionPendingFile(id))); err != nil || str(readJSON(slot), "request_id") != "later" {
		t.Fatal("replaced newer result", err)
	}
	if err := writeCompletionPending(id, M{"status": "unobserved"}); err == nil {
		t.Fatal("terminal request regressed")
	}
	ci["conclusion"] = "failure"
	if err := retainHosted(ci); err == nil {
		t.Fatal("conflicting verdict replaced first receipt")
	}
}

func TestLatestSlotDistinguishesRequestsWithEqualProviderID(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	ids := []string{"00000000000000000001-eeeeee", "00000000000000000002-aaaaaa"}
	for _, i := range []int{0, 1, 0} {
		ci := M{"request_id": ids[i], "repo_key": "repo", "tree": "tree", "commit": "sha", "workflow_run_id": float64(42), "status": "completed", "conclusion": []string{"failure", "success"}[i]}
		if err := restoreCISlot(ci); err != nil {
			t.Fatal(err)
		}
	}
	if result := readJSON(resultFile("repo", "tree", "ci-sha")); result["request_id"] != ids[1] || result["conclusion"] != "success" {
		t.Fatal(result)
	}
}

func TestDispatchRejectionIsDistinctFromLostAnswer(t *testing.T) {
	for _, ambiguous := range []string{"gh: HTTP 502 (the run may or may not have started)", "transport failed", "HTTP 404", "{}"} {
		if dispatchRejected(ambiguous) {
			t.Fatal("ambiguous response treated as terminal", ambiguous)
		}
	}
	if !dispatchRejected("gh: Validation Failed (HTTP 422)") || !dispatchRejected(`{"message":"Invalid"}gh: Validation Failed (HTTP 422)`) {
		t.Fatal("explicit refusal lost")
	}
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	id := newID()
	if code, _ := refusedDispatch(M{"request_id": id}, M{"route": "remote"}, "rejected"); code != exitUsage || readJSON(completionEventFile(id))["status"] != "refused" {
		t.Fatal("missing refusal")
	}
	if err := writeCompletionPending(id, M{"status": "watching"}); err == nil {
		t.Fatal("rejection was reopened")
	}
}

func TestHostedStatusPreservesDiagnosticRequester(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	const original = "codex:01234567-89ab-cdef-0123-456789abcdef"
	const observer = "fedcba98-7654-3210-fedc-ba9876543210"
	t.Setenv("CODEX_THREAD_ID", observer)
	for _, legacy := range []bool{false, true} {
		id, watch := newID(), newID()
		pending := M{"repo_key": "fixture", "tree": "tree", "commit": "sha"}
		if !legacy {
			pending["requester"] = original
		}
		if err := writeCompletionPending(id, pending); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(detachFile(watch), M{"run_id": watch, "requester": original}); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(p("events", "links", watch+".json"), M{"request_id": id}); err != nil {
			t.Fatal(err)
		}
		ci := M{"schema": "rustright.ci/1", "request_id": id, "run_id": id, "repo_key": "fixture", "tree": "tree", "commit": "sha", "workflow_run_id": int64(42), "workflow_run_attempt": 1, "status": "completed", "conclusion": "success"}
		path := p("events", "receipts", id+".json")
		if err := writeJSON(path, ci); err != nil {
			t.Fatal(err)
		}
		before := fileDigest(path)
		for _, label := range []string{watch, id} {
			code, got := captureCLIJSON(t, "status", label, "--json")
			want := original
			if legacy && label == id {
				want = "unknown" // no known link or diagnostic label for a legacy direct request
			}
			if code != exitOK || requesterOf(got) != want || fileDigest(path) != before || str(readJSON(completionEventFile(id)), "receipt_sha256") != before {
				t.Fatalf("status changed receipt or requester: legacy=%v label=%s got=%v", legacy, label, got)
			}
		}
		if !legacy {
			if err := writeCompletionPending(id, M{"terminal": true, "requester": "codex:" + observer}); err == nil {
				t.Fatal("original diagnostic requester was rebound")
			}
		}
	}
}
