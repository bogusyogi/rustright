// The 0.6.1 stages, run in this process with no service: Stage 1 `gate preflight`. Each stage leaves one atomic
// result file under <GATE_HOME>/results/<repo_key>/<commit>/, and the next stage reads the one before it.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
)

// resultFile is where a stage leaves its answer for a commit.
func resultFile(rkey, sha, name string) string { return p("results", rkey, sha, name+".json") }

// resultDigest is the digest of a stage's result file, the next stage's proof of what it stands on ("" when there is none).
func resultDigest(rkey, sha, name string) string {
	raw, err := os.ReadFile(resultFile(rkey, sha, name))
	return either(err == nil, sha256Hex(raw), "")
}

// stageRun is what Stage 1 settles about a commit.
type stageRun struct {
	repo, sha, tree, rkey, source string
	cfg                           *Config
	classA                        M
	preflight                     M
	hostFault                     bool // every failed check failed for want of a program on this machine
}

// refusal is a request the stages cannot start: a usage or precondition fault, exit 2.
type refusal struct{ text string }

func (r refusal) Error() string { return r.text }

// openRun finds the repository, the commit and the step list in force.
func openRun(a *parsed) (*stageRun, error) {
	repo, err := repoFromArgs(a.pos)
	if err != nil {
		return nil, refusal{fmt.Sprintf("not a git repository: %v", err)}
	}
	sha, err := headOf(repo)
	if rev := a.one("commit", ""); err == nil && rev != "" {
		sha, err = resolveRev(repo, rev)
	}
	if err != nil {
		return nil, refusal{fmt.Sprintf("no such commit: %v", err)}
	}
	run := &stageRun{repo: repo, sha: sha}
	if run.tree, err = treeOf(repo, sha); err != nil {
		return nil, refusal{fmt.Sprintf("no such commit: %v", err)}
	}
	if run.rkey, err = repoKey(repo); err != nil {
		return nil, refusal{"could not name the repository: " + err.Error()}
	}
	if run.cfg, run.source, err = resolveConfig(repo, sha); err != nil {
		if bad, ok := err.(*ConfigError); ok {
			return nil, refusal{"the step list has problems:\n  " + strings.Join(bad.Problems, "\n  ")}
		}
		return nil, refusal{err.Error()}
	}
	return run, nil
}

// preflightPassed is a stored Stage 1 pass for this commit and tree that every check still stands on.
func (r *stageRun) preflightPassed() bool {
	doc := readJSON(resultFile(r.rkey, r.sha, "preflight"))
	return str(doc, "status") == "pass" && str(doc, "commit") == r.sha && str(doc, "tree") == r.tree && classAPassed(r.repo, r.sha, r.cfg)
}

// runWorkspace runs one workspace of the commit in this process, and answers with what it did. A fault in it is a
// failed workspace and not a dead gate.
func runWorkspace(job M) (result M) {
	defer func() {
		if r := recover(); r != nil {
			result = M{"status": "fail", "steps": []M{}, "reason": fmt.Sprintf("the gate stopped on an error: %v", r)}
		}
	}()
	return execute(job, p("jobs", str(job, "id")))
}

// preflight is Stage 0 and 1: the snapshot, and every check of the commit under the rustc tripwire. A check that
// passed for the same inputs is not run again. It writes snapshot.json and preflight.json.
func (r *stageRun) runPreflight() error {
	started := now()
	r.cfg.probeOnly, r.cfg.deadline = true, started+stepTimeoutS
	if err := r.cfg.checkContext(false, "check", nil); err != nil {
		return refusal{"could not fingerprint the machine: " + err.Error()}
	}
	logDir := p("logs", "checks", r.rkey, r.sha[:12])
	classA, err := classARun(r.repo, r.sha, r.cfg, r.rkey, logDir, started+stepTimeoutS)
	if err != nil {
		return refusal{err.Error()}
	}
	checks, pass, noTool := []M{}, 0, 0
	for _, row := range objs(classA["checks"]) {
		noTool += either(row["reason"] == "tool-missing", 1, 0)
		status := either(row["status"] == "pass" || row["status"] == "cached", "pass", "fail")
		pass += either(status == "pass", 1, 0)
		log := str(row, "log")
		if log == "" && status == "pass" && isFile(filepath.Join(logDir, str(row, "id")+".log")) {
			log = filepath.Join(logDir, str(row, "id")+".log")
		}
		seconds, _ := num(row, "seconds")
		checks = append(checks, M{"id": row["id"], "status": status, "seconds": seconds, "log": log, "cached": row["status"] == "cached"})
	}
	r.classA = classA
	r.preflight = M{"schema": "rustright.preflight/1", "commit": r.sha, "tree": r.tree, "status": either(pass == len(checks), "pass", "fail"),
		"checks": checks, "counts": M{"pass": pass, "fail": len(checks) - pass, "total": len(checks)}}
	r.hostFault = noTool > 0 && noTool == len(checks)-pass
	if err := writeJSON(resultFile(r.rkey, r.sha, "snapshot"), M{"schema": "rustright.snapshot/1", "repo": r.repo, "repo_key": r.rkey,
		"commit": r.sha, "tree": r.tree, "steps_from": either(r.source == "commit: native-manifests", "native", strings.TrimPrefix(r.source, "commit: ")), "recorded_at": time.Now().UTC().Format(time.RFC3339)}); err != nil {
		return refusal{"could not write snapshot.json: " + err.Error()}
	}
	if err := writeJSON(resultFile(r.rkey, r.sha, "preflight"), r.preflight); err != nil {
		return refusal{"could not write preflight.json: " + err.Error()}
	}
	return nil
}

