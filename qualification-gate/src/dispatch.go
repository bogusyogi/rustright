// One-Door Rev 5 (B04 / Section 6): gate-internal CI dispatch and GitHub anomaly notes.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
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
	out, code, ok := ghCall(30*time.Second, args...)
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
	// WorkflowRunID is the run GitHub's dispatch answer named; Binding is the ref that binds it to RunID (B3).
	WorkflowRunID int64  `json:"workflow_run_id,omitempty"`
	Binding       string `json:"binding,omitempty"`
	// BoundMinutes is the workflow's critical path by its jobs' native timeout-minutes: the most it can run.
	BoundMinutes int     `json:"bound_minutes,omitempty"`
	WrittenAt    float64 `json:"written_at"`
}

// replyDeadline is the request's one deadline, as its reply carries it (0: none).
func replyDeadline(reply M) float64 { d, _ := num(reply, "deadline"); return d }

// recordLock is the one writer of a dispatch record at a time: two requests for one commit never both start or bind
// its run. Waited for at most 30 s.
func recordLock(at string) (*OsLock, bool) {
	lock := &OsLock{path: at + ".lock"}
	for end := time.Now().Add(30 * time.Second); !lock.acquire(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			return nil, false
		}
	}
	return lock, true
}

// ghAPIVersion is the REST version whose dispatch answer names the run it started (workflow_run_id).
const ghAPIVersion = "2026-03-10"

// ghCall runs gh with these words, no shell between, for at most limit, and gives what it printed (both streams), its exit code, and
// whether it answered at all within the limit.
func ghCall(limit time.Duration, args ...string) (string, int, bool) {
	c := exec.Command("gh", args...)
	quiet(c)
	var errOut strings.Builder
	c.Stderr = &errOut
	code, out, ok := capture(c, limit)
	return strings.TrimSpace(out + errOut.String()), code, ok
}

