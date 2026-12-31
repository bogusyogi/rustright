package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// A terminal Gate receipt and its completion event are one request's durable
// hand-off.  The event is an idempotent outbox record: consumers may read it
// again after a restart, but may not infer completion from a watcher process.
const (
	completionEventSchema   = "rustright.gate.completion-event/1"
	completionPendingSchema = "rustright.gate.completion-pending/1"
)

func completionRequestID(receipt M) string {
	return either(str(receipt, "request_id") != "", str(receipt, "request_id"), str(receipt, "run_id"))
}

func completionEventFile(requestID string) string {
	return p("events", "completion", requestID+".json")
}

func completionPendingFile(requestID string) string {
	return p("events", "pending", requestID+".json")
}

func terminalCompletionStatus(receipt M) string {
	status := strings.ToLower(strings.TrimSpace(either(str(receipt, "status") != "", str(receipt, "status"), str(receipt, "state"))))
	if status == "completed" || status == "complete" || status == "terminal" {
		status = strings.ToLower(strings.TrimSpace(str(receipt, "conclusion")))
	}
	switch status {
	case "pass", "passed", "success", "succeeded":
		return "pass"
	case "fail", "failed", "failure", "timed_out", "startup_failure", "action_required":
		return "fail"
	case "cancel", "cancelled", "canceled":
		return "cancelled"
	case "interrupt", "interrupted":
		return "interrupted"
	case "unknown":
		return "unknown"
	case "changed", "refused", "superseded":
		return status
	default:
		return "unknown"
	}
}

func completionEvent(receiptPath string, receipt M) (M, error) {
	requestID := completionRequestID(receipt)
	if requestID == "" || strings.ContainsAny(requestID, `/\\`) || requestID == "." || requestID == ".." {
		return nil, fmt.Errorf("terminal receipt has no safe request identity")
	}
	status := terminalCompletionStatus(receipt)
	if status == "unknown" && str(receipt, "status") != "completed" && str(receipt, "status") != "unknown" {
		return nil, fmt.Errorf("running receipt is not terminal")
	}
	digest := fileDigest(receiptPath)
	if digest == "" {
		return nil, fmt.Errorf("terminal receipt %s cannot be read back", receiptPath)
	}
	var persisted M
	raw := readJSONInto(receiptPath, &persisted)
	if raw == nil || sha256Hex(raw) != digest || sha256Hex(encodeJSON(receipt)) != digest {
		return nil, fmt.Errorf("terminal receipt %s changed before completion event publication", receiptPath)
	}
	eventID := sha256Hex([]byte(requestID + "\x00" + digest))
	event := M{
		"schema":         completionEventSchema,
		"event_id":       eventID,
		"request_id":     requestID,
		"status":         status,
		"terminal":       true,
		"receipt_ref":    receiptPath,
		"receipt_sha256": digest,
		"emitted_at":     time.Now().UTC().Format(time.RFC3339),
	}
	for _, key := range []string{"repo", "repo_key", "commit", "tree", "route", "source", "target", "conclusion", "workflow", "workflow_run_id", "workflow_run_attempt", "attempt_id", "origin"} {
		if value, ok := receipt[key]; ok && value != nil && value != "" {
			event[key] = value
		}
	}
	if event["repo"] == nil {
		event["repo"] = receipt["repo_key"]
	}
	if event["attempt_id"] == nil && receipt["workflow_run_id"] != nil {
		event["attempt_id"] = strings.TrimSpace(string(encodeJSON(receipt["workflow_run_id"]))) + "/" + strings.TrimSpace(string(encodeJSON(either(receipt["workflow_run_attempt"] != nil, receipt["workflow_run_attempt"], 1))))
	}
	return event, nil
}

