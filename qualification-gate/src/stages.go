// The 0.6.1 stages, run in this process with no service: Stage 1 `gate preflight`. Each stage leaves one atomic
// result file under <GATE_HOME>/results/<repo_key>/<tree>/, and the next stage reads the one before it.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// resultFile is where a stage leaves its answer for a set of files, by the id git gives them (their tree): committed later, they keep it.
func resultFile(rkey, tree, name string) string { return p("results", rkey, tree, name+".json") }

// resultDigest is the digest of a stage's result file, the next stage's proof of what it stands on ("" when there is none).
func resultDigest(rkey, tree, name string) string {
	raw, err := os.ReadFile(resultFile(rkey, tree, name))
	return either(err == nil, sha256Hex(raw), "")
}

// stageRun is what Stage 1 settles about a commit.
type stageRun struct {
	repo, sha, tree, rkey, source string
	trunk                         string // origin/main when the checks were asked, for a list whose checks read history
	cfg                           *Config
	list                          stepList // the commit's step list, read once for the stage run (P010, 26 December 2026)
	classA                        M
	preflight                     M
	named                         []string // the workspaces whose checks stand behind this run: those asked for, and those these files passed for before
	asked                         []string // the workspaces asked for, and no others
	hostFault                     bool     // every failed check failed for want of a program on this machine
	began, waited                 float64  // when the build began and how long it stood in line, over the times its files changed before it compiled
	tries                         int      // those times
	inLineBefore                  int64    // of the time in the compile line, what waited counts already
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
	sha, err := filesAsked(repo, a.one("commit", ""))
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
	run.list = readOnce(repo, sha) // the one read of the step list for this stage run (P010, 26 December 2026)
	if run.cfg, run.source, err = run.list(); err != nil {
		if bad, ok := err.(*ConfigError); ok {
			return nil, refusal{"the step list has problems:\n  " + strings.Join(bad.Problems, "\n  ")}
		}
		return nil, refusal{err.Error()}
	}
	return run, nil
}

// holdHistory takes the repository's history as it is now for the rest of this run.
func (r *stageRun) holdHistory() (err error) {
	if r.cfg.history, r.trunk = "", ""; r.cfg.readsHistory() {
		r.trunk = trunkOf(r.repo)
		r.cfg.history, err = historyOf(r.repo, r.sha, r.trunk)
	}
	return err
}

// preflightPassed is a stored Stage 1 pass for this commit and tree that every check still stands on.
func (r *stageRun) preflightPassed() bool { return r.preflightWhy() == "" }

// preflightWhy is the condition that keeps the stored pass from being taken, or "" when it is taken.
func (r *stageRun) preflightWhy() string {
	if slices.ContainsFunc(r.cfg.Checks, func(c Check) bool { return c.ofTheMachine() && slices.Contains(r.asked, c.Workspace) }) {
		return "the machine is asked anew by every build that asks for the app"
	}
	if r.holdHistory() != nil {
		return "the history the checks read cannot be resolved"
	}
	doc := readJSON(resultFile(r.rkey, r.tree, "preflight"))
	if str(doc, "status") != "pass" || str(doc, "tree") != r.tree {
		return "no stored pass for this tree"
	}
	if slices.ContainsFunc(r.named, func(id string) bool { return !slices.Contains(strs(doc["named"]), id) }) {
		return "the stored pass does not name every workspace this start names"
	}
	if !classAPassed(r.repo, r.sha, r.cfg, r.named, false) {
		return "a check of a named workspace has no stored pass for these files, toolchain, config or Gate"
	}
	return ""
}

// runWorkspace runs one workspace of the commit in this process, and answers with what it did. A fault in it is a
// failed workspace and not a dead gate.
func runWorkspace(job M, pause func()) (result M) {
	defer func() {
		if r := recover(); r != nil {
			result = M{"status": "fail", "steps": []M{}, "reason": fmt.Sprintf("the gate stopped on an error: %v", r)}
		}
	}()
	return execute(job, p("jobs", str(job, "id")), pause)
}

