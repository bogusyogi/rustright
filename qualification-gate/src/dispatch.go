// One-Door Rev 5 (B04 / Section 6): gate-internal CI dispatch and GitHub anomaly notes.
package main

import (
	"fmt"
	"net/http"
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
	githubSlug        = regexp.MustCompile(`^(?i:(?:(?:https?|ssh|git)://(?:[^/@\s]+@)?github\.com/|(?:[^/@:\s]+@)?github\.com:))([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+?)(?:\.git)?/?$`)
	limitHeader       = regexp.MustCompile(`(?im)^(x-ratelimit-remaining|x-ratelimit-reset):[ \t]*(\d+)[ \t]*$`)
	retryAfter        = regexp.MustCompile(`(?im)^retry-after:[ \t]*([^\n]*)$`)
	limitStatus       = regexp.MustCompile(`^HTTP/[1-3](?:\.\d)? (403|429)\b`) // GitHub speaks 2.0, and a proxy between may speak 1.1
)

// limited says that GitHub asks us to come back later, and after how long. A refusal for want of a right is a 403 as well, and no wait helps it.
func limited(answer string, now time.Time, again int) (time.Duration, bool) {
	head, body, _ := strings.Cut(strings.ReplaceAll(answer, "\r\n", "\n"), "\n\n")
	says := map[string]int64{"x-ratelimit-remaining": -1}
	for _, m := range limitHeader.FindAllStringSubmatch(head, -1) {
		says[strings.ToLower(m[1])], _ = strconv.ParseInt(m[2], 10, 64)
	}
	status := limitStatus.FindStringSubmatch(head)
	var retry string
	if m := retryAfter.FindStringSubmatch(head); m != nil {
		retry = strings.Trim(m[1], " \t")
	}
	after, numeric := strconv.ParseUint(retry, 10, 64)
	date, dated := http.ParseTime(retry)
	switch {
	case status == nil || status[1] == "403" && numeric != nil && after == 0 && dated != nil && !strings.Contains(strings.ToLower(body), "rate limit"):
		return 0, false
	case numeric == nil || after > 0: // ParseUint saturates on overflow.
		return max(time.Second, time.Duration(min(after, (1<<63-1)/uint64(time.Second)))*time.Second), true
	case dated == nil:
		return max(time.Second, date.Sub(now)), true
	case says["x-ratelimit-remaining"] == 0 && says["x-ratelimit-reset"] > 0:
		return max(time.Second, time.Unix(min(says["x-ratelimit-reset"], (1<<63)-2)+1, 0).Sub(now)), true
	}
	return min(time.Minute<<min(again, 4), 15*time.Minute), true // GitHub's own advice where it names no time: a minute, and longer each time
}

func ghRun(args ...string) (string, error) {
	out, code, ok := ghCall(30*time.Second, args...)
	return out, either[error](ok && code == 0, nil, fmt.Errorf("gh %s failed (ok=%v code=%d): %s", strings.Join(args, " "), ok, code, out))
}

// ghAPIVersion is the REST version whose dispatch answer names the run it started (workflow_run_id).
const ghAPIVersion = "2026-03-10"

// ghCall gives stdout alone on success, both streams on failure for diagnostics, the exit code, and
// whether the process answered within the limit.
func ghCall(limit time.Duration, args ...string) (string, int, bool) {
	c := exec.Command("gh", append(args, "--hostname", "github.com")...) // the verified origin, not gh's default host
	quiet(c)
	var errOut strings.Builder
	c.Stderr = &errOut
	code, out, ok := capture(c, limit)
	return strings.TrimSpace(out + either(ok && code == 0, "", errOut.String())), code, ok
}

// dispatchRef prefers a remote-tracking branch heading the request at send time.
func (r *stageRun) dispatchRef() string {
	out, _ := git(r.repo, "for-each-ref", "--points-at", r.sha, "--format=%(refname:lstrip=3)", "refs/remotes/origin")
	if heads := slices.DeleteFunc(strings.Fields(out), func(b string) bool { return b == "HEAD" || !validRef.MatchString(b) }); len(heads) > 0 && !slices.Contains(heads, r.cfg.CI.Ref) {
		return heads[0]
	}
	return r.cfg.CI.Ref
}

