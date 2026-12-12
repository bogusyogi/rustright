// One-Door Rev 5 (B04 / Section 6): gate-internal CI dispatch and GitHub anomaly notes.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const (
	ciDispatchTimeoutS = 120.0
	anomalyIssueRepo   = "bogusyogi/rustright"
)

var (
	validWorkflowName = regexp.MustCompile(`^[A-Za-z0-9._-]+\.(yml|yaml)$`)
	validRef          = regexp.MustCompile(`^[A-Za-z0-9._/][A-Za-z0-9._/-]*$`) // a branch name: no flag, nothing a shell reads
	githubSlug        = regexp.MustCompile(`github\.com[:/]+([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+?)(?:\.git)?/?$`)
)

func ghRun(args ...string) (string, error) {
	c := exec.Command("gh", args...)
	quiet(c)
	code, out, ok := capture(c, 30*time.Second)
	out = strings.TrimSpace(out)
	if !ok || code != 0 {
		return out, fmt.Errorf("gh %s failed (ok=%v code=%d): %s", strings.Join(args, " "), ok, code, out)
	}
	return out, nil
}

type SlowCheck struct {
	ID      string  `json:"id"`
	Seconds float64 `json:"seconds"`
}
type ClassACounts struct {
	Total   int `json:"total"`
	Cached  int `json:"cached"`
	Ran     int `json:"ran"`
	Failed  int `json:"failed"`
	Skipped int `json:"skipped"`
}
type VerdictScan struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}
type ClassAVerdict struct {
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
type DispatchRecord struct {
	Status     string   `json:"status"`
	RunID      string   `json:"run_id"`
	Commit     string   `json:"commit"`
	Tree       string   `json:"tree"`
	Workflow   string   `json:"workflow"`
	Ref        string   `json:"ref,omitempty"`
	Workspaces []string `json:"workspaces,omitempty"`
	Seconds    float64  `json:"seconds,omitempty"`
	ExitCode   int      `json:"exit_code,omitempty"`
	Reused     bool     `json:"reused,omitempty"`
	Log        string   `json:"log,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	Tail       string   `json:"tail,omitempty"`
	WrittenAt  float64  `json:"written_at"`
}

// dispatchWorkflow is the workflow the commit's own gate.json names under "ci", and the ref it is started on.
func dispatchWorkflow(repo, sha string) (string, string, error) {
	cfg, _, err := resolveConfig(repo, sha)
	if err != nil {
		return "", "", err
	} else if cfg.CI == nil {
		return "", "", fmt.Errorf("the step list names no CI workflow: add \"ci\": {\"workflow\": \"<file>.yml\"} to %s", configFile)
	}
	return cfg.CI.Workflow, cfg.CI.Ref, nil
}

// ciStartable says why the commit's CI workflow cannot be started with the gate's three inputs, or "". It is
// asked before Class A, so a `--to ci` that could never start CI stops at once and not after the whole local
// build (the desktop's matrix, 11 December: RightKit's ci.yml takes no expected_tree; SwiftRight's cannot be
// started on request at all).
func ciStartable(repo, sha string) string {
	wf, _, err := dispatchWorkflow(repo, sha)
	if err != nil {
		return err.Error()
	}
	text, ok := readCommitFile(repo, sha, ".github/workflows/"+wf)
	if !ok {
		return fmt.Sprintf("the CI workflow .github/workflows/%s is not in this commit", wf)
	}
	var missing []string
	if !regexp.MustCompile(`(?m)^\s*workflow_dispatch\s*:`).MatchString(text) && !regexp.MustCompile(`(?m)^on:.*\bworkflow_dispatch\b`).MatchString(text) {
		missing = append(missing, "a workflow_dispatch trigger")
	}
	for _, input := range []string{"expected_sha", "expected_tree", "request_id"} {
		if !regexp.MustCompile(`(?m)^\s+` + input + `\s*:`).MatchString(text) {
			missing = append(missing, "the input "+input)
		}
	}
	if len(missing) > 0 {
		return fmt.Sprintf("the CI workflow %s cannot be started by the gate: it lacks %s", wf, strings.Join(missing, ", "))
	}
	if origin, _ := gitLine(repo, "remote", "get-url", "origin"); !githubSlug.MatchString(origin) {
		return "CI is started only for a GitHub repository whose visibility the gate can check, and origin is not one"
	}
	return ""
}

// ciRefused is the reply for a `--to ci` request whose CI could not be started, or nil. CI qualifies the whole
// repository: a request for some of its workspaces is refused before anything runs (IF-1: scope is never widened,
// and a part is never sent as the whole).
func ciRefused(path, rev string, workspaces []string) M {
	if len(workspaces) > 0 {
		return M{"status": "refused", "to": "ci", "jobs": []M{}, "error": "CI qualifies the whole repository: drop --workspace, or ask for --to build"}
	}
	repo, err := toplevel(path)
	if err != nil {
		return nil
	}
	sha, err := headOf(repo)
	if rev != "" {
		sha, err = resolveRev(repo, rev)
	}
	if err != nil {
		return nil
	}
	if why := ciStartable(repo, sha); why != "" {
		return M{"status": "refused", "to": "ci", "repo": repo, "commit": sha, "jobs": []M{}, "error": why}
	}
	return nil
}

func ciDispatch(repo, sha, tree string, workspaces []string) DispatchRecord {
	rkey, err := repoKey(repo)
	if err != nil {
		return DispatchRecord{Status: "fail", Commit: sha, Reason: fmt.Sprintf("could not name repository: %v", err), WrittenAt: now()}
	}
	if tree == "" {
		tree, _ = treeOf(repo, sha)
	}
	wf, ref, err := dispatchWorkflow(repo, sha)
	if err != nil {
		return DispatchRecord{Status: "fail", Commit: sha, Tree: tree, Reason: err.Error(), WrittenAt: now()}
	}
	if len(workspaces) > 0 { // the whole repository or nothing (IF-1)
		return DispatchRecord{Status: "refused", Commit: sha, Tree: tree, Workflow: wf, WrittenAt: now(), Reason: "CI qualifies the whole repository, not some of its workspaces"}
	}
	slug := ""
	if origin, _ := gitLine(repo, "remote", "get-url", "origin"); !githubSlug.MatchString(origin) {
		return DispatchRecord{Status: "refused", Commit: sha, Tree: tree, Workflow: wf, WrittenAt: now(), Reason: "origin is not a GitHub repository, so whether it is public cannot be verified: CI is not started"}
	} else {
		slug = githubSlug.FindStringSubmatch(origin)[1]
		if priv, err := ghRun("api", "repos/"+slug, "--jq", ".private"); err != nil || priv != "false" {
			return DispatchRecord{Status: "refused", Commit: sha, Tree: tree, Workflow: wf, WrittenAt: now(),
				Reason: either(err == nil, "a private repository is not built by CI: build on your local Dell/Mac", "could not verify whether "+slug+" is public: "+fmt.Sprint(err))}
		}
		if onGH, err := ghRun("api", "repos/"+slug+"/commits/"+sha, "--jq", ".sha"); err != nil || onGH != sha {
			return DispatchRecord{Status: "refused", Commit: sha, Tree: tree, Workflow: wf, WrittenAt: now(), Reason: "commit is not on GitHub yet: push it, then run --to ci again"}
		}
	}
	recordPath := p("dispatches", rkey, sha, tree+"-"+wf+"-"+sha256Hex([]byte(ref))[:8]+".json")
	var existing DispatchRecord
	if readJSONInto(recordPath, &existing) && (existing.Status == "dispatched" || existing.Status == "pending") {
		existing.Reused = existing.Status == "dispatched"
		if !existing.Reused {
			existing.Reason = "previous CI dispatch outcome is unknown (pending); reconcile before retrying"
		}
		return existing
	}
	runID := newID()
	logPath := p("logs", "dispatch", rkey, sha[:min(len(sha), 12)], runID+".log")
	rec := DispatchRecord{Status: "pending", RunID: runID, Commit: sha, Tree: tree, Workflow: wf, Ref: ref, Workspaces: workspaces, Log: logPath, WrittenAt: now()}
	if err := writeJSON(recordPath, rec); err != nil {
		rec.Status, rec.Reason = "fail", "could not persist pending dispatch record: "+err.Error()
		return rec
	}
	// Started on the ref the list names, and told what the gate passed. gh is given this process's environment.
	cmd := fmt.Sprintf("gh workflow run %s%s --ref %s -f request_id=%s -f expected_sha=%s -f expected_tree=%s", wf,
		either(slug != "", " --repo "+slug, ""), ref, runID, sha, tree)
	env := Env{}
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		env[name] = value
	}
	env = env.with("GATE_REPO", repo, "GATE_COMMIT", sha, "GATE_TREE", tree, "GATE_RUN_ID", runID, "GATE_WORKSPACE", strings.Join(workspaces, ","))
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

// noteAnomalyGitHub logs unexplained rebuilds to $GITHUB_STEP_SUMMARY (GHA) or
// one rolling issue in bogusyogi/rustright (best-effort, never fails a build).
func noteAnomalyGitHub(repo, sha, wsID, stepName, jobID, anomalyKey string, surprises []M) {
	origin, _ := gitLine(repo, "remote", "get-url", "origin")
	m := githubSlug.FindStringSubmatch(origin)
	name := filepath.Base(repo)
	if m != nil {
		name = m[1]
	}
	crates := make([]string, 0, len(surprises))
	for _, s := range surprises {
		crates = append(crates, fmt.Sprintf("%s (%s)", str(s, "crate"), str(s, "reason")))
	}
	line := fmt.Sprintf("`%s` `%s` workspace `%s` step `%s` on %s job `%s` key `%s`: %s",
		name, sha[:min(len(sha), 12)], wsID, stepName, runtime.GOOS, jobID, anomalyKey, strings.Join(crates, "; "))
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		if summary := os.Getenv("GITHUB_STEP_SUMMARY"); summary != "" {
			appendLine(summary, "- **Gate cache anomaly:** "+line)
		}
		return
	}
	if m == nil {
		return
	}
	known := p("state", "anomaly-issue.json")
	if n := str(readJSON(known), "number"); n != "" {
		if _, err := ghRun("api", "repos/"+anomalyIssueRepo+"/issues/"+n+"/comments", "-f", "body="+line); err == nil {
			return
		}
	}
	if n, err := ghRun("api", "repos/"+anomalyIssueRepo+"/issues", "-f", "title=Gate: unexpected Cargo rebuild anomalies",
		"-f", "body=Observed unexplained Cargo rebuilds (logged without failing builds).\n\n"+line, "--jq", ".number"); err == nil && n != "" {
		_ = writeJSON(known, M{"number": n, "repo": anomalyIssueRepo})
	}
}