// refused prints why a stage did not start, and is exit 2.
func refused(a *parsed, err error) int {
	if a.flag["json"] {
		printJSON(M{"status": "refused", "error": err.Error()})
	} else {
		eprint("refused: " + err.Error())
	}
	return exitUsage
}

// cmdPreflight is `gate preflight [repo] [--commit SHA] [--dry-run] [--json]`: Stage 0 and 1, here, never through
// a service. --dry-run prints the step list the commit resolves to and touches no home.
func cmdPreflight(args []string) int {
	a, err := parseArgs(args, []string{"commit"}, []string{"dry-run", "json", "detach"})
	if err != nil || len(a.pos) > 1 {
		eprint("usage: gate preflight [repo] [--commit SHA] [--dry-run] [--detach] [--json]")
		return exitUsage
	}
	if a.flag["detach"] {
		return detachRun("preflight", a, args)
	}
	if a.flag["dry-run"] {
		return inspectSteps(a)
	}
	ensureHome()
	watchStopSignals()
	endOnStop = true
	run, err := openRun(a)
	if err != nil {
		return refused(a, err)
	}
	if _, err := run.preflightInTurn(true); err != nil {
		return refused(a, err)
	}
	return run.reportPreflight(a)
}

// preflightInTurn runs the checks. They compile nothing and only read the checkout, so a preflight waits for
// no build and for no preflight but one of the same commit, whose passes it then finds stored.
func (r *stageRun) preflightInTurn(must bool) (bool, error) {
	if !must && r.preflightPassed() {
		return true, nil
	}
	release, err := r.lockRepo(p("logs", "checks", r.rkey, r.sha[:12], "preflight.lock"), "the preflight of this same commit")
	if err != nil {
		return false, err
	}
	defer release()
	if !must && r.preflightPassed() {
		return true, nil
	}
	err = r.runPreflight()
	return err == nil && r.preflight["status"] == "pass", err
}

// lockRepo is one run at a time for what the lock names: the builds and tests of a repository share its outputs
// folders. A run waits for the one before it, and stops waiting when it is told to stop.
func (r *stageRun) lockRepo(path, what string) (func(), error) {
	lock := &OsLock{path: path}
	try, leave := lock.inTurn(what)
	defer leave()
	for ; !try(); time.Sleep(100 * time.Millisecond) {
		if stopping.Load() {
			return nil, refusal{"cancelled while it waited for " + what}
		}
	}
	return lock.release, nil
}

func (r *stageRun) reportPreflight(a *parsed) int {
	if a.flag["json"] {
		printJSON(r.preflight)
	} else {
		printRun(M{"commit": r.sha, "repo": r.repo, "steps_from": r.source, "class_a": r.classA, "status": either(r.preflight["status"] == "pass", "", "fail")})
	}
	if r.hostFault { // Node was not on PATH, and 80 checks were reported as broken code (RightPass, 22 December 2026)
		eprint("tool-missing: a program these checks start is not on PATH here. This says nothing about the code.")
		return exitUsage
	}
	return either(r.preflight["status"] == "pass", exitOK, exitFailed)
}

