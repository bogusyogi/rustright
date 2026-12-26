// One-Door Rev 5 (B04 / Section 6): gate-internal CI dispatch.
package main

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	validWorkflowName = regexp.MustCompile(`^[A-Za-z0-9._-]+\.(yml|yaml)$`)
	validRef          = regexp.MustCompile(`^[A-Za-z0-9._/][A-Za-z0-9._/-]*$`) // a branch name: no flag, nothing a shell reads
	githubSlug        = regexp.MustCompile(`github\.com[:/]+([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+?)(?:\.git)?/?$`)
)

var (
	limitHeader = regexp.MustCompile(`(?im)^(retry-after|x-ratelimit-remaining|x-ratelimit-reset): *(\d+) *$`)
	limitStatus = regexp.MustCompile(`^HTTP/[1-3](?:\.\d)? (403|429)\b`) // GitHub speaks 2.0, and a proxy between may speak 1.1
)

// limited says that GitHub asks us to come back later, and after how long. A refusal for want of a right is a 403 as well, and no wait helps it.
func limited(answer string, now time.Time, again int) (time.Duration, bool) {
	head, body, _ := strings.Cut(strings.ReplaceAll(answer, "\r\n", "\n"), "\n\n")
	says := map[string]int64{"x-ratelimit-remaining": -1}
	for _, m := range limitHeader.FindAllStringSubmatch(head, -1) {
		says[strings.ToLower(m[1])], _ = strconv.ParseInt(m[2], 10, 64)
	}
	status := limitStatus.FindStringSubmatch(head)
	after, told := says["retry-after"]
	switch {
	case status == nil || status[1] == "403" && !told && !strings.Contains(strings.ToLower(body), "rate limit"):
		return 0, false
	case told:
		return max(time.Second, time.Duration(after)*time.Second), true
	case says["x-ratelimit-remaining"] == 0 && says["x-ratelimit-reset"] > 0:
		return max(time.Second, time.Unix(says["x-ratelimit-reset"]+1, 0).Sub(now)), true
	}
	return min(time.Minute<<min(again, 4), 15*time.Minute), true // GitHub's own advice where it names no time: a minute, and longer each time
}

// dispatchLimitBound is the longest a start waits out GitHub's limit before it gives up for this ask (26 December 2026).
const dispatchLimitBound = 10 * time.Minute