// workflowBlock reads one plain block mapping in the fixed two-space workflow layout.
func workflowBlock(text, indent, name string) string {
	header := fmt.Sprintf(`(?m)^%s(?:%s|"%s"|'%s')[ \t]*:[ \t]*(?:#[^\n]*)?\r?\n`, indent, name, name, name)
	children := `((?:(?:` + indent + `  [^\n]*|[ \t]*(?:#[^\n]*)?\r?)(?:\n|$))*)`
	if m := regexp.MustCompile(header+children).FindAllStringSubmatch(text, 2); len(m) == 1 {
		return m[0][1]
	}
	return ""
}

var inputName = regexp.MustCompile(`(?m)^      (?:([\w-]+)|"([\w-]+)"|'([\w-]+)')[ \t]*:`)
var inputRequired = regexp.MustCompile(`(?mi)^        (?:required|"required"|'required')[ \t]*:[ \t]*true(?:[ \t]+(?:#[^\r\n]*)?)?\r?$`)
var callInputType = regexp.MustCompile(`(?m)^        (?:type|"type"|'type')[ \t]*:[ \t]*(?:(boolean|number|string|"boolean"|"number"|"string"|'boolean'|'number'|'string')(?:[ \t]+(?:#[^\r\n]*)?)?|[^\r\n]*)\r?$`)
var callNumber = regexp.MustCompile(`(?i)^[-+]?(?:0x[\da-f]+|0o[0-7]+|(?:\d+(?:\.\d*)?|\.\d+)(?:e[-+]?\d+)?|\.inf|\.nan)$`)
var workflowKey = regexp.MustCompile(`(?m)^  ["']?([\w-]+)["']?[ \t]*:`)

func calledInputs(declared, body string) string {
	inputs, with := workflowBlock(declared, "    ", "inputs"), workflowBlock(body, "    ", "with")
	if regexp.MustCompile(`(?m)^    (?:inputs|"inputs"|'inputs')[ \t]*:`).MatchString(declared) && !inputName.MatchString(inputs) || regexp.MustCompile(`(?m)^    (?:with|"with"|'with')[ \t]*:`).MatchString(body) && with == "" {
		return "cannot verify reusable workflow input mapping"
	}
	pair := regexp.MustCompile(inputName.String() + `[ \t]*([^# |>[{*!&\r\n][^#\r\n]*)(?:[ \t]*#.*)?\r?$`)
	bound := map[string]string{}
	for _, m := range pair.FindAllStringSubmatch(with, -1) {
		name := strings.Join(m[1:4], "")
		if _, exists := bound[name]; exists || workflowBlock(inputs, "      ", name) == "" {
			return "caller supplies undeclared or duplicate input " + name
		}
		bound[name] = strings.TrimSpace(m[4])
	}
	if strings.TrimSpace(regexp.MustCompile(`(?m)^ *#.*$`).ReplaceAllString(pair.ReplaceAllString(with, ""), "")) != "" {
		return "cannot verify caller input mapping"
	}
	for _, m := range inputName.FindAllStringSubmatch(inputs, -1) {
		name := strings.Join(m[1:], "")
		spec := workflowBlock(inputs, "      ", name)
		types := callInputType.FindAllStringSubmatch(spec, 2)
		if len(types) != 1 || types[0][1] == "" {
			return "cannot verify type declaration for reusable input " + name
		}
		if value, supplied := bound[name]; !supplied && inputRequired.MatchString(spec) {
			return "caller lacks required input " + name
		} else if supplied && !strings.Contains(value, "${{") {
			kind := "string"
			switch {
			case slices.Contains([]string{"true", "True", "TRUE", "false", "False", "FALSE"}, value):
				kind = "boolean"
			case callNumber.MatchString(value):
				kind = "number"
			case slices.Contains([]string{"null", "Null", "NULL", "~"}, value):
				kind = "null"
			}
			if kind != strings.Trim(types[0][1], `"'`) {
				return "caller supplies incompatible literal type for reusable input " + name
			}
		}
	}
	return ""
}