// cmdBuild is `gate build [repo] [--commit SHA] --workspace ID... [--to package] [--json]`: Stages 1 to 3 here.
// It exits 0 only when preflight.json, build.json and test.json all say pass.
func cmdBuild(args []string) int {
	a, err := parseArgs(args, []string{"commit", "workspace", "to"}, []string{"json", "detach"})
	if to := a.one("to", "build"); err != nil || len(a.pos) > 1 || to != "build" && to != "package" {
		eprint("usage: gate build [repo] [--commit SHA] --workspace ID... [--to package] [--detach] [--json]")
		return exitUsage
	}
	if a.flag["detach"] {
		return detachRun("build", a, args)
	}
	ensureHome()
	watchStopSignals()
	endOnStop = true
	run, err := openRun(a)
	if err != nil {
		return refused(a, err)
	}
	if main := mainFolder(run.repo); main != "" {
		return refused(a, buildsInOnePlace(run.repo, main))
	}
	holdFolder("build", run.repo, run.sha)
	defer func() { held.leave() }()
	selected, err := run.selected(a.val["workspace"], false)
	if err != nil {
		return refused(a, err)
	}
	if rest := run.notStoredBeside(selected); a.one("to", "build") == "package" && len(rest) > 0 {
		eprint("a release of this commit also needs, not named here and with no stored pass: " + strings.Join(rest, ", "))
	}
	unclaim, err := held.claimBuild(run.rkey, selected)
	if err != nil {
		return refused(a, err)
	}
	defer unclaim()
	if pass, err := run.preflightInTurn(false); err != nil {
		return refused(a, err)
	} else if !pass { // Stage 2 does not start on a commit that failed Stage 1
		return run.reportPreflight(a)
	}
	release, err := run.lockRepo(p("builds", run.rkey, "stage.lock"), "the build before it in this repository")
	if err != nil {
		return refused(a, err)
	}
	defer release()
	code, doc := run.buildAndTest(a.one("to", "build"), selected, !a.flag["json"])
	if a.flag["json"] {
		printJSON(doc)
	}
	return code
}

// notStoredBeside is the commit's other workspaces that no build of it has passed. A release asks for every one, which was
// found out only at signing, after a 20 minute build (HeardRight, 22 December 2026).
func (r *stageRun) notStoredBeside(selected []*Workspace) (rest []string) {
	build := readJSON(resultFile(r.rkey, r.sha, "build"))
	for i := range r.cfg.Workspaces {
		ws := &r.cfg.Workspaces[i]
		if !slices.Contains(selected, ws) && storedBuildStatus(build, r.sha, r.tree, ws.ID) != "pass" {
			rest = append(rest, ws.ID)
		}
	}
	return rest
}

func buildsInOnePlace(worktree, main string) refusal {
	return refusal{fmt.Sprintf("worktree: builds run only in the main checkout %s. Merge this branch there, build it there, then remove this worktree: git worktree remove %s. gate preflight runs here", main, worktree)}
}

// selected is the named workspaces in output order; naming none is refused, except for gate remote (every: CI runs all).
func (r *stageRun) selected(only []string, every bool) ([]*Workspace, error) {
	if len(setOf(only)) != len(only) {
		return nil, refusal{"duplicate workspace selector"}
	}
	if len(only) == 0 && !every && len(r.cfg.Workspaces) > 0 {
		ids := make([]string, len(r.cfg.Workspaces))
		for i, ws := range r.cfg.Workspaces {
			ids[i] = ws.ID
		}
		return nil, refusal{"name each workspace to build with --workspace ID; nothing is built unless named (to build all, name all): " + strings.Join(ids, ", ")}
	}
	for _, id := range only {
		if r.cfg.workspace(id) == nil {
			return nil, refusal{"unknown workspace: " + id}
		}
	}
	var out []*Workspace
	for i := range r.cfg.Workspaces {
		ws := &r.cfg.Workspaces[i]
		if len(only) > 0 && !slices.Contains(only, ws.ID) {
			continue
		}
		if ws.DeclaredTests > 0 && len(ws.Tests) == 0 {
			return nil, refusal{fmt.Sprintf("workspace %q has no tests for %s", ws.ID, strings.Replace(runtime.GOOS, "darwin", "macos", 1))}
		}
		out = append(out, ws)
	}
	sort.SliceStable(out, func(i, j int) bool { // a workspace comes after the ones whose outputs it takes
		return slices.ContainsFunc(out[j].Inputs, func(in WorkspaceInput) bool { return in.Workspace == out[i].ID })
	})
	return out, nil
}