// publishCompletionEvent publishes after the receipt has been atomically
// written. An existing event is accepted only when it is the same event;
// conflicting attempts remain a hard failure for the caller.
func publishCompletionEvent(receiptPath string, receipt M) error {
	event, err := completionEvent(receiptPath, receipt)
	if err != nil {
		return err
	}
	path := completionEventFile(str(event, "request_id"))
	lock := &OsLock{path: path + ".lock"}
	if !lock.acquire() {
		return fmt.Errorf("completion publication busy for %s", str(event, "request_id"))
	}
	defer lock.release()
	if exists(path) {
		old := readJSON(path)
		if old == nil {
			return fmt.Errorf("completion event %s is unreadable", path)
		}
		if str(old, "schema") != completionEventSchema || str(old, "event_id") != str(event, "event_id") || str(old, "receipt_sha256") != str(event, "receipt_sha256") {
			return fmt.Errorf("conflicting completion event for request %s", str(event, "request_id"))
		}
		return nil
	}
	if err := writeJSON(path, event); err != nil {
		return err
	}
	readback := readJSON(path)
	if str(readback, "schema") != completionEventSchema || str(readback, "event_id") != str(event, "event_id") || str(readback, "receipt_sha256") != str(event, "receipt_sha256") {
		return fmt.Errorf("completion event %s failed readback", path)
	}
	return nil
}

func completionPending(requestID string, values M) (M, error) {
	if requestID == "" || strings.ContainsAny(requestID, `/\\`) {
		return nil, fmt.Errorf("pending request has no safe request identity")
	}
	pending := M{"schema": completionPendingSchema, "request_id": requestID, "terminal": false, "updated_at": time.Now().UTC().Format(time.RFC3339)}
	for key, value := range values {
		if key != "schema" && key != "request_id" && value != nil {
			pending[key] = value
		}
	}
	return pending, nil
}

func writeCompletionPending(requestID string, values M) error {
	pending, err := completionPending(requestID, values)
	if err != nil {
		return err
	}
	path := completionPendingFile(requestID)
	if exists(path) {
		prior := readJSON(path)
		if str(prior, "request_id") != requestID || str(prior, "schema") != completionPendingSchema {
			return fmt.Errorf("invalid prior hosted request")
		}
		if prior["terminal"] == true && pending["terminal"] != true {
			return fmt.Errorf("terminal request cannot return to pending")
		}
		for _, key := range []string{"repo", "repo_key", "commit", "tree", "route", "workflow", "workflow_run_id", "workflow_run_attempt", "source", "target"} {
			if pending[key] != nil && prior[key] != nil && string(encodeJSON(prior[key])) != string(encodeJSON(pending[key])) {
				return fmt.Errorf("attempted to rebind hosted %s", key)
			}
		}
		for k, v := range prior {
			if _, ok := pending[k]; !ok {
				pending[k] = v
			}
		}
	}
	if err := writeJSON(path, pending); err != nil {
		return err
	}
	readback := readJSON(path)
	if str(readback, "schema") != completionPendingSchema || str(readback, "request_id") != requestID {
		return fmt.Errorf("pending completion %s failed readback", filepath.Base(path))
	}
	return nil
}

// A workflow may outlive its watcher. An interrupted watch is never a
// terminal observation of the hosted run. Re-observation repairs a lost
// publication using only the immutable receipt for that request.
func repairCompletion(id string, rec M) error {
	if hosted := str(readJSON(p("events", "links", id+".json")), "request_id"); hosted != "" {
		if strings.ContainsAny(hosted, `/\`) {
			return fmt.Errorf("invalid hosted request")
		}
		return finishHostedCompletion(hosted)
	}
	if str(rec, "run_id") != id || completionRequestID(rec) != id {
		return fmt.Errorf("mismatched local receipt")
	}
	path := p("events", "receipts", id+".json")
	if !exists(path) {
		if err := writeJSON(path, rec); err != nil {
			return err
		}
	}
	return publishCompletionEvent(path, rec)
}

func finishHostedCompletion(id string) error {
	path := p("events", "receipts", id+".json")
	ci := readJSON(path)
	if ci == nil {
		return fmt.Errorf("hosted request %s has no recorded terminal receipt", id)
	}
	if str(ci, "schema") != "rustright.ci/1" || str(ci, "request_id") != id || str(ci, "status") != "completed" {
		return fmt.Errorf("invalid hosted receipt")
	}
	if err := publishCompletionEvent(path, ci); err != nil {
		return err
	}
	return writeCompletionPending(id, M{"status": "completed", "terminal": true, "conclusion": ci["conclusion"], "receipt_ref": path})
}