// ciPolicy enforces manual dispatch and a one-hour maximum for native jobs (L182, L191, L198).
func ciPolicy(text string, called func(string) (string, bool), seen map[string]string) string {
	for _, m := range workflowKey.FindAllStringSubmatch(workflowBlock(text, "", "on"), -1) {
		if m[1] != "workflow_dispatch" && m[1] != "workflow_call" {
			return "it also starts on " + m[1] + ", and CI starts only when asked for"
		}
	}
	// Only the fixed block layout is supported; don't infer limits from other YAML forms.
	jobs := regexp.MustCompile(`(?m)^[ \t]*(?:#[^\n]*)?\r?$`).ReplaceAllString(workflowBlock(text, "", "jobs"), "")
	job := regexp.MustCompile(`(?m)^  (?:[\w-]+|"[\w-]+"|'[\w-]+')[ \t]*:[ \t]*(?:#[^\n]*)?\r?$`)
	at := job.FindAllStringIndex(jobs, -1)
	if len(at) == 0 || regexp.MustCompile(`(?m)^(?: {0,3}[^ \t\r\n]| {0,3}\t)`).MatchString(job.ReplaceAllString(jobs, "")) {
		return "jobs must be a block mapping with two-space job keys and four-space job properties"
	}
	limit := regexp.MustCompile(`(?m)^    (?:timeout-minutes|"timeout-minutes"|'timeout-minutes')[ \t]*:[ \t]*([^\r\n]*)`)
	const reusable = `(?:\./\.github/workflows/[\w.-]+\.ya?ml|[\w.-]+/[\w.-]+/\.github/workflows/[\w.-]+\.ya?ml@[\w./-]+)`
	call := regexp.MustCompile(`(?m)^    (?:uses|"uses"|'uses')[ \t]*:[ \t]+('` + reusable + `'|"` + reusable + `"|` + reusable + `)(?:[ \t]+(?:#[^\r\n]*)?)?\r?$`)
	const minutes = `(?:[1-9]|[1-5][0-9]|60)`
	// The fixed RightKit gate-start conditional also proves both possible values.
	valid := regexp.MustCompile(`^(?:` + minutes + `|\$\{\{ needs\.plan\.outputs\.gate_start == 'true' && ` + minutes + ` \|\| ` + minutes + ` \}\})(?:[ \t]+(?:#.*)?)?$`)
	at = append(at, []int{len(jobs)})
	for n, m := range at[:len(at)-1] {
		body := jobs[m[1]:at[n+1][0]]
		limits, calls := limit.FindAllStringSubmatch(body, 2), call.FindAllStringSubmatch(body, 2)
		if len(calls) == 0 && len(limits) == 1 && valid.MatchString(limits[0][1]) {
			continue
		}
		if len(limits) == 0 && len(calls) == 1 {
			if target, local := strings.CutPrefix(strings.Trim(calls[0][1], `"'`), "./"); local {
				if declared, exists := seen[target]; exists && declared == "\x00" {
					return "reusable workflow cycle at " + target
				} else if !exists {
					child, ok := called(target)
					if !ok || len(seen) == 64 {
						return either(ok, "too many reusable workflows at "+target, target+" is not in this commit")
					}
					on := workflowBlock(child, "", "on")
					if len(regexp.MustCompile(`(?m)^  (?:workflow_call|"workflow_call"|'workflow_call')[ \t]*:[ \t]*(?:#[^\n]*)?\r?$`).FindAllStringIndex(on, 2)) != 1 {
						return target + " must declare one workflow_call block"
					}
					seen[target] = "\x00" // Visiting.
					if why := ciPolicy(child, called, seen); why != "" {
						return target + ": " + why
					}
					seen[target] = workflowBlock(on, "  ", "workflow_call")
				}
				if why := calledInputs(seen[target], body); why != "" {
					return target + ": " + why
				}
			}
			continue
		}
		return "the job " + strings.TrimSpace(jobs[m[0]:m[1]]) + " needs one provable timeout-minutes from 1 through 60"
	}
	return ""
}