// buildAndTest runs each workspace as the runner runs a job, in this process: Stage 2 under the compile lane, then
// Stage 3 without it. It writes build.json and test.json, and gives the exit code and the document it answers with.
func (r *stageRun) buildAndTest(to string, selected []*Workspace, say bool) (int, M) {
	deadline, results, code := now()+stepTimeoutS, map[string]M{}, exitOK
	for _, ws := range selected {
		id := newID()
		job := M{"id": id, "repo": r.repo, "repo_key": r.rkey, "commit": r.sha, "workspace": ws.ID, "to": to,
			"steps_digest": r.cfg.digest(), "deadline": deadline}
		if held != nil {
			_ = os.MkdirAll(p("jobs", id), 0o755)
			_ = os.WriteFile(p("jobs", id, "run"), []byte(str(held.rec, "run_id")), 0o644)
		}
		result := runWorkspace(job)
		deadline, _ = num(job, "deadline") // with the time it waited in line
		results[ws.ID] = result
		if say {
			fmt.Printf("workspace %s: %s\n", ws.ID, str(result, "status"))
			printSteps(objs(result["steps"]), "  ")
			if reason := str(result, "reason"); reason != "" {
				fmt.Println("  " + reason)
			}
		}
		if outcome := outcomeOf(result); outcome != "pass" {
			code = max(code, either(outcome == "code-failure", exitFailed, exitUsage))
		}
	}
	if held != nil {
		held.leave()
	}
	build, test := r.buildDoc(selected, results), r.testDoc(selected, results)
	status := either(build["status"] == "pass" && test["status"] == "pass", "pass", "fail")
	r.keepEarlier(build, test)
	_ = writeJSON(resultFile(r.rkey, r.sha, "build"), build)
	test["build_digest"] = resultDigest(r.rkey, r.sha, "build")
	_ = writeJSON(resultFile(r.rkey, r.sha, "test"), test)
	code = either(status == "pass", exitOK, max(code, exitFailed))
	return code, M{"commit": r.sha, "tree": r.tree, "status": status, "preflight_digest": resultDigest(r.rkey, r.sha, "preflight"),
		"build_digest": resultDigest(r.rkey, r.sha, "build"), "test_digest": resultDigest(r.rkey, r.sha, "test"), "build": build, "test": test}
}

// keepEarlier puts into this run's records the workspaces that an earlier build of the same commit made and this one did not name. Each
// build wrote over the last, so the crates of the first of two builds could not be published (MailRight, 22 December 2026).
func (r *stageRun) keepEarlier(build, test M) {
	wasBuild, wasTest := readJSON(resultFile(r.rkey, r.sha, "build")), readJSON(resultFile(r.rkey, r.sha, "test"))
	if str(wasBuild, "tree") != r.tree || str(wasTest, "tree") != r.tree {
		return
	}
	mine := build["workspaces"].(M)
	earlier, _ := wasBuild["workspaces"].(M)
	kept := map[string]bool{}
	for id, space := range earlier {
		if mine[id] == nil {
			mine[id], kept[id] = space, true
			if was, _ := space.(M); str(was, "status") != "pass" {
				build["status"] = "fail"
			}
		}
	}
	outcomes, pass := test["outcomes"].([]M), 0
	for _, row := range objs(wasTest["outcomes"]) {
		if kept[str(row, "workspace")] {
			outcomes = append(outcomes, row)
		}
	}
	for _, row := range outcomes {
		pass += either(str(row, "status") == "pass", 1, 0)
	}
	test["outcomes"], test["counts"] = outcomes, M{"pass": pass, "fail": len(outcomes) - pass, "total": len(outcomes)}
	test["status"] = either(pass == len(outcomes), "pass", "fail")
}

func stageStatus(raw string) string { return either(raw == "cached", "pass", raw) }

// buildDoc is build.json: each workspace's setup, b, build and package steps, and what each stored.
func (r *stageRun) buildDoc(selected []*Workspace, results map[string]M) M {
	spaces, all := M{}, true
	for _, ws := range selected {
		result, steps, ok := results[ws.ID], []M{}, true
		for _, step := range objs(result["steps"]) {
			if strings.HasPrefix(str(step, "name"), "test:") {
				continue
			}
			row := M{"name": step["name"], "status": stageStatus(str(step, "status")), "seconds": step["seconds"], "folder": "", "sha256": M{}}
			if sums, found := step["sha256"]; found {
				row["sha256"], row["folder"] = sums, str(step, "artifacts")
			}
			ok = ok && row["status"] == "pass"
			steps = append(steps, row)
		}
		ok = ok && str(result, "status") == "pass"
		space := M{"kind": either(ws.Kind == "", "cargo", ws.Kind), "status": either(ok, "pass", "fail"), "steps": steps}
		if reason := str(result, "reason"); reason != "" {
			space["reason"] = reason
		}
		spaces[ws.ID], all = space, all && ok
	}
	return M{"schema": "rustright.build/1", "commit": r.sha, "tree": r.tree, "preflight_digest": resultDigest(r.rkey, r.sha, "preflight"),
		"status": either(all, "pass", "fail"), "workspaces": spaces}
}

