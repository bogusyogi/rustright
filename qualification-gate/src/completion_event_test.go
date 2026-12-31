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