// ciStartable checks the workflow before Class A, before an invalid dispatch can waste a build.
func (r *stageRun) ciStartable() string {
	if r.cfg.CI == nil {
		return "the step list names no CI workflow: add a [ci] table with workflow = \"<file>.yml\" to .gate.toml"
	}
	wf := r.cfg.CI.Workflow
	text, ok := readCommitFile(r.repo, r.sha, ".github/workflows/"+wf)
	if !ok {
		return fmt.Sprintf("the CI workflow .github/workflows/%s is not in this commit", wf)
	}
	// RightKit finds the run by its literal request ID; also allow its fixed fallback for non-Gate requests.
	if !regexp.MustCompile(`(?m)^run-name[ \t]*:[^#\n]*\$\{\{[ \t]*inputs\.request_id(?:[ \t]*\|\|[ \t]*github\.event_name)?[ \t]*\}\}`).MatchString(text) {
		return fmt.Sprintf("the CI workflow %s cannot be started by the gate: its run-name does not carry ${{ inputs.request_id }}, by which RightKit finds the run", wf)
	}
	original := text // Descend one level at a time; only direct keys count.
	for level, key := range []string{"on", "workflow_dispatch", "inputs"} {
		if text = workflowBlock(text, strings.Repeat("  ", level), key); text == "" {
			return fmt.Sprintf("the CI workflow %s needs one workflow_dispatch trigger with an inputs mapping (check %s)", wf, key)
		}
	}
	inputType := regexp.MustCompile(`(?m)^ {8,}(?:type|"type"|'type')[ \t]*:[ \t]*(?:(string|"string"|'string')(?:[ \t]+(?:#[^\r\n]*)?)?|[^\r\n]*)\r?$`)
	used := []string{"expected_sha", "expected_tree", "request_id"}
	if bad := slices.DeleteFunc(slices.Clone(used), func(input string) bool {
		block := workflowBlock(text, "      ", input)
		types := inputType.FindAllStringSubmatch(block, 2)
		return block != "" && (len(types) == 0 || len(types) == 1 && types[0][1] != "")
	}); len(bad) > 0 {
		return fmt.Sprintf("the CI workflow %s cannot be started by the gate: it needs string inputs %s", wf, strings.Join(bad, ", "))
	}
	defaulted := regexp.MustCompile(`(?m)^        (?:default|"default"|'default')[ \t]*:[ \t]*[^ \t#\r\n]`)
	for _, m := range inputName.FindAllStringSubmatch(text, -1) {
		name := strings.Join(m[1:], "")
		if spec := workflowBlock(text, "      ", name); spec == "" || !slices.Contains(used, name) && inputRequired.MatchString(spec) && !defaulted.MatchString(spec) {
			return fmt.Sprintf("the CI workflow %s has an input %s that the gate cannot supply", wf, name)
		}
	}
	if why := ciPolicy(original, func(path string) (string, bool) { return readCommitFile(r.repo, r.sha, path) }, map[string]string{}); why != "" {
		return fmt.Sprintf("the CI workflow %s cannot be started by the gate: %s", wf, why)
	}
	return ""
}

// Check before Class A and again before dispatch; an admitted destination cannot change.
func remoteSource(repo, sha, ref, admitted string) (string, string) {
	origin, _ := gitLine(repo, "remote", "get-url", "origin")
	match := githubSlug.FindStringSubmatch(origin)
	if stopped := admitted != "" && stopping.Load(); stopped || match == nil || admitted != "" && !strings.EqualFold(match[1], admitted) {
		return "", either(stopped, "the gate was told to stop before dispatch; no hosted run was started",
			either(match == nil, "CI is started only for a GitHub repository whose visibility the gate can check, and origin is not one", "origin changed after CI admission: ask again for the current repository"))
	}
	slug := match[1]
	if priv, err := ghRun("api", "repos/"+slug, "--jq", ".private"); err != nil || priv != "false" {
		return "", either(err == nil, "a private repository is not built by CI: build on your local Dell/Mac", "could not verify whether "+slug+" is public: "+fmt.Sprint(err))
	}
	if head, err := ghRun("api", "repos/"+slug+"/git/ref/heads/"+ref, "--jq", ".object.sha"); err != nil || head != sha {
		if commit, err := ghRun("api", "repos/"+slug+"/commits/"+sha, "--jq", ".sha"); err != nil || commit != sha {
			return "", "commit is not on GitHub yet: push it, then run --to ci again"
		}
		return "", "could not verify GitHub branch " + ref + " still heads " + sha + ": check origin and fetch before trying again"
	}
	return slug, ""
}
