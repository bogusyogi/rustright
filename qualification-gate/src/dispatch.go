// One-Door Rev 5 (B04 / Section 6): gate-internal CI dispatch and GitHub anomaly notes.
package main

import (
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

var (
	validWorkflowName = regexp.MustCompile(`^[A-Za-z0-9._-]+\.(yml|yaml)$`)
	validRef          = regexp.MustCompile(`^[A-Za-z0-9._/][A-Za-z0-9._/-]*$`) // a branch name: no flag, nothing a shell reads
	githubSlug        = regexp.MustCompile(`github\.com[:/]+([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+?)(?:\.git)?/?$`)
)

func ghRun(args ...string) (string, error) {
	out, code, ok := ghCall(30*time.Second, args...)
	return out, either[error](ok && code == 0, nil, fmt.Errorf("gh %s failed (ok=%v code=%d): %s", strings.Join(args, " "), ok, code, out))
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
		return "", "", fmt.Errorf("the step list names no CI workflow: add a [ci] table with workflow = \"<file>.yml\" to .gate.toml")
	}
	// A run is of its ref's head, and the workflow refuses any other commit: one that heads a pushed branch of its own starts there.
	out, _ := git(repo, "for-each-ref", "--points-at", sha, "--format=%(refname:lstrip=3)", "refs/remotes/origin")
	if heads := slices.DeleteFunc(strings.Fields(out), func(b string) bool { return b == "HEAD" || !validRef.MatchString(b) }); len(heads) > 0 && !slices.Contains(heads, cfg.CI.Ref) {
		return cfg.CI.Workflow, heads[0], nil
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
	// RightKit's door finds the gate's run by the request id in its name (rightkit docs/CI.md, gate-start-binding.mjs gateStartRequestId): the run-name must carry inputs.request_id
	// in an expression, a fallback after it allowed (RightKit's own: rightkit-shared-ci ${{ inputs.request_id || github.event_name }}), never in a comment.
	if !regexp.MustCompile(`(?m)^run-name[ \t]*:[^#\n]*\$\{\{[ \t]*inputs\.request_id\b[^}#\n]*\}\}`).MatchString(text) {
		return fmt.Sprintf("the CI workflow %s cannot be started by the gate: its run-name does not carry ${{ inputs.request_id }}, by which RightKit finds the run", wf)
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
	return ghCall(120*time.Second, "api", "-X", "POST", "-H", "X-GitHub-Api-Version: "+ghAPIVersion,
		"repos/"+slug+"/actions/workflows/"+wf+"/dispatches", "-f", "ref="+ref,
		"-f", "inputs[request_id]="+requestID, "-f", "inputs[expected_sha]="+sha, "-f", "inputs[expected_tree]="+tree)
}