// preflight is Stage 0 and 1: the snapshot, and every check of the commit under the rustc tripwire. A check that
// passed for the same inputs is not run again. It writes snapshot.json and preflight.json.
func (r *stageRun) runPreflight() error {
	started := now()
	r.cfg.probeOnly, r.cfg.deadline = true, started+stepTimeoutS
	defer tellFlags(5*time.Second, func() M {
		return M{"repo": r.repo, "commit": r.sha, "preflight_seconds": now() - started}
	}, tellAdrian)()
	// A preflight's time is a row too, so that doctor lists its flag (OD-30, 26 December 2026); it has no status, so no forecast takes it.
	defer func() {
		writeBuildRowA(M{"at": round3(now()), "repo": r.repo, "commit": r.sha, "preflight_seconds": round3(now() - started)})
	}()
	if err := r.cfg.checkContext(false, "check", nil); err != nil {
		return refusal{"could not fingerprint the machine: " + err.Error()}
	}
	if err := r.holdHistory(); err != nil {
		return refusal{"cannot resolve the history the checks read: " + err.Error()}
	}
	logDir := p("logs", "checks", r.rkey, r.sha[:12])
	// What this commit was already asked for, and passed, stays asked: its checks are stored. A set that failed is not carried over, or a
	// fault in one workspace would refuse every workspace asked for after it on the same commit (OD-31).
	if before := readJSON(resultFile(r.rkey, r.tree, "preflight")); str(before, "tree") == r.tree && str(before, "status") == "pass" {
		for _, id := range strs(before["named"]) {
			if !slices.Contains(r.named, id) && r.cfg.workspace(id) != nil {
				r.named, r.cfg.carried = append(r.named, id), append(r.cfg.carried, id)
			}
		}
	}
	classA, err := classARun(r.repo, r.sha, r.cfg, r.named, false, r.rkey, logDir, started+stepTimeoutS)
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
		checks = append(checks, M{"id": row["id"], "status": status, "seconds": seconds, "log": log, "cached": row["status"] == "cached", "reason": str(row, "reason")})
	}
	r.classA = classA
	r.preflight = M{"schema": "rustright.preflight/1", "commit": r.sha, "tree": r.tree, "trunk": r.trunk, "named": append([]string{}, r.named...), "status": either(pass == len(checks), "pass", "fail"),
		"checks": checks, "counts": M{"pass": pass, "fail": len(checks) - pass, "total": len(checks)}}
	r.hostFault = noTool > 0 && noTool == len(checks)-pass
	if err := writeJSON(resultFile(r.rkey, r.tree, "snapshot"), M{"schema": "rustright.snapshot/1", "repo": r.repo, "repo_key": r.rkey,
		"commit": r.sha, "tree": r.tree, "steps_from": either(r.source == "commit: native-manifests", "native", strings.TrimPrefix(r.source, "commit: ")), "recorded_at": time.Now().UTC().Format(time.RFC3339)}); err != nil {
		return refusal{"could not write snapshot.json: " + err.Error()}
	}
	if err := writeJSON(resultFile(r.rkey, r.tree, "preflight"), r.preflight); err != nil {
		return refusal{"could not write preflight.json: " + err.Error()}
	}
	return nil
}

// refused prints why a stage did not start, and is exit 2.
func refused(a *parsed, err error) int {
	reason := err.Error()
	if strings.TrimSpace(reason) == "" { // P211: a refusal with no reason still says why
		reason = "the stage did not start, and no reason was recorded: run it again"
	}
	if a.flag["json"] {
		printJSON(M{"status": "refused", "error": reason})
	} else {
		eprint("refused: " + reason)
	}
	return exitUsage
}