// dispatchBody is a dispatch's JSON answer: gh api -i puts the response head before it.
func dispatchBody(answer string) string {
	if !strings.HasPrefix(answer, "HTTP/") {
		return answer
	}
	_, body, _ := strings.Cut(strings.ReplaceAll(answer, "\r\n", "\n"), "\n\n")
	return body
}
func ghRun(args ...string) (string, error) {
	out, code, ok := ghCall(30*time.Second, args...)
	return out, either[error](ok && code == 0, nil, fmt.Errorf("gh %s failed (ok=%v code=%d): %s", strings.Join(args, " "), ok, code, out))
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

// dispatchWorkflow is the workflow the commit's own .gate.toml names under [ci], and the ref it is started on.
func dispatchWorkflow(repo, sha string) (string, string, error) {
	cfg, _, err := resolveConfig(repo, sha)
	if err != nil {
		return "", "", err
	} else if cfg.CI == nil {
		return "", "", fmt.Errorf("the step list names no CI workflow: add a [ci] table with workflow = \"<file>.yml\" to .gate.toml")
	}
	// A run is of its ref's head, and the workflow refuses any other commit: one that heads a pushed branch of its own starts there.
	out, err := git(repo, "for-each-ref", "--points-at", sha, "--format=%(refname:lstrip=3)", "refs/remotes/origin")
	if err != nil { // P052 (26 December 2026): an unread list of branches is no reason to start on the configured ref
		return "", "", fmt.Errorf("could not list the origin branches of %s, so the ref to start CI on is unknown: %v", short(sha), err)
	}
	if heads := slices.DeleteFunc(strings.Fields(out), func(b string) bool { return b == "HEAD" || !validRef.MatchString(b) }); len(heads) > 0 && !slices.Contains(heads, cfg.CI.Ref) {
		return cfg.CI.Workflow, heads[0], nil
	}
	return cfg.CI.Workflow, cfg.CI.Ref, nil
}

// ciStartable checks the commit's workflow before Class A so an invalid dispatch cannot waste a build.
// The dispatch response supplies workflow_run_id. A display title is never proof of a run's identity.
// ciPolicy is what a workflow breaks of the owner's rule for CI: it starts only when asked for (L182, L198), and each job has its own limit within the hour (L191).
func ciPolicy(text string) string {
	section := func(name string) string {
		m := regexp.MustCompile(`(?m)^(?:` + name + `|"` + name + `"|'` + name + `'):[^\n]*\n((?:[ \t#][^\n]*\n?|\r?\n)*)`).FindStringSubmatch(text)
		if m == nil {
			return ""
		}
		return m[1]
	}
	var others []string // stdTriggers reads flow and block triggers alike (P057, 26 December 2026)
	on, _ := stdTriggers(text)
	for name := range on {
		if name != "workflow_dispatch" && name != "workflow_call" {
			others = append(others, name)
		}
	}
	key := regexp.MustCompile(`(?m)^  ["']?([\w-]+)["']?:`)
	if len(others) > 0 {
		slices.Sort(others)
		return "it also starts on " + others[0] + ", and CI starts only when asked for"
	}
	jobs := section("jobs")
	at := key.FindAllStringSubmatchIndex(jobs, -1)
	for n, m := range at {
		body := jobs[m[1]:]
		if n+1 < len(at) {
			body = jobs[m[1]:at[n+1][0]]
		}
		limit := regexp.MustCompile(`(?m)^    timeout-minutes:[ \t]*([^#\r\n]*)`).FindStringSubmatch(body)
		if limit == nil && !regexp.MustCompile(`(?m)^    uses:`).MatchString(body) {
			return "the job " + jobs[m[2]:m[3]] + " has no timeout-minutes"
		} else if limit != nil {
			minutes, err := strconv.Atoi(strings.TrimSpace(limit[1]))
			if err != nil { // an expression such as ${{ vars.T }} is no limit the gate can read (P057, 26 December 2026)
				return fmt.Sprintf("the job %s has a time limit the gate cannot read (%s): none may run longer than 60, and the limit is a whole number of minutes", jobs[m[2]:m[3]], strings.TrimSpace(limit[1]))
			} else if minutes > 60 {
				return fmt.Sprintf("the job %s may run %d minutes, and none may run longer than 60", jobs[m[2]:m[3]], minutes)
			}
		}
	}
	return ""
}

func ciStartable(repo, sha string) string {
	wf, _, err := dispatchWorkflow(repo, sha)
	if err != nil {
		return err.Error()
	}
	text, ok := readCommitFile(repo, sha, ".github/workflows/"+wf)
	if !ok {
		return fmt.Sprintf("the CI workflow .github/workflows/%s is not in this commit", wf)
	}
	// RightKit's door finds the gate's run by the request id in its name (rightkit docs/CI.md, gate-start-binding.mjs gateStartRequestId): the run-name must carry inputs.request_id
	// in an expression, a fallback after it allowed (RightKit's own: rightkit-shared-ci ${{ inputs.request_id || github.event_name }}), never in a comment.
	if !regexp.MustCompile(`(?m)^run-name[ \t]*:[^#\n]*\$\{\{[ \t]*inputs\.request_id\b[^}#\n]*\}\}`).MatchString(text) {
		return fmt.Sprintf("the CI workflow %s cannot be started by the gate: its run-name does not carry ${{ inputs.request_id }}, by which RightKit finds the run", wf)
	}
	if why := ciPolicy(text); why != "" {
		return fmt.Sprintf("the CI workflow %s cannot be started by the gate: %s", wf, why)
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

// Check after Class A and again immediately before dispatch in case visibility changed.
func remoteSource(repo, sha string) (string, string) {
	origin, _ := gitLine(repo, "remote", "get-url", "origin")
	if !githubSlug.MatchString(origin) {
		return "", "origin is not a GitHub repository, so whether it is public cannot be verified: CI is not started"
	}
	slug := githubSlug.FindStringSubmatch(origin)[1]
	if priv, err := ghRun("api", "repos/"+slug, "--jq", ".private"); err != nil || priv != "false" {
		return "", either(err == nil, "a private repository is not built by CI: build on your local Dell/Mac", "could not verify whether "+slug+" is public: "+fmt.Sprint(err))
	}
	if onGH, err := ghRun("api", "repos/"+slug+"/commits/"+sha, "--jq", ".sha"); err != nil || onGH != sha {
		return "", "commit is not on GitHub yet: push it, then run --to ci again"
	}
	return slug, ""
}

// ghDispatch starts the workflow with the three inputs it needs, and gives gh's answer: the run it started.
func ghDispatch(slug, wf, ref, requestID, sha, tree string) (string, int, bool) {
	return ghCall(120*time.Second, "api", "-i", "-X", "POST", "-H", "X-GitHub-Api-Version: "+ghAPIVersion,
		"repos/"+slug+"/actions/workflows/"+wf+"/dispatches", "-f", "ref="+ref,
		"-f", "inputs[request_id]="+requestID, "-f", "inputs[expected_sha]="+sha, "-f", "inputs[expected_tree]="+tree)
}

// ciStart is the request to start CI for one commit, written before its dispatch is posted (26 December 2026). Its state is posting (GitHub's
// answer is unknown, and the request id is what finds a run), posted (GitHub named the run) or ended (the run completed).
type ciStart struct {
	Schema        string `json:"schema"`
	Commit        string `json:"commit"`
	Tree          string `json:"tree"`
	Workflow      string `json:"workflow"`
	RequestID     string `json:"request_id"`
	Attempt       int    `json:"attempt"`
	State         string `json:"state"`
	WorkflowRunID int64  `json:"workflow_run_id"`
	Posted        string `json:"posted_at,omitempty"` // when the attempt was posted (RFC 3339): a young unknown answer is not sent again at once
}

// settleWindow is how long an unknown answer is waited on before its request may post again: a run GitHub accepted can show late (26 December 2026).
const settleWindow = 2 * time.Minute

// settling says that a posting attempt is young enough that GitHub may still be about to show its run. A record with no readable time is old.
func settling(start ciStart) bool {
	posted, err := time.Parse(time.RFC3339Nano, start.Posted)
	return err == nil && time.Since(posted) < settleWindow
}

// startFile is where the request for this commit's CI is kept, next to its receipt.
func startFile(r *stageRun) string { return resultFile(r.rkey, r.tree, "start-"+r.sha) }

// liveStatus is what a run that has not ended says of itself on GitHub.
var liveStatus = map[string]bool{"queued": true, "in_progress": true, "waiting": true, "requested": true, "pending": true}

// ghReadWait is how long one read of GitHub through gh may take before it is a failed read (26 December 2026).
var ghReadWait = 30 * time.Second

// newestRun is the newest run of the workflow on the commit that keep accepts by its title and status, 0 when GitHub shows none. An error says the
// runs could not be read, which is not the same as none.
func newestRun(slug, wf, sha string, keep func(title, status string) bool) (int64, error) {
	out, code, ok := ghCall(ghReadWait, "api", "-H", "X-GitHub-Api-Version: "+ghAPIVersion, "repos/"+slug+"/actions/workflows/"+wf+"/runs?head_sha="+sha+"&per_page=100")
	var listed struct {
		Runs []struct {
			ID     int64  `json:"id"`
			Head   string `json:"head_sha"`
			Title  string `json:"display_title"`
			Status string `json:"status"`
		} `json:"workflow_runs"`
	}
	if !ok || code != 0 {
		return 0, fmt.Errorf("gh could not read the runs (ok=%v code=%d): %s", ok, code, out)
	}
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		return 0, fmt.Errorf("GitHub's runs are not readable: %v", err)
	}
	var newest int64
	for _, run := range listed.Runs {
		if run.Head == sha && keep(run.Title, run.Status) {
			newest = max(newest, run.ID)
		}
	}
	return newest, nil
}

// runAppearWait is how long GitHub may take to show a posted run before none is found (a second start would follow), and runLookEvery the pause between looks.
var runAppearWait, runLookEvery = 20 * time.Second, 2 * time.Second

// pollRun asks find every runLookEvery for up to runAppearWait, and stops at the first find. It gives the run's id, or 0 with the error of the last look when that
// look could not be read (a readable look that finds none gives 0 and no error).
func pollRun(find func() (int64, error)) (int64, error) {
	var problem error
	for end := time.Now().Add(runAppearWait); ; time.Sleep(runLookEvery) {
		id, err := find()
		if id > 0 {
			return id, nil
		}
		problem = err
		if !time.Now().Before(end) || stopping.Load() {
			return 0, problem
		}
	}
}

// startedRun looks for the run of a request, by its request id in the title.
func startedRun(slug, wf, sha, requestID string) (int64, error) {
	return pollRun(func() (int64, error) {
		return newestRun(slug, wf, sha, func(title, _ string) bool { return strings.Contains(title, requestID) })
	})
}

// liveRun looks for a run of the commit that has not ended, whatever its request: a record that cannot be read has no request id to look for.
func liveRun(slug, wf, sha string) (int64, error) {
	return pollRun(func() (int64, error) {
		return newestRun(slug, wf, sha, func(_, status string) bool { return liveStatus[status] })
	})
}

// answerStatus is the HTTP status gh names in its error, as in "gh: Not Found (HTTP 404)".
var answerStatus = regexp.MustCompile(`HTTP(?:/\d(?:\.\d)?)? (\d{3})\b`)

// refusedByGitHub says that GitHub answered with a 4xx: it started no run, so the request is over and nothing is looked for.
func refusedByGitHub(answer string) bool {
	m := answerStatus.FindStringSubmatch(answer)
	return m != nil && m[1][0] == '4'
}

// startRun records the request for this commit's CI before it is posted, and gives it with the run it names. A request whose answer is unknown
// is cleared up by GitHub's runs first: the same request asked again looks for its run before it sends once more. Nothing sent is sent twice.
func (r *stageRun) startRun(slug, wf, ref string) (ciStart, string) {
	path := startFile(r)
	start := ciStart{}
	if isFile(path) && (json.Unmarshal([]byte(readText(path)), &start) != nil || start.RequestID == "" || start.Commit != r.sha || start.Tree != r.tree) {
		// Without a request id, GitHub's runs are looked for by state: a live run of this commit is bound, and otherwise a new request replaces the record.
		id, err := liveRun(slug, wf, r.sha)
		if id == 0 && err != nil {
			return start, "the start record " + path + " cannot be read, and GitHub's runs could not be read either: ask again. " + err.Error()
		}
		if id > 0 {
			start = ciStart{Schema: "rustright.ci-start/1", Commit: r.sha, Tree: r.tree, Workflow: wf, RequestID: newID(), Attempt: 1, State: "posted", WorkflowRunID: id}
			if err := writeJSON(path, start); err != nil {
				return start, fmt.Sprintf("could not replace the start record: %v", err)
			}
			eprint(fmt.Sprintf("the start record %s cannot be read: GitHub shows run %d of this commit live, so it is bound and watched, and the record is replaced", path, id))
			return start, ""
		}
		eprint(fmt.Sprintf("the start record %s cannot be read: GitHub shows no live run of this commit, so a new request is posted and the record is replaced", path))
		start = ciStart{}
	}
	switch {
	case start.State == "posting" || start.State == "posted" && start.WorkflowRunID == 0:
		// An earlier answer is unknown: its run is looked for by the request id, and a look that cannot be read stops the request.
		id, err := startedRun(slug, wf, r.sha, start.RequestID)
		if id == 0 && err != nil {
			return start, "GitHub's runs could not be read, so whether the earlier request started a run is unknown: ask again. " + err.Error()
		}
		if id > 0 {
			start.State, start.WorkflowRunID = "posted", id
			if err := writeJSON(path, start); err != nil {
				return start, fmt.Sprintf("could not record run %d: %v", id, err)
			}
		} else if stopping.Load() { // stopped by the user during the look: nothing is sent, and the request stays open (26 December 2026)
			return start, "stopped while GitHub's runs were looked for: request " + start.RequestID + " is still open, and nothing was sent. Ask again to look and send"
		} else if settling(start) { // an empty look of a young attempt: GitHub may still be about to show its run, so nothing is sent yet
			return start, "GitHub shows no run of request " + start.RequestID + " yet, and it was sent at " + start.Posted + ": it may still be about to show one, so nothing is sent within two minutes of that. Ask again shortly"
		}
	case start.State == "posted":
		return start, ""
	default:
		start = ciStart{Schema: "rustright.ci-start/1", Commit: r.sha, Tree: r.tree, Workflow: wf, RequestID: newID()}
	}
	if start.State == "posted" {
		return start, ""
	}
	start.Attempt++
	start.State = "posting"
	start.Posted = time.Now().UTC().Format(time.RFC3339Nano)
	if err := writeJSON(path, start); err != nil {
		return start, fmt.Sprintf("could not record the start: %v", err)
	}
	answer, code, answered := ghDispatch(slug, wf, ref, start.RequestID, r.sha, r.tree)
	// GitHub's limit on a start is waited out, as its reads are (stages.go): nothing was started, so the same request is sent again (26 December 2026).
	for waited, again := time.Duration(0), 0; answered && code != 0; again++ {
		wait, limit := limited(answer, time.Now(), again)
		if !limit {
			break
		}
		if waited+wait > dispatchLimitBound {
			return start, "GitHub kept limiting the dispatch: nothing was started, and request " + start.RequestID + " is still open. Ask again shortly"
		}
		eprint(fmt.Sprintf("GitHub limits requests: the dispatch is sent again at %s", time.Now().Add(wait).Format("15:04:05")))
		for end := time.Now().Add(wait); time.Now().Before(end) && !stopping.Load(); time.Sleep(100 * time.Millisecond) {
		}
		if stopping.Load() {
			return start, "stopped while GitHub limited the dispatch: request " + start.RequestID + " is still open, and nothing was started. Ask again to send"
		}
		waited += wait
		answer, code, answered = ghDispatch(slug, wf, ref, start.RequestID, r.sha, r.tree)
	}
	var started struct {
		ID int64 `json:"workflow_run_id"`
	}
	switch {
	case answered && code == 0 && json.Unmarshal([]byte(dispatchBody(answer)), &started) == nil && started.ID > 0:
		start.State, start.WorkflowRunID = "posted", started.ID
	case answered && code != 0 && refusedByGitHub(answer):
		start.State = "refused"                        // a request GitHub refused is over: the next ask for this commit is a new one
		if err := writeJSON(path, start); err != nil { // unrecorded, the record still says posting: the next ask sends the same request again (attack 24, 5)
			return start, "GitHub refused the dispatch, and started no run: " + answer + "\nthe refusal could not be recorded: " + err.Error() + "; the next ask sends the same request again"
		}
		return start, "GitHub refused the dispatch, and started no run: " + answer
	default:
		id, err := startedRun(slug, wf, r.sha, start.RequestID)
		if id == 0 {
			if stopping.Load() {
				return start, "stopped while GitHub's answer to the dispatch was looked into: request " + start.RequestID + " is still open. Ask again to look first"
			}
			if err != nil {
				return start, "GitHub's answer to the dispatch is unknown, and the runs could not be read: ask again, and that request looks first. " + err.Error() + "\n" + answer
			}
			return start, fmt.Sprintf("GitHub's answer to the dispatch is unknown, and GitHub shows no run for request %s: ask again, and that request looks first\n%s", start.RequestID, answer)
		}
		start.State, start.WorkflowRunID = "posted", id
	}
	if err := writeJSON(path, start); err != nil {
		return start, fmt.Sprintf("could not record run %d: %v", start.WorkflowRunID, err)
	}
	return start, ""
}
