package main

// One-Door Rev 5 (B04 / Section 6): gate-internal CI dispatch with pending/duplicate reconciliation.

import (
	"fmt"
	"os"
	"regexp"
	"strings"
)

const ciDispatchTimeoutS = 120.0

var validWorkflowName = regexp.MustCompile(`^[A-Za-z0-9._-]+\.(yml|yaml)$`)

type (
	SlowCheck struct {
		ID      string  `json:"id"`
		Seconds float64 `json:"seconds"`
	}
	ClassACounts struct {
		Total   int `json:"total"`
		Cached  int `json:"cached"`
		Ran     int `json:"ran"`
		Failed  int `json:"failed"`
		Skipped int `json:"skipped"`
	}
	VerdictScan struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	ClassAVerdict struct {
		Schema         string        `json:"schema"`
		ScanCount      int           `json:"scanCount"`
		PolicyDigest   string        `json:"policyDigest"`
		StepListSHA256 string        `json:"step_list_sha256"`
		Producer       string        `json:"producer"`
		Commit         string        `json:"commit"`
		Tree           string        `json:"tree"`
		RepoKey        string        `json:"repoKey"`
		Workspace      string        `json:"workspace"`
		Status         string        `json:"status"`
		Seconds        float64       `json:"seconds"`
		BudgetS        float64       `json:"budget_s"`
		WithinBudget   bool          `json:"within_budget"`
		Counts         ClassACounts  `json:"counts"`
		RuleIDs        []string      `json:"rule_ids"`
		Slowest        []SlowCheck   `json:"slowest"`
		Scans          []VerdictScan `json:"scans"`
		WrittenAt      float64       `json:"written_at"`
	}
	DispatchRecord struct {
		Status     string   `json:"status"`
		RunID      string   `json:"run_id"`
		Commit     string   `json:"commit"`
		Tree       string   `json:"tree"`
		Workflow   string   `json:"workflow"`
		Workspaces []string `json:"workspaces,omitempty"`
		Seconds    float64  `json:"seconds,omitempty"`
		ExitCode   int      `json:"exit_code,omitempty"`
		Reused     bool     `json:"reused,omitempty"`
		Log        string   `json:"log,omitempty"`
		Reason     string   `json:"reason,omitempty"`
		Tail       string   `json:"tail,omitempty"`
		WrittenAt  float64  `json:"written_at"`
	}
)

func dispatchWorkflow() (string, error) {
	wf := either(strings.TrimSpace(os.Getenv("GATE_CI_WORKFLOW")) != "", strings.TrimSpace(os.Getenv("GATE_CI_WORKFLOW")), "ci.yml")
	if !validWorkflowName.MatchString(wf) {
		return "", fmt.Errorf("invalid GATE_CI_WORKFLOW %q", wf)
	}
	return wf, nil
}

func ciDispatch(repo, sha, tree string, workspaces []string) DispatchRecord {
	rkey, err := repoKey(repo)
	if err != nil {
		return DispatchRecord{Status: "fail", Commit: sha, Reason: fmt.Sprintf("could not name repository: %v", err), WrittenAt: now()}
	}
	if tree == "" {
		tree, _ = treeOf(repo, sha)
	}
	wf, err := dispatchWorkflow()
	if err != nil {
		return DispatchRecord{Status: "fail", Commit: sha, Tree: tree, Reason: err.Error(), WrittenAt: now()}
	}
	recordPath := p("dispatches", rkey, sha, tree+"-"+wf+".json")
	var existing DispatchRecord
	if readJSONInto(recordPath, &existing) && (existing.Status == "dispatched" || existing.Status == "pending") {
		if existing.Status == "dispatched" {
			existing.Reused = true
		} else {
			existing.Reason = "previous CI dispatch outcome is unknown (pending); reconcile before retrying"
		}
		return existing
	}
	runID := newID()
	logPath := p("logs", "dispatch", rkey, sha[:min(len(sha), 12)], runID+".log")
	rec := DispatchRecord{Status: "pending", RunID: runID, Commit: sha, Tree: tree, Workflow: wf, Workspaces: workspaces, Log: logPath, WrittenAt: now()}
	if err := writeJSON(recordPath, rec); err != nil {
		rec.Status, rec.Reason = "fail", "could not persist pending dispatch record: "+err.Error()
		return rec
	}
	cmd := fmt.Sprintf("gh workflow run %s -f request_id=%s -f expected_sha=%s -f expected_tree=%s", wf, runID, sha, tree)
	env := stepEnv(nil).with("GATE_REPO", repo, "GATE_COMMIT", sha, "GATE_TREE", tree, "GATE_RUN_ID", runID, "GATE_WORKSPACE", strings.Join(workspaces, ","))
	code, seconds, timedOut := runLogged(cmd, true, repo, env, logPath, ciDispatchTimeoutS, nil)
	rec.Seconds, rec.WrittenAt = round3(seconds), now()
	switch {
	case timedOut:
		rec.Status, rec.Reason = "pending", "CI dispatch timed out; outcome unknown, reconcile before retrying"
	case code != 0:
		rec.Status, rec.ExitCode, rec.Tail = "fail", code, logTail(logPath)
	default:
		rec.Status, rec.ExitCode = "dispatched", 0
	}
	_ = writeJSON(recordPath, rec)
	return rec
}
