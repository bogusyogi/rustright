// One-Door Rev 5 (B04 / Section 6): gate-internal CI dispatch and GitHub anomaly notes.
package main

import (
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	ciDispatchTimeoutS = 120.0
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

type ClassACounts struct {
	Total   int `json:"total"`
	Cached  int `json:"cached"`
	Ran     int `json:"ran"`
	Failed  int `json:"failed"`
	Skipped int `json:"skipped"`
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

// ghDispatch starts the workflow with the three inputs it needs, and gives gh's answer: the run it started.
func ghDispatch(slug, wf, ref, requestID, sha, tree string) (string, int, bool) {
	return ghCall(time.Duration(ciDispatchTimeoutS)*time.Second, "api", "-X", "POST", "-H", "X-GitHub-Api-Version: "+ghAPIVersion,
		"repos/"+slug+"/actions/workflows/"+wf+"/dispatches", "-f", "ref="+ref,
		"-f", "inputs[request_id]="+requestID, "-f", "inputs[expected_sha]="+sha, "-f", "inputs[expected_tree]="+tree)
}