// gateStartRef is the ref that records one request's CI start. A request id that cannot be a ref segment is
// refused (RightKit's gateLegalRequestId).
func gateStartRef(requestID string) (string, bool) {
	legal := regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`).MatchString(requestID) &&
		!strings.Contains(requestID, "..") && !strings.HasSuffix(requestID, ".") && !strings.HasSuffix(requestID, ".lock")
	return "refs/rightkit-gate-starts/" + requestID, legal
}

type gateStartRun struct {
	ID      int64 `json:"id"`
	Attempt int   `json:"attempt"`
}
type gateStart struct {
	Schema    string       `json:"schema"`
	Repo      string       `json:"repo"`
	Workflow  string       `json:"workflow"`
	Ref       string       `json:"ref"`
	Sha       string       `json:"sha"`
	Tree      string       `json:"tree"`
	RequestID string       `json:"request_id"`
	Run       gateStartRun `json:"run"`
}

// gateStartBinding is the rightkit.gate-start/1 record, field for field as RightKit's fixture
// (scripts/ci/fixtures/gate-start-binding.json) and its predicate read it: no other field.
func gateStartBinding(slug, wf, ref, sha, tree, requestID string, runID int64) string {
	if !strings.HasPrefix(ref, "refs/") {
		ref = "refs/heads/" + ref
	}
	raw, _ := json.Marshal(gateStart{"rightkit.gate-start/1", slug, ".github/workflows/" + wf, ref, sha, tree, requestID, gateStartRun{runID, 1}})
	return string(raw)
}

// writeGateStart writes the binding: a commit whose message is the record (on the commit's own tree, with no
// parent), and a ref created for it. GitHub refuses to create a ref that exists, so a binding is never moved.
// Gives the ref, or why it was not written.
func writeGateStart(slug, wf, ref, sha, tree, requestID string, runID int64) (string, string) {
	name, legal := gateStartRef(requestID)
	if !legal {
		return "", "the request id " + requestID + " cannot name a ref"
	}
	out, code, ok := ghCall(time.Duration(ciDispatchTimeoutS)*time.Second, "api", "-X", "POST", "repos/"+slug+"/git/commits", "-f", "message="+gateStartBinding(slug, wf, ref, sha, tree, requestID, runID),
		"-f", "tree="+tree, "--jq", ".sha")
	if !ok || code != 0 || !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(out) {
		return "", fmt.Sprintf("the record's commit was not made: %s", out)
	}
	if got, code, ok := ghCall(time.Duration(ciDispatchTimeoutS)*time.Second, "api", "-X", "POST", "repos/"+slug+"/git/refs", "-f", "ref="+name, "-f", "sha="+out); !ok || code != 0 {
		return "", fmt.Sprintf("%s was not created: %s", name, got)
	}
	return name, ""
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

// ciStartable checks the commit's workflow before Class A so an invalid dispatch cannot waste a build.
// The dispatch response supplies workflow_run_id. A display title is never proof of a run's identity.
func ciStartable(repo, sha string) string {
	wf, _, err := dispatchWorkflow(repo, sha)
	if err != nil {
		return err.Error()
	}
	text, ok := readCommitFile(repo, sha, ".github/workflows/"+wf)
	if !ok {
		return fmt.Sprintf("the CI workflow .github/workflows/%s is not in this commit", wf)
	}
	// RightKit's door finds the gate's run by the request id in its name (rightkit docs/CI.md, gate-start-binding.mjs
	// gateStartRequestId): the run-name must carry inputs.request_id in an expression, a fallback after it allowed
	// (RightKit's own: rightkit-shared-ci ${{ inputs.request_id || github.event_name }}), never in a comment.
	if !regexp.MustCompile(`(?m)^run-name[ \t]*:[^#\n]*\$\{\{[ \t]*inputs\.request_id\b[^}#\n]*\}\}`).MatchString(text) {
		return fmt.Sprintf("the CI workflow %s cannot be started by the gate: its run-name does not carry ${{ inputs.request_id }}, by which RightKit finds the run", wf)
	}
	if bound, why := workflowBound(text); why != "" {
		return fmt.Sprintf("the CI workflow %s cannot be started by the gate: %s", wf, why)
	} else if bound > 60 {
		return fmt.Sprintf("the CI workflow %s cannot be started by the gate: workflow critical path is %d minutes, over the 60-minute request limit", wf, bound)
	}
	// Descend one level at a time in the standard two-space layout. Only direct input keys count.
	for level, key := range []string{"on", "workflow_dispatch", "inputs"} {
		indent := strings.Repeat("  ", level)
		header := fmt.Sprintf(`(?m)^%s(?:%s|"%s"|'%s'):[ \t]*(?:#[^\n]*)?\r?\n`, indent, key, key, key)
		children := `((?:(?:` + indent + `  [^\n]*|[ \t]*(?:#[^\n]*)?\r?)(?:\n|$))*)`
		block := regexp.MustCompile(header+children).FindAllStringSubmatch(text, 2)
		if len(block) != 1 {
			return fmt.Sprintf("the CI workflow %s needs one workflow_dispatch trigger with an inputs mapping (check %s)", wf, key)
		}
		text = block[0][1]
	}
	var missing []string
	for _, input := range []string{"expected_sha", "expected_tree", "request_id"} {
		if !regexp.MustCompile(`(?m)^      ` + input + `:[ \t]*(?:#.*)?\r?$`).MatchString(text) {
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

// workflowBound is a workflow's critical path by its jobs' native limits, in minutes: the longest chain of needs,
// each job at its timeout-minutes (an expression at its largest number). Every job must declare one, of at most 60
// (mandate RR-04: hosted CI keeps native timeout-minutes of 60 or less; the gate adds no remote cancellation).
func workflowBound(text string) (int, string) {
	limit, needs, job, inJobs, listing := map[string]int{}, map[string][]string{}, "", false, false
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		code, _, _ := strings.Cut(line, " #")
		switch m := regexp.MustCompile(`^  ([A-Za-z0-9_-]+):\s*$`).FindStringSubmatch(code); {
		case strings.TrimSpace(code) == "jobs:" && !strings.HasPrefix(code, " "):
			inJobs = true
		case inJobs && code != "" && !strings.HasPrefix(code, " "):
			inJobs = false
		case !inJobs:
		case m != nil:
			job, listing, limit[m[1]] = m[1], false, -1
		case job == "":
		case strings.HasPrefix(code, "    uses: ") && code == "    uses: bogusyogi/rustright/.github/workflows/gate-reusable.yml@"+gateCommit() && regexp.MustCompile(`@[0-9a-f]{40}$`).MatchString(code):
			limit[job] = 60 // Reusable jobs set timeout-minutes in the called workflow at this same revision.
		case strings.HasPrefix(code, "    timeout-minutes:"):
			limit[job] = 0
			for _, n := range regexp.MustCompile(`\d+`).FindAllString(code, -1) {
				v, _ := strconv.Atoi(n)
				limit[job] = max(limit[job], v)
			}
		case strings.HasPrefix(code, "    needs:"):
			list := strings.Trim(strings.TrimSpace(strings.TrimPrefix(code, "    needs:")), "[]")
			for _, n := range strings.Split(list, ",") {
				if n = strings.TrimSpace(n); n != "" {
					needs[job] = append(needs[job], n)
				}
			}
			listing = list == ""
		case listing && strings.HasPrefix(code, "      - "):
			needs[job] = append(needs[job], strings.TrimSpace(strings.TrimPrefix(code, "      - ")))
		case strings.HasPrefix(code, "    ") && !strings.HasPrefix(code, "     "):
			listing = false
		}
	}
	var names []string
	for name := range limit {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if limit[name] <= 0 || limit[name] > 60 {
			return 0, fmt.Sprintf("job %s has no native timeout-minutes of 60 or less", name)
		}
	}
	path := map[string]int{}
	var longest func(name string, depth int) int
	longest = func(name string, depth int) int {
		if v, ok := path[name]; ok || depth > len(limit) {
			return v
		}
		before := 0
		for _, n := range needs[name] {
			before = max(before, longest(n, depth+1))
		}
		path[name] = limit[name] + before
		return path[name]
	}
	bound := 0
	for _, name := range names {
		bound = max(bound, longest(name, 0))
	}
	if len(names) == 0 {
		return bound, "it has no jobs"
	}
	return bound, ""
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

// Check after Class A and again immediately before dispatch in case visibility changed.
func remoteSource(repo, sha string) (string, string) {
	slug := ""
	if origin, _ := gitLine(repo, "remote", "get-url", "origin"); !githubSlug.MatchString(origin) {
		return "", "origin is not a GitHub repository, so whether it is public cannot be verified: CI is not started"
	} else {
		slug = githubSlug.FindStringSubmatch(origin)[1]
		if priv, err := ghRun("api", "repos/"+slug, "--jq", ".private"); err != nil || priv != "false" {
			return "", either(err == nil, "a private repository is not built by CI: build on your local Dell/Mac", "could not verify whether "+slug+" is public: "+fmt.Sprint(err))
		}
		if onGH, err := ghRun("api", "repos/"+slug+"/commits/"+sha, "--jq", ".sha"); err != nil || onGH != sha {
			return "", "commit is not on GitHub yet: push it, then run --to ci again"
		}
	}
	return slug, ""
}

func ciDispatch(repo, sha, tree string, workspaces []string, deadline float64) DispatchRecord {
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
	slug, why := remoteSource(repo, sha)
	if why != "" {
		return DispatchRecord{Status: "refused", Commit: sha, Tree: tree, Workflow: wf, WrittenAt: now(), Reason: why}
	}
	recordPath := p("dispatches", rkey, sha, tree+"-"+wf+"-"+sha256Hex([]byte(ref))[:8]+".json")
	var existing DispatchRecord
	// A dispatch on record is never sent again (B3, reviewer O24 7658170753): bound, it is reused; started but
	// unbound, only its binding is written again; anything else (an unknown outcome, a failure GitHub may still have
	// acted on, a record from before runs were bound) waits for its owner to reconcile it.
	lock, held := recordLock(recordPath)
	if !held { // fails closed: nothing is started or bound beside another writer of the record
		return DispatchRecord{Status: "pending", Commit: sha, Tree: tree, Workflow: wf, WrittenAt: now(),
			Reason: "another request holds this commit's CI dispatch record: nothing was started; ask again"}
	}
	defer lock.release()
	if readJSONInto(recordPath, &existing) {
		switch {
		case existing.Status == "dispatched" && existing.Binding != "":
			existing.Reused = true
		case existing.Status == "unbound" && existing.WorkflowRunID > 0:
			if binding, why := writeGateStart(slug, wf, ref, sha, tree, existing.RunID, existing.WorkflowRunID); why == "" {
				existing.Status, existing.Binding, existing.Reason = "dispatched", binding, ""
			} else {
				existing.Reason = fmt.Sprintf("CI run %d is still not bound to request %s (%s); it is not started again", existing.WorkflowRunID, existing.RunID, why)
			}
			existing.WrittenAt = now()
			_ = writeJSON(recordPath, existing)
		default:
			existing.Reason = fmt.Sprintf("a CI dispatch of this commit is on record (%s, never bound to its request): GitHub may have started a run, so none is started again; reconcile it and remove %s", existing.Status, recordPath)
			existing.Status = "pending"
		}
		return existing
	}
	runID := newID()
	logPath := p("logs", "dispatch", rkey, sha[:min(len(sha), 12)], runID+".log")
	if deadline <= now() { // nothing is started for a request that has no time left (G16)
		return DispatchRecord{Status: "refused", Commit: sha, Tree: tree, Workflow: wf, WrittenAt: now(), Reason: "the request's deadline has passed: CI is not started"}
	}
	text, _ := readCommitFile(repo, sha, ".github/workflows/"+wf)
	bound, _ := workflowBound(text) // the hosted run's estimate by its jobs' native limits (G16, RR-04)
	rec := DispatchRecord{Status: "pending", RunID: runID, Commit: sha, Tree: tree, Workflow: wf, Ref: ref, Workspaces: workspaces, Log: logPath, WrittenAt: now(), BoundMinutes: bound}
	if err := writeJSON(recordPath, rec); err != nil {
		rec.Status, rec.Reason = "fail", "could not persist pending dispatch record: "+err.Error()
		return rec
	}
	// B3 (orthic#36 7651955997): started through GitHub's REST dispatch, whose answer names the run it started;
	// then one create-only ref, refs/rightkit-gate-starts/<request id>, records that this run is this request's
	// start (rightkit.gate-start/1, RightKit's docs/CI.md "Gate-start binding"). The run waits for the ref and
	// refuses itself without it, so a hand-run dispatch never passes as the gate's. An outcome the gate cannot
	// read is "pending": the dispatch is never sent again on it.
	started := now()
	say := func(format string, a ...any) {
		_ = os.MkdirAll(filepath.Dir(logPath), 0o755)
		if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			fmt.Fprintf(f, format+"\n", a...)
			_ = f.Close()
		}
	}
	answer, code, answered := ghCall(time.Duration(ciDispatchTimeoutS)*time.Second, "api", "-X", "POST", "-H", "X-GitHub-Api-Version: "+ghAPIVersion,
		"repos/"+slug+"/actions/workflows/"+wf+"/dispatches", "-f", "ref="+ref,
		"-f", "inputs[request_id]="+runID, "-f", "inputs[expected_sha]="+sha, "-f", "inputs[expected_tree]="+tree)
	say("dispatch: exit %d, answered %v: %s", code, answered, answer)
	var run struct {
		ID int64 `json:"workflow_run_id"`
	}
	switch {
	case !answered:
		rec.Status, rec.Reason = "pending", "CI dispatch timed out; outcome unknown, reconcile before retrying"
	case code != 0: // gh failing says nothing sure about whether GitHub started a run
		rec.Status, rec.ExitCode, rec.Tail, rec.Reason = "pending", code, answer, "gh ended with an error, so whether GitHub started a run is unknown: reconcile before retrying"
	case json.Unmarshal([]byte(answer), &run) != nil || run.ID <= 0:
		// GitHub took the dispatch (200) but the gate cannot say which run it started: it cannot be bound, and it
		// is not sent again.
		rec.Status, rec.Reason = "pending", "GitHub's dispatch answer names no workflow run, so the run cannot be bound to this request; reconcile before retrying"
	default:
		rec.WorkflowRunID = run.ID
		binding, why := writeGateStart(slug, wf, ref, sha, tree, runID, run.ID)
		say("binding: %s %s", binding, why)
		if why != "" { // the run is known: a later request writes only its binding, never a second dispatch
			rec.Status, rec.Reason = "unbound", fmt.Sprintf("CI run %d was started but its gate-start binding was not written (%s): until it is, the run refuses itself and is not this request's pass", run.ID, why)
		} else {
			rec.Status, rec.Binding = "dispatched", binding
		}
	}
	rec.Seconds, rec.WrittenAt = round3(now()-started), now()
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