// cmdPreflight is `gate preflight [repo] [--commit SHA] [--dry-run] [--json]`: Stage 0 and 1, here, never through
// a service. --dry-run prints the step list the commit resolves to and touches no home.
func cmdPreflight(args []string) int {
	a, err := parseArgs(args, []string{"commit", "workspace"}, []string{"dry-run", "json", "detach"})
	if err != nil || len(a.pos) > 1 {
		eprint("usage: gate preflight [repo] [--commit SHA] --workspace ID... [--dry-run] [--detach] [--json]")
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
	if _, err := run.selected(a.val["workspace"], len(run.cfg.Workspaces) == 1); err != nil { // named as a build names them; one alone names itself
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
	if !must {
		why := r.preflightWhy()
		if why == "" {
			return true, nil
		}
		eprint("preflight: the stored pass is not taken: " + why)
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

// lockBuilds is one build at a time of the repository's Rust, and of each of its Go workspaces: each has an outputs folder of its own. A build of
// Go alone waits only for one that builds the same workspace. The locks are taken in one order, so two builds never wait for each other.
func (r *stageRun) lockBuilds(selected []*Workspace, rust bool) (func(), error) {
	var paths []string
	for _, ws := range selected {
		if ws.Kind == "go" {
			paths = append(paths, p("builds", r.rkey, "go-"+ws.ID+".lock"))
		}
	}
	slices.Sort(paths)
	if rust {
		paths = append([]string{p("builds", r.rkey, "stage.lock")}, paths...)
	}
	var held []func()
	release := func() {
		for _, free := range held {
			free()
		}
	}
	for _, path := range paths {
		free, err := r.lockRepo(path, "the build before it in this repository")
		if err != nil {
			release()
			return nil, err
		}
		held = append(held, free)
	}
	return release, nil
}

// needsRust is whether a build takes the lock of its repository's Rust: one of Go workspaces alone does not.
func needsRust(selected []*Workspace) bool {
	return slices.ContainsFunc(selected, func(ws *Workspace) bool { return ws.Kind != "go" })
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
		if err := lock.lasting(); err != nil {
			return nil, refusal{err.Error()}
		}
	}
	return lock.release, nil
}

func (r *stageRun) reportPreflight(a *parsed) int {
	if a.flag["json"] {
		printJSON(r.preflight)
	} else {
		printRun(M{"commit": r.sha, "repo": r.repo, "steps_from": r.source, "class_a": r.classA, "status": either(r.preflight["status"] == "pass", "", "fail")})
		if r.lintsAlone() {
			eprint("the web lints and type checks are no part of preflight: gate build runs them")
		}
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
	if err := notBuiltHere(run.repo); err != nil {
		return refused(a, err)
	}
	if why := needsCommit(run.repo, run.sha, "a package"); why != "" && a.one("to", "build") == "package" {
		return refused(a, refusal{why})
	}
	holdFolder("build", run.repo, run.sha)
	defer func() { held.leave() }()
	selected, err := run.selected(a.val["workspace"], false)
	if err != nil {
		return refused(a, err)
	}
	if run.lintsAlone() && a.one("to", "build") == "build" {
		return run.lintAlone(a)
	}
	if len(selected) == 0 {
		return refused(a, refusal{"no workspace of this commit builds on this system, so nothing would be built"})
	}
	if rest := run.notStoredBeside(selected); a.one("to", "build") == "package" && len(rest) > 0 {
		eprint("a release of this commit also needs, not named here and with no stored pass: " + strings.Join(rest, ", "))
	}
	unclaim, err := held.claimBuild(run.rkey, selected)
	if err != nil {
		return refused(a, err)
	}
	defer unclaim()
	defer leaveLane()
	var release func()
	var code int
	var doc M
	for doc == nil {
		pass, err := run.preflightInTurn(false)
		// A build of Go alone waits for no build of its repository, and none waits for it: its tests stood behind Rust compiles (Adrian, 23 December 2026).
		if err == nil && pass && release == nil {
			asked := now() // waiting behind a build of the same repository is waiting in line: it was in neither figure, so never flagged
			run.began = either(run.began == 0, asked, run.began)
			release, err = run.lockBuilds(selected, needsRust(selected))
			if run.waited += now() - asked; err == nil {
				defer release()
			}
		}
		why := ""
		if err == nil && pass {
			if code, doc = run.buildAndTest(a.one("to", "build"), selected, !a.flag["json"]); doc != nil {
				break
			}
			why = "moved"
		} else if run.tries < 3 && !stopping.Load() {
			why = folderProblem(run.repo, run.sha)
		}
		if why == "" || a.one("commit", "") != "" && !pinned || a.one("to", "build") == "package" { // it is asked for one commit, and no other files will do
			if err == nil && pass {
				err = refusal{folderProblem(run.repo, run.sha)}
			}
			if err != nil {
				return refused(a, err)
			}
			return run.reportPreflight(a) // Stage 2 does not start on files that failed Stage 1
		}
		eprint("files changed before anything was compiled: they are checked and built as they are now")
		delete(a.val, "commit") // Gate's own, of a detached run
		next, err := openRun(a)
		if err == nil {
			selected, err = next.selected(a.val["workspace"], false)
		}
		if err != nil {
			return refused(a, err)
		}
		next.began, next.waited, next.tries = run.began, run.waited, run.tries+1
		run, held.rec["commit"] = next, next.sha
	}
	if a.flag["json"] {
		printJSON(doc)
	}
	return code
}

// lintsAlone is a repository that has web lints and no workspace, here or on another system.
func (r *stageRun) lintsAlone() bool {
	return len(r.cfg.Workspaces) == 0 && r.cfg.elsewhere == 0 && slices.ContainsFunc(r.cfg.Checks, func(c Check) bool { return c.Lint })
}

// lintAlone is the build of a repository that has web lints and no workspace: rightsites' ten type checks were run by nothing (24 December 2026).
func (r *stageRun) lintAlone(a *parsed) int {
	if pass, err := r.preflightInTurn(false); err != nil {
		return refused(a, err)
	} else if !pass {
		return r.reportPreflight(a)
	}
	steps, ok := r.lint(now()+stepTimeoutS, !a.flag["json"])
	status := either(ok, "pass", "fail")
	if a.flag["json"] {
		printJSON(M{"commit": r.sha, "tree": r.tree, "status": status, "lints": steps})
	} else {
		fmt.Println("lints: " + status + ". This repository has no workspace, so nothing was compiled")
	}
	return either(ok, exitOK, exitFailed)
}

// notStoredBeside is the commit's other workspaces that no build of it has passed. A release asks for every one, which was
// found out only at signing, after a 20 minute build (HeardRight, 22 December 2026).
func (r *stageRun) notStoredBeside(selected []*Workspace) (rest []string) {
	build := readJSON(resultFile(r.rkey, r.tree, "build"))
	for i := range r.cfg.Workspaces {
		ws := &r.cfg.Workspaces[i]
		if !slices.Contains(selected, ws) && storedBuildStatus(build, r.tree, ws.ID) != "pass" {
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
		return nil, refusal{"name each workspace with --workspace ID; nothing is checked or built unless named (for all, name all): " + strings.Join(ids, ", ")}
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
		out, r.named, r.asked = append(out, ws), append(r.named, ws.ID), append(r.asked, ws.ID)
	}
	sort.SliceStable(out, func(i, j int) bool { // a workspace comes after the ones whose outputs it takes
		return slices.ContainsFunc(out[j].Inputs, func(in WorkspaceInput) bool { return in.Workspace == out[i].ID })
	})
	return out, nil
}

// buildAndTest runs each workspace as the runner runs a job, in this process: Stage 2 of every one that compiles Rust in one turn of
// the compile lane, then Stage 3 without it. The lane went back after each, and other apps compiled between the parts of one build
// (Adrian, 22 December 2026). It writes build.json and test.json, and gives the exit code and the document it answers with.
func (r *stageRun) buildAndTest(to string, selected []*Workspace, say bool) (int, M) {
	var changed []string
	r.began = either(r.began == 0, now(), r.began)
	began := r.began
	r.inLineBefore = inLine.Load()
	deadline, results, code, machine := began+r.waited+stepTimeoutS, map[string]M{}, exitOK, ""
	defer tellFlags(5*time.Second, r.soFar, tellAdrian)()
	asked, order := make([]string, len(selected)), make([]int, len(selected))
	for i, ws := range selected {
		asked[i], order[i] = ws.ID, i
	}
	slices.Sort(asked)
	expect, of, tested := forecast(r.repo, strings.Join(asked, " "))
	if say && of > 0 {
		eprint(fmt.Sprintf("expect about %.0f s of work: the middle of the last %d passing builds of these workspaces on this machine", expect, of))
	}
	// A build that began writes its row whatever ends it, with the outcome that ended it (OD-23, OD-30, 26 December 2026).
	endAsA := func(status string) {
		writeBuildRowA(buildRowA(r.repo, r.sha, status, "", asked, expect, results, now()-began, deadline-began-stepTimeoutS))
	}
	lints, ok := r.lint(deadline, say)
	if !ok && r.tries < 3 && folderProblem(r.repo, r.sha) != "" {
		endAsA("refused")
		return exitUsage, nil
	}
	type part struct {
		job  M
		next func() (M, bool)
		done M
	}
	parts, jobs, list := make([]part, len(selected)), make([]M, len(selected)), r.list
	if list == nil { // a run opened without its list reads it here (P010)
		list = readOnce(r.repo, r.sha)
	}
	for i, ws := range selected {
		id := newID()
		job := M{"id": id, "repo": r.repo, "repo_key": r.rkey, "commit": r.sha, "workspace": ws.ID, "to": to,
			"steps_digest": r.cfg.digest(), "deadline": deadline, "may_move": r.tries < 3, "list": list, "named": strings.Join(r.named, " "), "history": r.cfg.history}
		if held != nil {
			err := recordJobRunB(id, str(held.rec, "run_id"))
			if err != nil { // cancel and wait find a job by its run (runOf), so a job without its record is not started (26 December 2026)
				eprint("the record of this job could not be written, so the build is not started: " + err.Error())
				endAsA("refused")
				return exitUsage, nil
			}
		}
		next, stop := iter.Pull(func(yield func(M) bool) { yield(runWorkspace(job, func() { yield(nil) })) }) // it stops three times: linted, compiled, and its tests compiled
		defer stop()
		parts[i], jobs[i] = part{job: job, next: next}, job
		if !ok {
			parts[i].done = M{"status": "fail", "steps": lints, "reason": "a lint failed, so nothing was compiled"}
		}
	}
	r.lintTogether(to, selected, jobs)
	// after is the part that failed first, once the build gives the line back: a build that cannot pass went on compiling while others waited,
	// 123 minutes in one night (Adrian, 23 December 2026). While nobody waits it goes on, so one round names every part's errors: ViewRight
	// needed three rounds for four (23 December 2026). On GitHub, which has no line, it goes on.
	after, first, linted := "", "", []string(nil)
	finish := func(part *part) {
		for ok := true; part.done == nil && ok; {
			part.done, ok = part.next()
		}
	}
	// Each crate is a workspace and its tests take no lock, yet they ran one after another (Adrian, 23 December 2026). Where the repository says
	// so, parts with only tests left run side by side, the first of them beside the compiles of the other parts' tests: a test of 20 s stood
	// after them all (RightKit, 25 December 2026). One that builds here (node, go, a package) runs alone, after every one of these.
	ran, tests, budget := make([]chan struct{}, len(selected)), make(chan int, len(selected)), budgetNow()
	var testers sync.WaitGroup
	tester := func() {
		testers.Go(func() {
			for i := range tests {
				finish(&parts[i])
				close(ran[i])
			}
		})
	}
	compiled := []int(nil) // with only tests left, and not yet handed to a tester
	start := func() {
		for _, i := range compiled {
			tests <- i
		}
		compiled = nil
	}
	noMore := sync.OnceFunc(func() { close(tests) })
	defer testers.Wait() // before the parts are stopped
	defer noMore()
	if r.cfg.Parallel && to == "build" {
		noCargoDir() // made once first: a test could run a half-written stand-in
		if budget > 1 {
			tester()
		}
	}
	for turn, linting := range []bool{true, false, false} { // the last is the compile of the tests, once every part of the app is built
		broken := ""
		if turn == 2 && r.cfg.Parallel && to == "build" { // the longest tests first: one of 18 s was compiled last and ran alone (RightKit, 25 December 2026)
			long := make([]float64, len(selected))
			for i, ws := range selected {
				for _, step := range ws.Tests {
					long[i] += tested[ws.ID+" "+step.Cmd]
				}
			}
			slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(long[b], long[a]) })
		}
		for _, i := range order {
			ws, part := selected[i], &parts[i]
			if ws.Kind == "node" || ws.Kind == "go" || part.done != nil {
				continue
			}
			if after == "" && first != "" && othersWait() {
				after = first
			}
			part.job["after"], part.job["deadline"] = after, deadline
			part.done, _ = part.next()
			deadline, _ = num(part.job, "deadline") // with the time it waited in line
			if str(part.done, "status") == "moved" {
				r.waited = deadline - began - stepTimeoutS
				endAsA("moved")
				return exitUsage, nil
			}
			if part.job["failed"] == true || str(part.done, "status") == "fail" || str(part.done, "status") == "refused" {
				broken = either(broken == "", ws.ID, broken)
				if linting {
					linted = append(linted, ws.ID)
				}
			}
			if !linting && !onGitHub() && len(linted) == 0 && ok {
				first = broken
			}
			if turn == 2 && part.done == nil && r.cfg.Parallel && to == "build" {
				ran[i], part.job["in_line"] = make(chan struct{}), inLineS()
				compiled = append(compiled, i)
				if held == nil || held.compiled { // until this run has compiled something it leaves the folder while it waits, and may start anew
					start()
				}
			}
		}
		if linting && !onGitHub() {
			after = broken
		}
	}
	if say && len(linted) > 0 { // 0.6.27 gave the lane's sentence for a lint error, and named a clean crate (RightKit, 23 December 2026)
		fmt.Println("lint errors in " + strings.Join(linted, ", ") + either(onGitHub(), ": the failing workspaces were not built", ": nothing was compiled") + ", and these are the lint errors of every part")
	}
	if say && first != "" {
		fmt.Println(either(after != "", "stopped after "+first+" failed: another build waited for the compile lane, so the parts after it were not compiled and this list of errors is not complete",
			"went on after "+first+" failed: no other build waited for the compile lane, and these are the errors of every part"))
	}
	leaveLane()
	start()
	noMore()
	for range min(either(budget > 1, budget-1, 1), len(tests)) {
		tester()
	}
	for i, ws := range selected {
		part := &parts[i]
		if ran[i] != nil {
			<-ran[i] // answered for and printed in the order they were named
		} else {
			testers.Wait()
			part.job["after"], part.job["deadline"] = after, deadline
			finish(part)
			deadline, _ = num(part.job, "deadline")
		}
		leaveLane()
		result := part.done
		if str(result, "status") == "moved" {
			r.waited = deadline - began - stepTimeoutS
			endAsA("moved")
			return exitUsage, nil
		}
		results[ws.ID] = result
		if files, _ := result["edited"].([]string); files != nil {
			changed = files
		}
		if say {
			fmt.Printf("workspace %s: %s\n", ws.ID, str(result, "status"))
			printSteps(objs(result["steps"]), "  ")
			if len(ws.Tests) == 0 && str(result, "status") == "pass" { // "pass" was read as a test pass of an -e2e crate (ScrapeRight, 23 December 2026)
				fmt.Println("  tests: not run: Gate only builds this workspace")
			}
			if reason := str(result, "reason"); reason != "" {
				fmt.Println("  " + reason)
			}
		}
		if outcome := outcomeOf(result); outcome != "pass" && outcome != "changed" && outcome != "not-run" {
			code = max(code, either(outcome == "code-failure", exitFailed, exitUsage))
			machine = either(outcome == "infrastructure", ws.ID, machine)
		}
	}
	if held != nil {
		held.leave()
	}
	build, test := r.buildDoc(selected, results), r.testDoc(selected, results)
	status := either(build["status"] == "pass" && test["status"] == "pass", "pass", either(code == exitOK && changed != nil, "changed", "fail"))
	if stopping.Load() && status == "fail" { // its owner stopped it: neither the code nor the machine failed, and what is stored of these files stays
		status, machine = "cancelled", ""
	}
	var err error
	// P245 (26 December 2026): a cancel while the results lock is waited for ends as cancelled, and writes nothing
	cut := false
	if status != "cancelled" { // read and written as one: two builds of the repository can end at once
		var written func()
		if written, err = r.lockRepo(p("builds", r.rkey, "results.lock"), "another build's results to be written"); err == nil {
			defer written()
		} else if stopping.Load() && strings.HasPrefix(err.Error(), "cancelled while it waited") {
			eprint(err.Error()) // the one who pressed the key is told what the wait was for
			err, cut, status = nil, true, "cancelled"
		}
	}
	r.keepEarlier(build, test)
	if err == nil && status != "cancelled" {
		err = writeJSON(resultFile(r.rkey, r.tree, "build"), build)
		test["build_digest"] = resultDigest(r.rkey, r.tree, "build")
		if err2 := writeJSON(resultFile(r.rkey, r.tree, "test"), test); err == nil {
			err = err2
		}
	}
	code = either(status == "pass", exitOK, either(status == "changed", exitChanged, max(code, exitFailed)))
	if cut { // the code a refused wait gives (exitUsage, as lockRepo's refusals do)
		code = exitUsage
	}
	if err != nil { // a result nobody can read back is no pass (L116)
		eprint("the result of this build could not be written, so it is no pass: " + err.Error())
		status, code = "fail", exitUsage
	}
	took, waited := now()-began, deadline-began-stepTimeoutS
	if say && status == "fail" && now() >= deadline {
		var done, left []string
		for _, ws := range selected {
			if st := str(results[ws.ID], "status"); st == "pass" {
				done = append(done, ws.ID)
			} else {
				left = append(left, ws.ID)
			}
		}
		fmt.Printf("the %d s of work one request may take (G16) ran out: %d finished (%s), %d not finished or not reached (%s). Ask for those again: what is built is reused\n",
			stepTimeoutS, len(done), strings.Join(done, " "), len(left), strings.Join(left, " "))
	}
	if say {
		fmt.Printf("took %.0f s, %.0f s of it in line%s\n", took, waited, either(of > 0, fmt.Sprintf(" (about %.0f s of work was expected)", expect), ""))
	}
	if status == "changed" {
		eprint("built, but files changed while it worked: " + someOf(changed) + ". What it made can be used and is in " + outputsDir(r.rkey, selected[0].ID) +
			". No pass is stored, so it is no release: run the gate again for that, and only what changed is compiled")
	}
	writeBuildRowA(buildRowA(r.repo, r.sha, status, machine, asked, expect, results, took, waited))
	if machine != "" {
		tellAdrian(flagsOf(M{"repo": r.repo, "commit": r.sha, "machine_fault": machine})[0])
	}
	return code, M{"seconds": round3(took), "in_line_seconds": round3(waited), "commit": r.sha, "tree": r.tree, "status": status, "edited": changed, "preflight_digest": resultDigest(r.rkey, r.tree, "preflight"),
		"build_digest": resultDigest(r.rkey, r.tree, "build"), "test_digest": resultDigest(r.rkey, r.tree, "test"), "build": build, "test": test}
}

// buildRowA is a build's row in logs/builds.jsonl (OD-23, OD-30, 26 December 2026): the times, the crates the shared folder built and reused,
// and the steps answered from the store (status cached) and the others, for the whole build and for each of its workspaces.
func buildRowA(repo, sha, status, machine string, asked []string, expect float64, results map[string]M, took, waited float64) M {
	built, reused, stored, ran, testing, spaces := 0, 0, 0, 0, map[string]float64{}, M{}
	for id, result := range results {
		var secs float64
		var wsBuilt, wsReused, wsStored, wsRan int
		var logs []string // the workspace's step logs, read for the units they name (P029, 26 December 2026)
		for _, step := range objs(result["steps"]) {
			if strings.HasPrefix(str(step, "name"), "test:") && str(step, "status") == "pass" { // a cached one took no time
				testing[id+" "+str(step, "cmd")], _ = num(step, "seconds")
			}
			s, _ := num(step, "seconds")
			secs += s
			if str(step, "status") == "cached" {
				wsStored++
			} else {
				wsRan++
			}
			if log := str(step, "log"); log != "" { // a step that ran has a log; a stored one has none
				logs = append(logs, readText(log))
			}
		}
		wsBuilt, wsReused = unitTallyA(logs) // each unit once, whichever of the workspace's logs names it (P029)
		built, reused, stored, ran = built+wsBuilt, reused+wsReused, stored+wsStored, ran+wsRan
		spaces[id] = M{"seconds": round3(secs), "crates_built": wsBuilt, "crates_reused": wsReused, "steps_stored": wsStored, "steps_run": wsRan}
	}
	return M{"at": round3(now()), "repo": repo, "commit": sha, "status": status, "worked_seconds": round3(took - waited), "in_line_seconds": round3(waited), "machine_fault": machine,
		"crates_built": built, "crates_reused": reused, "steps_stored": stored, "steps_run": ran, "per_workspace": spaces,
		"workspaces": strings.Join(asked, " "), "forecast_seconds": round3(expect), "test_seconds": testing}
}

// writeBuildRowA appends a row to logs/builds.jsonl. A row without a status (a preflight's) is never a forecast's pass.
func writeBuildRowA(row M) {
	record, _ := json.Marshal(row)
	appendLine(p("logs", "builds.jsonl"), string(record))
}

// soFar is how long the running build has worked and how long it has waited, for the flags.
func (r *stageRun) soFar() M {
	waited := r.waited + inLineS() - float64(r.inLineBefore)/1e9
	return M{"at": round3(now()), "repo": r.repo, "commit": r.sha, "worked_seconds": now() - r.began - waited, "in_line_seconds": waited}
}

// lint runs the web lints and type checks, which open Class B: they take no place in the line, and a build with a lint error never joins it.
func (r *stageRun) lint(deadline float64, say bool) (steps []M, ok bool) {
	doc, err := classARun(r.repo, r.sha, r.cfg, r.asked, true, r.rkey, p("logs", "checks", r.rkey, r.sha[:12]), deadline)
	if err != nil {
		return []M{{"name": "lint", "status": "fail", "reason": err.Error()}}, false
	}
	for _, row := range objs(doc["checks"]) {
		row["name"] = row["id"]
		steps = append(steps, row)
	}
	if steps = append(objs(doc["setup"]), steps...); say {
		printSteps(steps, "")
	}
	return steps, doc["status"] == "pass"
}

// onGitHub is a hosted runner: it has no line that others wait in.
// recordJobRunB writes the run a job belongs to, once per job, whole and synced: a reader at the same moment never finds it empty (attack 22, 3).
func recordJobRunB(id, run string) error {
	if err := os.MkdirAll(p("jobs", id), 0o755); err != nil {
		return err
	}
	return writeBytes(p("jobs", id, "run"), []byte(run))
}

func onGitHub() bool { return os.Getenv("GITHUB_ACTIONS") == "true" }

// flagsOf is what Adrian is told of a build. His limits, 22 December 2026: 10 minutes of work, 30 of waiting in line. The wait is no
// part of the build's own time, and is kept beside it.
func flagsOf(row M) (flags []string) {
	what := filepath.Base(str(row, "repo")) + " at " + short(str(row, "commit"))
	if worked, _ := num(row, "worked_seconds"); worked >= 600 {
		flags = append(flags, fmt.Sprintf("%s worked over 10 minutes (%.0f)", what, worked/60))
	}
	if took, _ := num(row, "preflight_seconds"); took >= 120 {
		flags = append(flags, fmt.Sprintf("the preflight of %s took over 2 minutes (%.0f)", what, took/60))
	}
	if waited, _ := num(row, "in_line_seconds"); waited >= 1800 {
		flags = append(flags, fmt.Sprintf("%s waited in line over 30 minutes (%.0f)", what, waited/60))
	}
	if id := str(row, "machine_fault"); id != "" {
		flags = append(flags, what+" failed for a fault of the machine, not of its code, in "+id)
	}
	return flags
}

// inLine is how long this run has waited for the compile lane, and inLineSince when its present wait began (0: it does not wait).
var inLine, inLineSince atomic.Int64

// inLineS is that wait in seconds, the present one with it.
func inLineS() float64 {
	since := inLineSince.Load() // read first: a wait that ends now is counted twice for a moment, and never missed
	waited := float64(inLine.Load()) / 1e9
	if since != 0 {
		waited += time.Since(time.Unix(0, since)).Seconds()
	}
	return waited
}

// tellFlags tells each limit once, the moment the running build passes it and not when it ends. Call what it returns at the end.
func tellFlags(every time.Duration, row func() M, tell func(string)) func() {
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		told := map[string]bool{}
		for tick := time.NewTicker(every); ; {
			for _, flag := range flagsOf(row()) {
				if limit, _, _ := strings.Cut(flag, " ("); !told[limit] {
					told[limit] = true
					tell(flag)
				}
			}
			select {
			case <-stop:
				tick.Stop()
				return
			case <-tick.C:
			}
		}
	}()
	return func() { close(stop); <-done }
}

// ranSix1 is whether a passing row ran any step. A build answered wholly from the store took seconds and tells nothing of a compile (six, 26 December 2026).
// A row written before steps_run is taken as before, unless it built no crate and worked under 5 s: that is a build answered from the store.
func ranSix1(row M) bool {
	if steps, ok := num(row, "steps_run"); ok {
		return steps > 0
	}
	worked, _ := num(row, "worked_seconds")
	built, _ := num(row, "crates_built")
	return built > 0 || worked >= 5
}

// forecast is how long these workspaces of this repository took to build here: the middle of their last five passing builds that ran
// a step, and how many it had. Adrian, 16 October 2026: "We should be able to properly estimate how long a build will take, capture and refine constantly".
// It also tells what each test command took when it last ran in a passing build of the repository here.
func forecast(repo, asked string) (float64, int, map[string]float64) {
	took, tests := []float64(nil), map[string]float64{}
	raw, _ := os.ReadFile(p("logs", "builds.jsonl"))
	for _, line := range splitLines(string(raw)) {
		row := M{}
		if json.Unmarshal([]byte(line), &row) != nil || str(row, "repo") != repo || str(row, "status") != "pass" {
			continue
		}
		ran, _ := row["test_seconds"].(M)
		for name := range ran {
			if seconds, _ := num(ran, name); seconds > 0 { // a test answered from the store has no time: it keeps the last real one (six, 26 December 2026)
				tests[name] = seconds
			}
		}
		if worked, _ := num(row, "worked_seconds"); str(row, "workspaces") == asked && ranSix1(row) {
			took = append(took, worked)
		}
	}
	if took = took[max(0, len(took)-5):]; len(took) == 0 {
		return 0, 0, tests
	}
	slices.Sort(took)
	return took[len(took)/2], len(took), tests
}

// tellAdrian puts a flag in this build's output, in logs/flags.log, on the Mac on the screen and in Pulse's watchdog chat.
func tellAdrian(flag string) {
	eprint("FLAG " + flag + ". Report this to Adrian now.")
	logLine("flags", flag)
	if runtime.GOOS == "darwin" {
		_ = exec.Command("osascript", "-e", "on run argv", "-e", "display notification (item 1 of argv) with title \"Gate\"", "-e", "end run", flag).Run()
	}
	tellPulse(flag)
}

// tellPulse sends a flag to Adrian's watchdog chat on every system, since 23 December 2026. Best effort: 5 seconds at most, errors ignored.
func tellPulse(flag string) {
	helper := either(runtime.GOOS == "windows", filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "Pulse", "Helpers", "pulse.exe"), "/Applications/Pulse.app/Contents/Helpers/pulse")
	// the e2e tests' stand-in comes first on PATH, as osascript does
	if found, err := exec.LookPath("pulse"); err == nil {
		helper = found
	}
	if _, err := os.Stat(helper); err != nil || onGitHub() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, helper, "chat", "send", "watchdog", "--stdin")
	cmd.Stdin = strings.NewReader(flag)
	_ = cmd.Run()
}

