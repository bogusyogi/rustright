package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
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
	if !acquireSoon(lock) {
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
	lock := &OsLock{path: path + ".lock"}
	if !acquireSoon(lock) {
		return fmt.Errorf("pending state busy for %s", requestID)
	}
	defer lock.release()
	if exists(path) {
		prior := readJSON(path)
		if str(prior, "request_id") != requestID || str(prior, "schema") != completionPendingSchema {
			return fmt.Errorf("invalid prior hosted request")
		}
		if prior["terminal"] == true && pending["terminal"] != true {
			return fmt.Errorf("terminal request cannot return to pending")
		}
		for _, key := range []string{"repo", "repo_key", "commit", "tree", "route", "workflow", "workflow_run_id", "workflow_run_attempt", "source", "target", "requester"} {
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

// Serialize watcher and recovery writers. Keep the first immutable receipt,
// even if the provider later spells an otherwise equivalent URL differently.
func retainHosted(ci M) error {
	id := str(ci, "request_id")
	path := p("events", "receipts", id+".json")
	lock := &OsLock{path: path + ".lock"}
	if !acquireSoon(lock) {
		return fmt.Errorf("receipt busy for %s", id)
	}
	defer lock.release()
	if exists(path) {
		old := readJSON(path)
		for _, key := range []string{"request_id", "repo_key", "commit", "tree", "route", "workflow_run_id", "workflow_run_attempt", "status", "conclusion"} {
			if string(encodeJSON(old[key])) != string(encodeJSON(ci[key])) {
				return fmt.Errorf("conflicting hosted %s", key)
			}
		}
	} else if err := writeJSON(path, ci); err != nil {
		return err
	}
	return finishHostedCompletion(id)
}

func restoreCISlot(ci M) error {
	repo, tree, commit := str(ci, "repo_key"), str(ci, "tree"), str(ci, "commit")
	if repo == "" || tree == "" || str(ci, "status") != "completed" {
		return nil
	}
	for _, v := range []string{repo, tree, commit} {
		if v == "" || v == "." || v == ".." || strings.ContainsAny(v, `/\:`) {
			return fmt.Errorf("invalid CI result key")
		}
	}
	slot := resultFile(repo, tree, "ci-"+commit)
	lock := &OsLock{path: slot + ".lock"}
	if !acquireSoon(lock) {
		return fmt.Errorf("CI slot busy")
	}
	defer lock.release()
	if exists(slot) {
		old := readJSON(slot)
		previous, valid := num(old, "workflow_run_id")
		current, ok := num(ci, "workflow_run_id")
		if !valid || !ok {
			return fmt.Errorf("CI slot lacks provider identity")
		}
		if previous > current || previous == current && completionRequestID(old) >= completionRequestID(ci) {
			return nil
		}
	}
	return writeJSON(slot, ci)
}

type notificationError struct{ error }

// Only an explicit client rejection from gh proves this dispatch was refused.
// An interrupted command, server error or malformed reply remains unresolved.
func dispatchRejected(answer string) bool {
	return regexp.MustCompile(`(?m)(?:^|\})gh: (?:[^\r\n]*\(HTTP (?:400|401|403|404|405|422|429)\)|HTTP (?:400|401|403|404|405|422|429))\s*$`).MatchString(answer)
}

func refusedDispatch(sent, pending M, why string) (int, M) {
	pending["schema"], pending["request_id"], pending["run_id"], pending["status"], pending["conclusion"] = "rustright.ci/1", sent["request_id"], sent["request_id"], "refused", "refused"
	if err := retainHosted(pending); err != nil {
		eprint("gate: " + err.Error())
	}
	sent["status"], sent["error"] = "refused", why
	return exitUsage, sent
}

func finishHostedCompletion(id string) error {
	path := p("events", "receipts", id+".json")
	ci := readJSON(path)
	if ci == nil {
		return fmt.Errorf("hosted request %s has no recorded terminal receipt", id)
	}
	if str(ci, "schema") != "rustright.ci/1" || str(ci, "request_id") != id || (str(ci, "status") != "completed" && str(ci, "status") != "refused") {
		return fmt.Errorf("invalid hosted receipt")
	}
	if err := restoreCISlot(ci); err != nil {
		return err
	}
	if err := publishCompletionEvent(path, ci); err != nil {
		return notificationError{err}
	}
	if err := writeCompletionPending(id, M{"status": ci["status"], "terminal": true, "conclusion": ci["conclusion"], "receipt_ref": path}); err != nil {
		return notificationError{err}
	}
	return nil
}

// recoverHosted performs read-back only. An empty or ambiguous match cannot
// become success, and the dispatch endpoint is never called on this path.
func recoverHosted(id string, pending M) (M, error) {
	if str(pending, "request_id") != id || str(pending, "schema") != completionPendingSchema || !regexp.MustCompile("^[0-9]{20}-[0-9a-f]{6}$").MatchString(id) {
		return nil, fmt.Errorf("invalid pending identity")
	}
	path := p("events", "receipts", id+".json")
	if exists(path) {
		ci := readJSON(path)
		if str(ci, "schema") != "rustright.ci/1" || str(ci, "request_id") != id {
			return nil, fmt.Errorf("invalid hosted receipt")
		}
		for _, k := range []string{"commit", "tree", "repo_key", "workflow_run_id", "workflow_run_attempt", "route"} {
			if pending[k] != nil && string(encodeJSON(pending[k])) != string(encodeJSON(ci[k])) {
				return nil, fmt.Errorf("mismatched hosted %s", k)
			}
		}
		return ci, finishHostedCompletion(id)
	}
	slug, wf, sha := str(pending, "slug"), str(pending, "workflow"), str(pending, "commit")
	origin, _ := gitLine(str(pending, "repo"), "remote", "get-url", "origin")
	match := githubSlug.FindStringSubmatch(origin)
	if match == nil || match[1] != slug || !validWorkflowName.MatchString(wf) || !regexp.MustCompile("^[a-f0-9]{40,64}$").MatchString(sha) {
		return nil, fmt.Errorf("hosted source binding unavailable")
	}
	run, known := num(pending, "workflow_run_id")
	if !known {
		query := "repos/" + slug + "/actions/workflows/" + wf + "/runs?event=workflow_dispatch&head_sha=" + sha + "&per_page=100"
		raw, err := ghRun("api", "--paginate", query, "--jq", `.workflow_runs[]|select(.display_title|endswith("(request `+id+`)"))|.id`)
		ids := strings.Fields(raw)
		if err != nil || len(ids) != 1 {
			return nil, fmt.Errorf("request %s has no unique provider match", id)
		}
		n, err := strconv.ParseInt(ids[0], 10, 64)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("invalid provider identity")
		}
		run = float64(n)
	}
	out, err := ghRun("api", fmt.Sprintf("repos/%s/actions/runs/%.0f/attempts/1", slug, run))
	var data M
	if err != nil || json.Unmarshal([]byte(out), &data) != nil || data["id"] != run || data["run_attempt"] != float64(1) || str(data, "head_sha") != sha || str(data, "event") != "workflow_dispatch" || str(data, "path") != ".github/workflows/"+wf || !known && !strings.HasSuffix(str(data, "display_title"), "(request "+id+")") {
		return nil, fmt.Errorf("unverified hosted attempt for %s", id)
	}
	if data["status"] != "completed" || str(data, "conclusion") == "" {
		return pending, nil
	}
	ci := M{"schema": "rustright.ci/1", "run_id": id, "request_id": id, "workflow_run_id": run, "workflow_run_attempt": 1, "url": data["html_url"], "status": "completed", "conclusion": data["conclusion"]}
	for _, k := range []string{"commit", "tree", "repo", "repo_key", "route", "workflow", "source", "target", "origin", "preflight_digest", "build_digest", "test_digest"} {
		if v, ok := pending[k]; ok {
			ci[k] = v
		}
	}
	return ci, retainHosted(ci)
}