// testDoc is test.json: one outcome for every test the step list requires of the selected workspaces, so that a test
// that was not run, or left no output, is a row that says so and not a gap (OD-10).
func (r *stageRun) testDoc(selected []*Workspace, results map[string]M) M {
	outcomes, pass := []M{}, 0
	for _, ws := range selected {
		ran := map[string]M{}
		for _, step := range objs(results[ws.ID]["steps"]) {
			ran[str(step, "name")] = step
		}
		for n := range ws.steps("test") {
			name := stepName("test", n)
			status, seconds, log := "missing", 0.0, ""
			if step, found := ran[name]; found {
				status = stageStatus(str(step, "status"))
				seconds, _ = num(step, "seconds")
				log = str(step, "log")
			}
			pass += either(status == "pass", 1, 0)
			outcomes = append(outcomes, M{"workspace": ws.ID, "name": name, "status": status, "seconds": seconds, "log": log})
		}
	}
	return M{"schema": "rustright.test/1", "commit": r.sha, "tree": r.tree, "status": either(pass == len(outcomes), "pass", "fail"),
		"outcomes": outcomes, "counts": M{"pass": pass, "fail": len(outcomes) - pass, "total": len(outcomes)}}
}

// cmdRemote is `gate remote [repo] [--commit SHA] [--detach] [--json]`: Stage 1 here and nothing compiled, then the
// commit's CI workflow started on GitHub and watched to its conclusion.
func cmdRemote(args []string) int {
	a, err := parseArgs(args, []string{"commit"}, []string{"json", "detach"})
	if err != nil || len(a.pos) > 1 {
		eprint("usage: gate remote [repo] [--commit SHA] [--detach] [--json]")
		return exitUsage
	}
	if a.flag["detach"] {
		return detachRun("remote", a, args)
	}
	return runCI(a, "remote")
}

// cmdCI is `gate ci [repo] [--commit SHA] --workspace ID... [--detach] [--json]`: Stages 1 to 4, here. The local compile
// and tests are of the named workspaces only; CI itself is dispatched for the whole commit.
func cmdCI(args []string) int {
	a, err := parseArgs(args, []string{"commit", "workspace"}, []string{"json", "detach"})
	if err != nil || len(a.pos) > 1 {
		eprint("usage: gate ci [repo] [--commit SHA] --workspace ID... [--detach] [--json]")
		return exitUsage
	}
	if a.flag["detach"] {
		return detachRun("ci", a, args)
	}
	return runCI(a, "ci")
}

// runCI is the two verbs that end in CI. A repository CI cannot be started on is refused before anything runs (OD-04):
// not a public GitHub repository, no workflow the gate can start, or a commit not yet pushed.
func runCI(a *parsed, route string) int {
	ensureHome()
	watchStopSignals()
	endOnStop = true
	run, err := openRun(a)
	if err != nil {
		return refused(a, err)
	}
	if main := mainFolder(run.repo); main != "" && route == "ci" {
		return refused(a, buildsInOnePlace(run.repo, main))
	}
	holdFolder(route, run.repo, run.sha)
	defer func() { held.leave() }()
	selected, err := run.selected(a.val["workspace"], route == "remote") // remote takes no --workspace: CI runs every workspace
	if err != nil {
		return refused(a, err)
	}
	if why := ciStartable(run.repo, run.sha); why != "" {
		return refused(a, refusal{why})
	}
	slug, why := remoteSource(run.repo, run.sha)
	if why != "" {
		return refused(a, refusal{why})
	}
	unclaim, err := held.claimBuild(run.rkey, selected)
	if err != nil {
		return refused(a, err)
	}
	defer unclaim()
	if pass, err := run.preflightInTurn(false); err != nil {
		return refused(a, err)
	} else if !pass {
		return run.reportPreflight(a)
	}
	release, err := run.lockRepo(p("builds", run.rkey, "stage.lock"), "the build before it in this repository")
	if err != nil {
		return refused(a, err)
	}
	out := M{"commit": run.sha, "tree": run.tree, "preflight_digest": resultDigest(run.rkey, run.sha, "preflight")}
	if route == "ci" {
		code, doc := run.buildAndTest("build", selected, !a.flag["json"])
		out["build_digest"], out["test_digest"] = doc["build_digest"], doc["test_digest"]
		if code != exitOK {
			release()
			out["status"] = either(code == exitFailed, "fail", "refused")
			if a.flag["json"] {
				printJSON(out)
			}
			return code
		}
	}
	release() // the copy is free again while GitHub runs the workflow
	code, ci := run.dispatchAndWatch(route, slug)
	out["status"], out["ci"] = either(code == exitOK, "pass", either(code == exitFailed, "fail", "refused")), ci
	if a.flag["json"] {
		printJSON(out)
	} else if ci["url"] != nil {
		fmt.Printf("CI: %v %v  %v\n", ci["status"], ci["conclusion"], ci["url"])
	} else {
		fmt.Println("CI: " + str(ci, "error"))
	}
	return code
}