// keepEarlier puts into this run's records the workspaces that an earlier build of the same commit made and this one did not name. Each
// build wrote over the last, so the crates of the first of two builds could not be published (MailRight, 22 December 2026).
func (r *stageRun) keepEarlier(build, test M) {
	wasBuild, wasTest := readJSON(resultFile(r.rkey, r.tree, "build")), readJSON(resultFile(r.rkey, r.tree, "test"))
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
			if stopped(step) { // a step that never started has no log to look in
				row["reason"], row["tail"] = str(step, "reason"), str(step, "tail")
			}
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
	return M{"schema": "rustright.build/1", "commit": r.sha, "tree": r.tree, "preflight_digest": resultDigest(r.rkey, r.tree, "preflight"),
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
	if err := notBuiltHere(run.repo); err != nil && route == "ci" {
		return refused(a, err)
	}
	holdFolder(route, run.repo, run.sha)
	defer func() { held.leave() }()
	selected, err := run.selected(a.val["workspace"], route == "remote") // remote takes no --workspace: CI runs every workspace
	if err != nil {
		return refused(a, err)
	}
	if why := either(needsCommit(run.repo, run.sha, "CI") != "", needsCommit(run.repo, run.sha, "CI"), ciStartable(run.repo, run.sha)); why != "" {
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
	release := func() {} // remote compiles nothing here, and waits for nobody who does
	if route == "ci" {
		if release, err = run.lockBuilds(selected, needsRust(selected)); err != nil {
			return refused(a, err)
		}
	}
	defer leaveLane()
	out := M{"commit": run.sha, "tree": run.tree, "preflight_digest": resultDigest(run.rkey, run.tree, "preflight")}
	if route == "ci" {
		code, doc := run.buildAndTest("build", selected, !a.flag["json"])
		if doc == nil {
			release()
			return refused(a, refusal{folderProblem(run.repo, run.sha)})
		}
		out["build_digest"], out["test_digest"] = doc["build_digest"], doc["test_digest"]
		if code != exitOK {
			release()
			out["status"] = either(code == exitChanged, "changed", either(code == exitFailed, "fail", "refused"))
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
	} else if why := str(ci, "error"); why != "" {
		fmt.Println("CI: " + why)
	} else {
		fmt.Printf("CI: %v %v  %v\n", ci["status"], ci["conclusion"], ci["url"])
	}
	return code
}

// ciExit is the exit code of a workflow's conclusion: a success is 0, a cancelled run 2, and any other end (a failure, a timeout) 1 (P039).
func ciExit(conclusion string) int {
	return either(conclusion == "success", exitOK, either(conclusion == "cancelled", exitUsage, exitFailed))
}

// watchFirstPause and watchMaxPause: the wait before the next look at a run doubles from the first to the most (26 December 2026).
var watchFirstPause, watchMaxPause = time.Second, 15 * time.Second

// dispatchAndWatch starts the workflow, with no record of the start left on GitHub, and watches its run until GitHub says it is completed. A transient fault of gh is never held
// against the commit: nothing is kept that a second try would find in its way. It writes ci-<commit>.json, since commits can share a tree, and exits 0 for a success, 1 for a failure, 2 for any other end.
func (r *stageRun) dispatchAndWatch(route, slug string) (int, M) {
	sent := M{}
	stop := func(format string, a ...any) (int, M) { // a run that was sent stays named, whatever ended the watch
		sent["status"], sent["error"] = "refused", fmt.Sprintf(format, a...)
		return exitUsage, sent
	}
	wf, ref, err := dispatchWorkflow(r.repo, r.sha)
	if err != nil {
		return stop("%v", err)
	}
	if _, why := remoteSource(r.repo, r.sha); why != "" { // visibility is read again, as late as it can be
		return stop("%s", why)
	}
	start, why := r.startRun(slug, wf, ref) // the request is recorded before it is posted, and an unknown answer is cleared up by its run (P054)
	if why != "" {
		return stop("%s", why)
	}
	url := fmt.Sprintf("https://github.com/%s/actions/runs/%d", slug, start.WorkflowRunID)
	deadline := time.Now().Add(6 * time.Hour)
	sent["workflow_run_id"], sent["url"] = start.WorkflowRunID, url
	failures, limits := 0, 0
	for delay := watchFirstPause; ; delay = min(delay*2, watchMaxPause) {
		pause := delay
		out, code, ok := ghCall(ghReadWait, "api", "-i", "-H", "X-GitHub-Api-Version: "+ghAPIVersion, fmt.Sprintf("repos/%s/actions/runs/%d", slug, start.WorkflowRunID),
			"--jq", `.status + " " + .head_sha + " " + (.conclusion // "")`)
		_, said, _ := strings.Cut(strings.ReplaceAll(out, "\r\n", "\n"), "\n\n")
		if f := strings.Fields(said); ok && code == 0 && len(f) >= 2 {
			failures, limits = 0, 0
			if f[0] == "completed" { // the run has ended, whichever commit it names: the next request for this commit is a new one (P054)
				start.State = "ended"
				if err := writeJSON(startFile(r), start); err != nil { // the next request then reads this run's result once more, and starts none
					eprint("the run has ended, but its start record could not be written: " + err.Error())
				}
			}
			if f[0] == "completed" && f[1] != r.sha {
				return stop("the run at %s is of commit %s, not of %s: it says nothing about this commit", url, f[1], r.sha)
			}
			if f[0] == "completed" {
				conclusion := either(len(f) > 2, f[2], "")
				ci := M{"schema": "rustright.ci/1", "commit": r.sha, "tree": r.tree, "route": route, "run_id": start.RequestID, "workflow": wf,
					"workflow_run_id": start.WorkflowRunID, "url": url, "status": "completed", "conclusion": conclusion}
				if err := writeJSON(resultFile(r.rkey, r.tree, "ci-"+r.sha), ci); err != nil {
					return stop("could not write the receipt: %v", err)
				}
				return ciExit(conclusion), ci
			}
		} else if wait, is := limited(out, time.Now(), limits); is { // no fault of the run's, and it is never sent again
			pause, limits = min(wait, time.Until(deadline)), limits+1
			eprint(fmt.Sprintf("GitHub limits requests: the next look is at %s, and the run goes on at %s", time.Now().Add(pause).Format("15:04:05"), url))
		} else if failures++; failures >= 5 {
			return stop("gh could not read run %d (%s) five times running; the run goes on at %s", start.WorkflowRunID, either(said != "", said, out), url)
		}
		for end := time.Now().Add(pause); time.Now().Before(end) && !stopping.Load(); time.Sleep(100 * time.Millisecond) {
		}
		if stopping.Load() || time.Now().After(deadline) { // after the wait: a run that was cancelled in it is not looked at again
			return stop("stopped watching run %d before it completed; the run goes on at %s", start.WorkflowRunID, url)
		}
	}
}