// ciExit is the exit code of a workflow's conclusion: a success is 0, a failure 1, and any other end 2.
func ciExit(conclusion string) int {
	switch conclusion {
	case "success":
		return exitOK
	case "failure":
		return exitFailed
	}
	return exitUsage
}

// dispatchAndWatch starts the workflow, with no record of the start left on GitHub, and watches its run until GitHub says it is completed. A transient fault of gh is never held
// against the commit: nothing is kept that a second try would find in its way. It writes ci.json, and exits 0 for a success, 1 for a failure, 2 for any other end.
func (r *stageRun) dispatchAndWatch(route, slug string) (int, M) {
	stop := func(format string, a ...any) (int, M) {
		return exitUsage, M{"status": "refused", "error": fmt.Sprintf(format, a...)}
	}
	wf, ref, err := dispatchWorkflow(r.repo, r.sha)
	if err != nil {
		return stop("%v", err)
	}
	if _, why := remoteSource(r.repo, r.sha); why != "" { // visibility is read again, as late as it can be
		return stop("%s", why)
	}
	id := newID()
	answer, code, answered := ghDispatch(slug, wf, ref, id, r.sha, r.tree)
	var started struct {
		ID int64 `json:"workflow_run_id"`
	}
	switch {
	case !answered:
		return stop("the CI dispatch timed out, and whether GitHub started a run is unknown: ask again")
	case code != 0:
		return stop("gh ended with an error, and whether GitHub started a run is unknown: ask again\n%s", answer)
	case json.Unmarshal([]byte(answer), &started) != nil || started.ID <= 0:
		return stop("GitHub's dispatch answer names no workflow run, so there is none to watch")
	}
	url := fmt.Sprintf("https://github.com/%s/actions/runs/%d", slug, started.ID)
	deadline := time.Now().Add(6 * time.Hour)
	failures := 0
	for delay := time.Second; ; delay = min(delay*2, 15*time.Second) {
		out, code, ok := ghCall(30*time.Second, "api", "-H", "X-GitHub-Api-Version: "+ghAPIVersion, fmt.Sprintf("repos/%s/actions/runs/%d", slug, started.ID),
			"--jq", `.status + " " + .head_sha + " " + (.conclusion // "")`)
		if f := strings.Fields(out); ok && code == 0 && len(f) >= 2 {
			failures = 0
			if f[0] == "completed" {
				conclusion := either(len(f) > 2, f[2], "")
				ci := M{"schema": "rustright.ci/1", "commit": r.sha, "tree": r.tree, "route": route, "run_id": id, "workflow": wf,
					"workflow_run_id": started.ID, "url": url, "status": "completed", "conclusion": conclusion}
				if err := writeJSON(resultFile(r.rkey, r.sha, "ci"), ci); err != nil {
					return stop("could not write ci.json: %v", err)
				}
				return ciExit(conclusion), ci
			}
		} else if failures++; failures >= 5 {
			return stop("gh could not read run %d (%s) five times running; the run goes on at %s", started.ID, out, url)
		}
		if stopping.Load() || time.Now().After(deadline) {
			return stop("stopped watching run %d before it completed; the run goes on at %s", started.ID, url)
		}
		for end := time.Now().Add(delay); time.Now().Before(end) && !stopping.Load(); time.Sleep(100 * time.Millisecond) {
		}
	}
}
