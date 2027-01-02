// The 0.6.1 stages, run in this process with no service: Stage 1 `gate preflight`. Each stage leaves one atomic
// result file under <GATE_HOME>/results/<repo_key>/<tree>/, and the next stage reads the one before it.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const testReceiptSchema = "rustright.test/1"

// resultFile is where a stage leaves its answer for a set of files, by the id git gives them (their tree): committed later, they keep it.
func resultFile(rkey, tree, name string) string { return p("results", rkey, tree, name+".json") }

// resultDigest is the digest of a stage's result file, the next stage's proof of what it stands on ("" when there is none).
func resultDigest(rkey, tree, name string) string {
	return fileDigest(resultFile(rkey, tree, name))
}

// stageRun is what Stage 1 settles about a commit.
type stageRun struct {
	repairFiles      []M
	updated          []string        // manifests and locks advanced before this snapshot
	nodePackages     *nodePackageSet // manifest identities for this run's source tree
	preflightReceipt string          // exact admitted bytes, kept with the build instead of the mutable latest slot

	repo, sha, tree, rkey, source, preflightDigest string
	trunk                                          string // origin/main when the checks were asked, for a list whose checks read history
	cfg                                            *Config
	classA                                         M
	preflight                                      M
	named                                          []string // the workspaces whose checks stand behind this run: those asked for, and those these files passed for before
	asked                                          []string // the workspaces asked for, and no others
	hostFault                                      bool     // every failed check failed for want of a program on this machine
	began, waited, repoWait                        float64  // when the build began and how long it stood in line, over the times its files changed before it compiled
	tries                                          int      // those times
	pins                                           M        // fresh RightKit evidence for this request only
	inLineBefore                                   int64    // of the time in the compile line, what waited counts already
}

// refusal is a request the stages cannot start: a usage or precondition fault, exit 2.
type refusal struct{ text string }

func (r refusal) Error() string { return r.text }

// openRun finds the repository, the commit and the step list in force.
func beginRun(a *parsed) (*stageRun, error) {
	ensureHome()
	watchStopSignals()
	return openRun(a)
}

func openRun(a *parsed) (*stageRun, error) {
	repo, sha, err := requestedCommit(a)
	if err != nil {
		return nil, err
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
	history.snapshot(run, a.val["workspace"])
	// Lock repair never qualifies a build. No build verb accepts --rightkit.
	if !a.flag["rightkit"] {
		span := history.stage("preflight", "", "", 0)
		if err := run.cfg.admitTestPolicy(a); err != nil {
			span.finish(M{"status": "refused"})
			return nil, err
		}
		span.finish(M{"status": "pass"})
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
func (r *stageRun) preflightPassed() bool {
	reason := r.preflightDecision()
	history.emit("gate.input.observed", time.Now(), M{"input_kind": "preflight_receipt", "reason": reason, "planned_cache_hit": reason == "hit"}, "")
	return reason == "hit"
}

func (r *stageRun) preflightDecision() string {
	if slices.ContainsFunc(r.cfg.Checks, func(c Check) bool { return c.ofTheMachine() && slices.Contains(r.asked, c.Workspace) }) {
		return "machine_revalidation"
	}
	if r.holdHistory() != nil {
		return "history_unavailable"
	}
	var doc M
	raw := readJSONInto(resultFile(r.rkey, r.tree, "preflight"), &doc)
	switch {
	case raw == nil:
		return "record_missing_or_unreadable"
	case str(doc, "schema") != "rustright.preflight/1":
		return "schema_mismatch"
	case str(doc, "status") != "pass":
		return "record_not_pass"
	case str(doc, "tree") != r.tree:
		return "tree_mismatch"
	case str(doc, "commit") != r.sha:
		return "revision_mismatch"
	case slices.ContainsFunc(r.named, func(id string) bool { return !slices.Contains(strs(doc["named"]), id) }):
		return "scope_mismatch"
	case !classAPassed(r.repo, r.sha, r.cfg, r.named, false):
		return "checks_not_current"
	}
	r.preflightDigest, r.preflightReceipt = sha256Hex(raw), string(raw)
	return "hit"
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
	if err := r.cfg.checkContext(false, "check", nil); err != nil {
		return refusal{"could not fingerprint the machine: " + err.Error()}
	}
	if err := r.holdHistory(); err != nil {
		return refusal{"cannot resolve the history the checks read: " + err.Error()}
	}
	logDir := p("logs", "checks", r.rkey, r.sha[:12])
	// Keep prior admissions only while their own named checks still have valid keys.
	// Each group records the scope actually checked by a repository-wide named check.
	var scopes []M
	var previous M
	before := readJSON(resultFile(r.rkey, r.tree, "preflight"))
	if str(before, "schema") == "rustright.preflight/1" && str(before, "tree") == r.tree && str(before, "status") == "pass" {
		oldScopes := objs(before["scopes"])
		if len(oldScopes) == 0 {
			oldScopes = []M{{"named": before["named"]}}
		}
		valid := true
		for _, scope := range oldScopes {
			group := strs(scope["named"])
			if len(group) == 0 || !classAKeysPassed(r.repo, r.sha, r.cfg, group, false) {
				valid = false
				break
			}
		}
		if valid {
			scopes, previous = oldScopes, before
		}
	}
	// Run checks for this request only. A global named check may depend on the
	// combination of names, so its cache key must retain that exact group.
	classA, err := classARun(r.repo, r.sha, r.cfg, r.asked, false, r.rkey, logDir, started+stepTimeoutS)
	if err != nil {
		return refusal{err.Error()}
	}
	if !slices.ContainsFunc(scopes, func(scope M) bool { return preflightScopeCovers(strs(scope["named"]), r.asked) }) {
		scopes = append(scopes, M{"named": append([]string{}, r.asked...)})
	}
	if previous != nil {
		for _, id := range strs(previous["named"]) {
			if !slices.Contains(r.named, id) && r.cfg.workspace(id) != nil {
				r.named = append(r.named, id)
			}
		}
	}
	checks, pass, noTool := []M{}, 0, 0
	rows := objs(classA["checks"])
	if previous != nil {
		// Report retained checks in declaration order, with fresh results taking precedence.
		byID := map[string]M{}
		for _, row := range objs(previous["checks"]) {
			byID[str(row, "id")] = M{"id": row["id"], "status": "cached", "seconds": 0, "log": row["log"]}
		}
		for _, row := range rows {
			byID[str(row, "id")] = row
		}
		rows = nil
		for _, check := range r.cfg.Checks {
			if row := byID[check.ID]; row != nil {
				rows = append(rows, row)
			}
		}
	}

	for _, row := range rows {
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
	r.preflight = M{"schema": "rustright.preflight/1", "commit": r.sha, "tree": r.tree, "trunk": r.trunk, "named": append([]string{}, r.named...), "scopes": scopes, "status": either(pass == len(checks), "pass", "fail"),
		"checks": checks, "counts": M{"pass": pass, "fail": len(checks) - pass, "total": len(checks)}}
	r.hostFault = noTool > 0 && noTool == len(checks)-pass
	if err := writeJSON(resultFile(r.rkey, r.tree, "snapshot"), M{"schema": "rustright.snapshot/1", "repo": r.repo, "repo_key": r.rkey,
		"commit": r.sha, "tree": r.tree, "steps_from": either(r.source == "commit: native-manifests", "native", strings.TrimPrefix(r.source, "commit: ")), "recorded_at": time.Now().UTC().Format(time.RFC3339)}); err != nil {
		return refusal{"could not write snapshot.json: " + err.Error()}
	}
	raw := encodeJSON(r.preflight)
	if err := writeBytes(resultFile(r.rkey, r.tree, "preflight"), raw, fileDigest); err != nil {
		return refusal{"could not write preflight.json: " + err.Error()}
	}
	r.preflightDigest, r.preflightReceipt = sha256Hex(raw), string(raw)
	return nil
}

// refused prints why a stage did not start, and is exit 2.
func refused(a *parsed, err error) int {
	a.show(M{"status": "refused", "error": err.Error()}, func(reply M) {
		eprint("refused: " + str(reply, "error"))
	})
	return exitUsage
}

// cmdPreflight is `gate preflight [repo] [--commit SHA] [--dry-run] [--json]`: Stage 0 and 1, here, never through
// a service. --dry-run prints the step list the commit resolves to and touches no home.
func cmdPreflight(a *parsed) int {
	if a.flag["dry-run"] {
		return inspectSteps(a)
	}
	run, err := beginRun(a)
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
func (r *stageRun) preflightInTurn(must bool) (passed bool, err error) {
	span := history.stage("preflight", "", "", r.tries+1)
	defer func() { span.finish(M{"status": either(passed, "pass", "fail")}) }()
	if !r.admitPins() {
		return false, nil
	}
	if must {
		history.emit("gate.input.observed", time.Now(), M{"input_kind": "preflight_receipt", "reason": "forced", "planned_cache_hit": false}, "")
	}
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

// The repository locks cover shared outputs through the test & result phases.
// Cargo still takes the account's single compile lane for every Rust compile.
func (r *stageRun) lockBuilds(selected []*Workspace) (func(), error) {
	asked := now() // repository contention counts as waiting, not working (build and ci)
	r.began = either(r.began == 0, asked, r.began)
	defer func() { elapsed := now() - asked; r.waited += elapsed; r.repoWait += elapsed }()
	paths := r.buildLockPaths(selected)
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

// lockRepo is one run at a time for what the lock names: the builds and tests of a repository share its outputs
// folders. A run waits for the one before it, and stops waiting when it is told to stop.
func (r *stageRun) lockRepo(path, what string) (func(), error) {
	lock := &OsLock{path: path}
	lane := "repository"
	if filepath.Base(path) == "preflight.lock" {
		lane = "preflight"
	} else if filepath.Base(path) == "results.lock" {
		lane = "results"
	}
	end := history.wait(lane, lock)
	why := takeJobLock(lock, nil, what, 100*time.Millisecond, true)
	end(why)
	if why != "" {
		return nil, refusal{why}
	}
	return lock.release, nil
}

func (r *stageRun) reportPreflight(a *parsed) int {
	reply := maps.Clone(r.preflight) // the stored preflight never holds the pins: they are looked up again on every run
	if pins := r.pins; pins != nil {
		reply["pins"] = pins
	}
	a.show(reply, func(M) {
		if why := str(reply, "error"); why != "" {
			eprint(why)
			return
		}
		printRun(M{"commit": r.sha, "repo": r.repo, "steps_from": r.source, "class_a": r.classA, "status": either(r.preflight["status"] == "pass", "", "fail")})
		if r.lintsAlone() {
			eprint("the web lints and type checks are no part of preflight: gate build runs them")
		}
	})
	if r.hostFault { // Node was not on PATH, and 80 checks were reported as broken code (RightPass, 22 December 2026)
		eprint("tool-missing: a program these checks start is not on PATH here. This says nothing about the code.")
		return exitUsage
	}
	return either(r.preflight["status"] == "pass", exitOK, exitFailed)
}

var (
	timingMu         sync.Mutex
	crateTiming      map[string]float64
	testBinaryTiming map[string]float64
)

func resetBuildTimings() {
	timingMu.Lock()
	defer timingMu.Unlock()
	crateTiming = map[string]float64{}
	testBinaryTiming = map[string]float64{}
}

func noteCrateTimings(crates map[string]float64) {
	if len(crates) == 0 {
		return
	}
	timingMu.Lock()
	defer timingMu.Unlock()
	if crateTiming == nil {
		return
	}
	for k, v := range crates {
		if v >= 0.1 {
			crateTiming[k] = round3(crateTiming[k] + v)
		}
	}
}

func noteTestBinaryTiming(name string, seconds float64) {
	if name == "" || seconds < 0.05 {
		return
	}
	timingMu.Lock()
	defer timingMu.Unlock()
	if testBinaryTiming == nil {
		return
	}
	testBinaryTiming[name] = round3(testBinaryTiming[name] + seconds)
}

func topTimings(in map[string]float64, limit int) map[string]float64 {
	if len(in) == 0 {
		return nil
	}
	type pair struct {
		k string
		v float64
	}
	list := make([]pair, 0, len(in))
	for k, v := range in {
		list = append(list, pair{k, v})
	}
	slices.SortFunc(list, func(a, b pair) int {
		if c := cmp.Compare(b.v, a.v); c != 0 {
			return c
		}
		return cmp.Compare(a.k, b.k)
	})
	if len(list) > limit {
		list = list[:limit]
	}
	out := make(map[string]float64, len(list))
	for _, p := range list {
		out[p.k] = p.v
	}
	return out
}

func snapshotBuildTimings() (map[string]float64, map[string]float64) {
	timingMu.Lock()
	defer timingMu.Unlock()
	return topTimings(crateTiming, 10), topTimings(testBinaryTiming, 10)
}

func slowestSummary(row M) string {
	type item struct {
		name string
		sec  float64
	}
	var all []item
	add := func(raw any) {
		switch m := raw.(type) {
		case map[string]float64:
			for k, v := range m {
				if v >= 1 {
					all = append(all, item{k, v})
				}
			}
		case M:
			for k := range m {
				if v, ok := num(m, k); ok && v >= 1 {
					all = append(all, item{k, v})
				}
			}
		}
	}
	add(row["crate_seconds"])
	add(row["test_binary_seconds"])
	if len(all) == 0 {
		return ""
	}
	slices.SortFunc(all, func(a, b item) int {
		if c := cmp.Compare(b.sec, a.sec); c != 0 {
			return c
		}
		return cmp.Compare(a.name, b.name)
	})
	if len(all) > 3 {
		all = all[:3]
	}
	parts := make([]string, len(all))
	for i, it := range all {
		parts[i] = fmt.Sprintf("%s %.0fs", it.name, it.sec)
	}
	return "; slowest: " + strings.Join(parts, ", ")
}

// cmdCheck is `gate check [repo] [--commit SHA] --workspace ID... [--json]`: Stage 1 and Class B lints/type checks only.
// It compiles no binary, runs no tests, and stores no build or test receipt.
func cmdCheck(a *parsed) int {
	run, err := beginRun(a)
	if err != nil {
		return refused(a, err)
	}
	if err := selfWork(run.repo, run.cfg.Workspaces...); err != nil {
		return refused(a, err)
	}
	if _, err := sharedRoot(); err != nil {
		return refused(a, refusal{err.Error()})
	}
	defer holdFolder("check", run.repo, run.sha).leave()
	selected, err := run.selected(a.val["workspace"], false)
	if err != nil {
		return refused(a, err)
	}
	if run.lintsAlone() {
		code, doc, preflight := run.lintAlone(a)
		if preflight {
			return run.reportPreflight(a)
		}
		if doc != nil {
			if run.pins != nil {
				doc["pins"] = run.pins
			}
			a.show(doc, nil)
		}
		return code
	}
	if len(selected) == 0 {
		return refused(a, refusal{"no workspace of this commit builds on this system, so nothing would be checked"})
	}
	unclaim, err := held.claimBuild(run.rkey, selected)
	if err != nil {
		return refused(a, err)
	}
	defer unclaim()
	defer leaveLane()
	pass, err := run.preflightInTurn(false)
	if err != nil {
		return refused(a, err)
	}
	if !pass {
		return run.reportPreflight(a)
	}
	release, err := run.lockBuilds(selected)
	if err != nil {
		return refused(a, err)
	}
	defer release()
	code, doc := run.checkOnly(selected, !a.flag["json"])
	if doc == nil {
		return refused(a, refusal{folderProblem(run.repo, run.sha)})
	}
	if run.pins != nil {
		doc["pins"] = run.pins
	}
	a.show(doc, nil)
	return code
}

func (r *stageRun) checkOnly(selected []*Workspace, say bool) (int, M) {
	resetBuildTimings()
	r.began = either(r.began == 0, now(), r.began)
	began := r.began
	r.inLineBefore = inLine.Load()
	deadline, results, code := began+r.waited+buildCapS, M{}, exitOK
	var changed []string
	lints, ok := r.lint(deadline, say)
	if !ok && folderProblem(r.repo, r.sha) != "" {
		return exitUsage, nil
	}
	type checkPart struct {
		job  M
		next func() (M, bool)
		done M
	}
	parts, jobs := make([]checkPart, len(selected)), make([]M, len(selected))
	list, stepDigest, named := readOnce(r.repo, r.sha), r.cfg.digest(), strings.Join(r.asked, " ")
	for i, ws := range selected {
		id := newID()
		job := M{"id": id, "repo": r.repo, "repo_key": r.rkey, "commit": r.sha, "verified_tree": r.tree, "workspace": ws.ID, "to": "b",
			"check_only": true, "no_cache": true, "steps_digest": stepDigest, "deadline": deadline, "may_move": false, "list": list, "named": named, "history": r.cfg.history, "class_a_ok": r.preflightDigest != ""}
		if held != nil {
			_ = os.MkdirAll(p("jobs", id), 0o755)
			_ = os.WriteFile(p("jobs", id, "run"), []byte(str(held.rec, "run_id")), 0o644)
		}
		next, stop := iter.Pull(func(yield func(M) bool) { yield(runWorkspace(job, func() { yield(nil) })) })
		defer stop()
		parts[i], jobs[i] = checkPart{job: job, next: next}, job
		if !ok {
			parts[i].done = M{"status": "fail", "steps": lints, "reason": "a lint failed, so nothing was checked"}
		}
	}
	r.planCohorts("b", either(ok, selected, nil), jobs, deadline)
	r.lintTogether("b", either(ok, selected, nil), jobs)
	for i, ws := range selected {
		part := &parts[i]
		for more := true; part.done == nil && more; {
			part.job["deadline"] = deadline
			part.done, more = part.next()
			deadline, _ = num(part.job, "deadline")
		}
		if str(part.done, "status") == "moved" {
			return exitUsage, nil
		}
		result := part.done
		results[ws.ID] = result
		if files, _ := result["edited"].([]string); files != nil {
			changed = files
		}
		if say {
			fmt.Printf("workspace %s: %s\n", ws.ID, str(result, "status"))
			printSteps(objs(result["steps"]), "  ")
			if reason := str(result, "reason"); reason != "" {
				fmt.Println("  " + reason)
			}
		}
		if outcome := outcomeOf(result); outcome != "pass" && outcome != "changed" && outcome != "not-run" {
			code = max(code, either(outcome == "code-failure", exitFailed, exitUsage))
		}
	}
	leaveLane()
	if held != nil {
		held.leave()
	}
	took, waited := now()-began, deadline-began-buildCapS
	status := either(code == exitOK && changed == nil, "pass", either(code == exitOK && changed != nil, "changed", "fail"))
	if stopping.Load() && status == "fail" {
		status = "cancelled"
	}
	code = either(status == "pass", exitOK, either(status == "changed", exitChanged, max(code, exitFailed)))
	if say {
		fmt.Printf("checked in %.0f s, %.0f s of it in line (no binary compiled; no build pass stored)\n", took, waited)
	}
	return code, M{"seconds": round3(took), "in_line_seconds": round3(waited), "commit": r.sha, "tree": r.tree,
		"status": status, "edited": changed, "preflight_digest": r.preflightDigest, "workspaces": results}
}

// cmdBuild is `gate build [repo] [--commit SHA] [--workspace ID...] [--release] [--to package] [--json]`: Stages 1 to 3 here.
// It exits 0 only when preflight.json, build.json and test.json all say pass.
func cmdBuild(a *parsed) int {
	run, err := beginRun(a)
	if err != nil {
		return refused(a, err)
	}
	if err := notBuiltHere(run.repo, run.cfg.Workspaces...); err != nil {
		return refused(a, err)
	}
	if a.flag["release"] || pinCI() {
		if why := needsCommit(run.repo, run.sha, "a release or CI build"); why != "" {
			return refused(a, refusal{why})
		}
	}
	if a.one("to", "build") == "package" {
		if why := needsCommit(run.repo, run.sha, "a package"); why != "" {
			return refused(a, refusal{why})
		}
	}
	if liveBuild(a) {
		probe := *run
		selected, e := probe.selectedBuild(a)
		if e != nil {
			return refused(a, e)
		}
		if len(selected) > 0 || probe.lintsAlone() {
			var code int
			if run, code = run.preparePins(a, 300); code != exitOK {
				return code
			}
			fresh := *run
			selected, e = fresh.selectedBuild(a)
			if e != nil {
				return refused(a, e)
			}
			if e = run.fetchMissing(selected); e != nil {
				return refused(a, e)
			}
		}
	}
	code, doc, run, preflight := run.buildRequest(a)
	if preflight {
		return run.reportPreflight(a)
	}
	pins := run.pins
	if doc != nil {
		if pins != nil {
			doc["pins"] = pins
		}
		if len(run.updated) > 0 {
			doc["updated"] = run.updated
		}
		a.show(doc, nil)
	}
	return code
}

// buildRequest releases all claims and build locks before reporting the result.
func (run *stageRun) buildRequest(a *parsed) (int, M, *stageRun, bool) {
	to := a.one("to", "build")
	defer holdFolder("build", run.repo, run.sha).leave()
	selected, err := run.selectedBuild(a)
	if err != nil {
		return refused(a, err), nil, run, false
	}
	if run.lintsAlone() && to == "build" {
		code, doc, preflight := run.lintAlone(a)
		return code, doc, run, preflight
	}
	if len(selected) == 0 {
		return refused(a, refusal{"no workspace of this commit builds on this system, so nothing would be built"}), nil, run, false
	}
	if to == "package" {
		if rest := run.notStoredBeside(selected); len(rest) > 0 {
			eprint("a release of this commit also needs, not named here and with no stored pass: " + strings.Join(rest, ", "))
		}
	}
	unclaim, err := held.claimBuild(run.rkey, selected)
	if err != nil {
		return refused(a, err), nil, run, false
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
			if release, err = run.lockBuilds(selected); err == nil {
				defer release()
			}
		}
		why := ""
		if err == nil && pass {
			if code, doc = run.buildAndTest(to, selected, !a.flag["json"]); doc != nil {
				break
			}
			why = "moved"
		} else if run.tries < 3 && !stopping.Load() {
			why = folderProblem(run.repo, run.sha)
		}
		if why == "" || a.one("commit", "") != "" && !pinned || to == "package" { // it is asked for one commit, and no other files will do
			if err == nil && pass {
				err = refusal{folderProblem(run.repo, run.sha)}
			}
			if err != nil {
				return refused(a, err), nil, run, false
			}
			return exitFailed, nil, run, true // Stage 2 does not start on files that failed Stage 1
		}
		eprint("files changed before anything was compiled: they are checked and built as they are now")
		delete(a.val, "commit") // Gate's own, of a detached run
		next, err := openRun(a)
		if err == nil {
			selected, err = next.selectedBuild(a)
		}
		if err != nil {
			return refused(a, err), nil, run, false
		}
		next.began, next.waited, next.tries, next.repoWait = run.began, run.waited, run.tries+1, run.repoWait
		run, held.rec["commit"] = next, next.sha
	}
	return code, doc, run, false
}

// lintsAlone is a repository that has web lints and no workspace, here or on another system.
func (r *stageRun) lintsAlone() bool {
	return len(r.cfg.Workspaces) == 0 && r.cfg.elsewhere == 0 && slices.ContainsFunc(r.cfg.Checks, func(c Check) bool { return c.Lint })
}

// lintAlone is the build of a repository that has web lints and no workspace: rightsites' ten type checks were run by nothing (24 December 2026).
func (r *stageRun) lintAlone(a *parsed) (int, M, bool) {
	if pass, err := r.preflightInTurn(false); err != nil {
		return refused(a, err), nil, false
	} else if !pass {
		return exitFailed, nil, true
	}
	steps, ok := r.lint(now()+stepTimeoutS, !a.flag["json"])
	status := either(ok, "pass", "fail")
	doc := M{"commit": r.sha, "tree": r.tree, "status": status, "lints": steps}
	if !a.flag["json"] {
		fmt.Println("lints: " + status + ". This repository has no workspace, so nothing was compiled")
	}
	return either(ok, exitOK, exitFailed), doc, false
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
	for i := 0; i < len(out); i++ {
		for n := i + 1; n < len(out) && len(out[i].Inputs) > 0; n++ { // declared producers cannot themselves consume inputs
			if producer := out[n]; slices.ContainsFunc(out[i].Inputs, func(in WorkspaceInput) bool { return in.Workspace == producer.ID }) {
				copy(out[i+1:n+1], out[i:n])
				out[i], i = producer, i+1
			}
		}
	}
	return out, nil
}

func compileQueueWaits(queue string) bool {
	waiting, _ := os.ReadDir(queue)
	return slices.ContainsFunc(waiting, func(w os.DirEntry) bool { return lockHeld(filepath.Join(queue, w.Name()), true) })
}

// buildAndTest runs each workspace as the runner runs a job, in this process: Stage 2 of every one that compiles Rust in one turn of
// the compile lane, then Stage 3 without it. The lane went back after each, and other apps compiled between the parts of one build
// (Adrian, 22 December 2026). It writes build.json and test.json, and gives the exit code and the document it answers with.
func (r *stageRun) buildAndTest(to string, selected []*Workspace, say bool) (int, M) {
	for _, ws := range selected {
		if err := r.cfg.admitWorkspaceTests(ws, to, false); err != nil {
			eprint(err.Error())
			return exitFailed, M{"status": "refused", "reason": err.Error()}
		}
	}
	resetBuildTimings()
	var changed []string
	r.began = either(r.began == 0, now(), r.began)
	began := r.began
	r.inLineBefore = inLine.Load()
	deadline, results, code, machine := began+r.waited+buildCapS, map[string]M{}, exitOK, ""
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
	lints, ok := r.lint(deadline, say)
	if !ok && r.tries < 3 && folderProblem(r.repo, r.sha) != "" {
		return exitUsage, nil
	}
	type buildPart struct {
		job  M
		next func() (M, bool)
		done M
	}
	dirtyAnchor := ""
	if r.sha == r.tree && slices.ContainsFunc(selected, func(ws *Workspace) bool { return len(ws.Tests) > 0 }) {
		if rows := checkoutLog(r.repo, "-1"); len(rows) == 1 {
			dirtyAnchor = sha256Hex([]byte(rows[0]))
		} else if status, err := gitRunUntil(r.repo, nil, "", now()+3, "status", "--porcelain=v2", "--branch", "--untracked-files=no"); err == nil && strings.HasPrefix(status, "# branch.oid (initial)\n") {
			dirtyAnchor = "unborn" // Git, not an empty or missing reflog, established there was no HEAD commit
		}
	}
	parts, jobs := make([]buildPart, len(selected)), make([]M, len(selected))
	list, stepDigest, named := readOnce(r.repo, r.sha), r.cfg.digest(), strings.Join(r.asked, " ")
	for i, ws := range selected {
		id := newID()
		job := M{"id": id, "repo": r.repo, "repo_key": r.rkey, "commit": r.sha, "verified_tree": r.tree, "workspace": ws.ID, "to": to,
			"steps_digest": stepDigest, "deadline": deadline, "may_move": r.tries < 3, "list": list, "named": named, "history": r.cfg.history, "dirty_anchor": dirtyAnchor, "class_a_ok": r.preflightDigest != ""}
		if held != nil {
			_ = os.MkdirAll(p("jobs", id), 0o755)
			_ = os.WriteFile(p("jobs", id, "run"), []byte(str(held.rec, "run_id")), 0o644)
		}
		next, stop := iter.Pull(func(yield func(M) bool) { yield(runWorkspace(job, func() { yield(nil) })) }) // it stops three times: linted, compiled, and its tests compiled
		defer stop()
		parts[i], jobs[i] = buildPart{job: job, next: next}, job
		if !ok {
			parts[i].done = M{"status": "fail", "steps": lints, "reason": "a lint failed, so nothing was compiled"}
		}
	}
	r.planCohorts(to, either(ok, selected, nil), jobs, deadline)
	r.lintTogether(to, either(ok, selected, nil), jobs)
	// When a build fails, keep diagnosing until another app needs the lane.
	// Report the first failure even if the waiter arrives during test compilation.
	after, first, linted := "", "", []string(nil)
	finish := func(part *buildPart) {
		for ok := true; part.done == nil && ok; {
			part.done, ok = part.next()
		}
	}
	// Run completed tests beside later test compiles, then drain before Go or Node.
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
	if ok && r.cfg.Parallel && to == "build" {
		noCargoDir() // made once first: a test could run a half-written stand-in
		if budget > 1 {
			tester()
		}
	}
	for turn, linting := range []bool{true, false, false} { // the last is the compile of the tests, once every part of the app is built
		// Never admit a failed sibling into a later shared command.
		if turn == 2 && !inheritedArrival() {
			leaveLane() // Even an entirely cached test phase must give the lane back before accounting and testing.
		}
		if turn > 0 {
			for i, part := range parts {
				if part.done == nil && part.job["failed"] != true {
					continue
				}
				groups, _ := part.job["cargo_steps"].(map[string]*jointCargo)
				for _, group := range groups {
					if !group.ran {
						group.names = slices.DeleteFunc(group.names, func(name string) bool { return name == selected[i].ID })
					}
				}
			}
		}
		broken := ""
		if ok && turn == 2 && r.cfg.Parallel && to == "build" { // the longest tests first: one of 18 s was compiled last and ran alone (RightKit, 25 December 2026)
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
			if after == "" && first != "" && compileQueueWaits(laneLock().path+".queue") {
				after = first
			}
			part.job["after"], part.job["deadline"] = after, deadline
			part.done, _ = part.next()
			deadline, _ = num(part.job, "deadline") // with the time it waited in line
			if str(part.done, "status") == "moved" {
				r.waited = deadline - began - buildCapS
				return exitUsage, nil
			}
			if part.job["failed"] == true || str(part.done, "status") == "fail" || str(part.done, "status") == "refused" {
				broken = either(broken == "", ws.ID, broken)
				if linting {
					linted = append(linted, ws.ID)
				}
			}
			if !linting && !onGitHub() && len(linted) == 0 && ok {
				first = cmp.Or(first, broken)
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
		} else if part.done == nil {
			testers.Wait()
			width := 1
			if ok && r.cfg.Parallel && to == "build" && after == "" {
				width = r.packageWidth(selected[i:], budget)
			}
			if width == 1 {
				part.job["after"], part.job["deadline"] = after, deadline
				finish(part)
				deadline, _ = num(part.job, "deadline")
			} else {
				wave := parts[i : i+width]
				for j := range wave {
					w := &wave[j]
					w.job["after"], w.job["deadline"], w.job["workers"] = after, deadline, budget/width
					w.done, _ = w.next()
					if str(w.done, "status") == "moved" {
						r.waited = deadline - began - buildCapS
						return exitUsage, nil
					}
				}
				var group sync.WaitGroup
				for j := range wave {
					w := &wave[j]
					if w.done == nil && r.exclusiveNodeTests(selected[i+j]) {
						// Resume through the build pause only. The tests
						// below still run once, in the requested order.
						group.Go(func() { w.done, _ = w.next() })
					} else {
						group.Go(func() { finish(w) })
					}
				}
				group.Wait()
				for j := range wave {
					finish(&wave[j])
				}
			}
		}
		leaveLane()
		result := part.done
		if str(result, "status") == "moved" {
			r.waited = deadline - began - buildCapS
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
	if status != "cancelled" { // read and written as one: two builds of the repository can end at once
		var written func()
		if written, err = r.lockRepo(p("builds", r.rkey, "results.lock"), "another build's results to be written"); err == nil {
			defer written()
			r.keepEarlier(build, test)
			raw := encodeJSON(build)
			if err = writeBytes(resultFile(r.rkey, r.tree, "build"), raw, fileDigest); err == nil {
				test["build_digest"] = sha256Hex(raw)
				err = writeBytes(resultFile(r.rkey, r.tree, "test"), encodeJSON(test), fileDigest)
				if err == nil {
					history.result(build, test)
				}
			}
		}
	}
	code = either(status == "pass", exitOK, either(status == "changed", exitChanged, max(code, exitFailed)))
	if err != nil && strings.HasPrefix(err.Error(), "cancelled while it waited for ") {
		status, code, machine = "cancelled", exitFailed, ""
	} else if err != nil { // a result nobody can read back is no pass (L116)
		eprint("the result of this build could not be written, so it is no pass: " + err.Error())
		status, code = "fail", exitUsage
	}
	took, waited := now()-began, deadline-began-buildCapS
	if say && status == "fail" && now() >= deadline {
		var done, left []string
		for _, ws := range selected {
			if st := str(results[ws.ID], "status"); st == "pass" {
				done = append(done, ws.ID)
			} else {
				left = append(left, ws.ID)
			}
		}
		fmt.Printf("the %d s of work one build may take (OD-30) ran out, so it was stopped: %d finished (%s), %d not finished or not reached (%s). Ask for those again: what is built is reused\n",
			buildCapS, len(done), strings.Join(done, " "), len(left), strings.Join(left, " "))
	}
	if say {
		fmt.Printf("took %.0f s, %.0f s of it in line%s\n", took, waited, either(of > 0, fmt.Sprintf(" (about %.0f s of work was expected)", expect), ""))
	}
	if status == "changed" {
		eprint("built, but files changed while it worked: " + someOf(changed) + ". What it made can be used and is in " + outputsDir(r.rkey, selected[0].ID) +
			". No pass is stored, so it is no release: run the gate again for that, and only what changed is compiled")
	}
	// What the shared build folder gave this build: asked of every build's row since 23 December 2026, when a wasted cache could only be found by reading step logs.
	built, reused, testing := 0, 0, map[string]float64{}
	for id, result := range results {
		for _, step := range objs(result["steps"]) {
			if strings.HasPrefix(str(step, "name"), "test:") && str(step, "status") == "pass" { // a cached one took no time
				testing[id+" "+str(step, "cmd")], _ = num(step, "seconds")
			}
			var b, u int
			if n, _ := fmt.Sscanf(strings.TrimSpace(str(step, "crates")), "crates: %d built, %d reused", &b, &u); n == 2 {
				built, reused = built+b, reused+u
			}
		}
	}
	cratesSec, testBinSec := snapshotBuildTimings()
	row := M{"at": round3(now()), "repo": r.repo, "commit": r.sha, "status": status, "worked_seconds": round3(took - waited), "in_line_seconds": round3(waited), "machine_fault": machine,
		"repository_wait_seconds": round3(r.repoWait), "compile_wait_seconds": round3(max(0, waited-r.repoWait)),
		"crates_built": built, "crates_reused": reused, "workspaces": strings.Join(asked, " "), "forecast_seconds": round3(expect), "test_seconds": testing}
	if held != nil {
		row["run_id"], row["requester"] = held.rec["run_id"], requesterOf(held.rec)
	}
	if len(cratesSec) > 0 {
		row["crate_seconds"] = cratesSec
	}
	if len(testBinSec) > 0 {
		row["test_binary_seconds"] = testBinSec
	}
	record, _ := json.Marshal(row)
	appendLine(p("logs", "builds.jsonl"), string(record))
	if machine != "" {
		tellAdrian(flagsOf(M{"repo": r.repo, "commit": r.sha, "machine_fault": machine})[0])
	}
	return code, M{"seconds": round3(took), "in_line_seconds": round3(waited), "commit": r.sha, "tree": r.tree, "status": status, "edited": changed, "preflight_digest": r.preflightDigest,
		"build_digest": resultDigest(r.rkey, r.tree, "build"), "test_digest": resultDigest(r.rkey, r.tree, "test"), "build": build, "test": test}
}

// soFar is how long the running build has worked and how long it has waited, for the flags.
func (r *stageRun) soFar() M {
	waited := r.waited + inLineS() - float64(r.inLineBefore)/1e9
	cratesSec, testBinSec := snapshotBuildTimings()
	return M{"at": round3(now()), "repo": r.repo, "commit": r.sha, "worked_seconds": now() - r.began - waited, "in_line_seconds": waited,
		"crate_seconds": cratesSec, "test_binary_seconds": testBinSec}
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
func onGitHub() bool { return os.Getenv("GITHUB_ACTIONS") == "true" }

// flagsOf is what Adrian is told of a build. His limits, 22 December 2026: 10 minutes of work, 30 of waiting in line. The wait is no
// part of the build's own time, and is kept beside it.
func flagsOf(row M) (flags []string) {
	what := filepath.Base(str(row, "repo")) + " at " + short(str(row, "commit"))
	if worked, _ := num(row, "worked_seconds"); worked >= 600 {
		flags = append(flags, fmt.Sprintf("%s worked over 10 minutes (%.0f%s)", what, worked/60, slowestSummary(row)))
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
var lineClock struct {
	sync.Mutex
	start time.Time
}

// inLineS is that wait in seconds, the present one with it.
func inLineS() float64 {
	lineClock.Lock()
	defer lineClock.Unlock()
	if !lineClock.start.IsZero() {
		return float64(inLine.Load())/1e9 + time.Since(lineClock.start).Seconds()
	}
	since := inLineSince.Load()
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

// forecast is how long these workspaces of this repository took to build here: the middle of their last five passing builds, and how many it
// had. Adrian, 16 October 2026: "We should be able to properly estimate how long a build will take, capture and refine constantly".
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
			tests[name], _ = num(ran, name)
		}
		if worked, _ := num(row, "worked_seconds"); str(row, "workspaces") == asked {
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
	quiet(cmd)
	cmd.Stdin = strings.NewReader(flag)
	_ = cmd.Run()
}

// Receipt comparisons must not install an unrequested workspace's toolchain.
func (r *stageRun) receiptContext(ws *Workspace) string {
	cfg := r.cfg
	if cfg == nil {
		return ""
	}
	if !cfg.probeOnly {
		cfg = &Config{probeOnly: true, repo: cfg.repo, sha: cfg.sha, deadline: cfg.deadline, Workspaces: cfg.Workspaces, Env: cfg.Env, Fingerprints: cfg.Fingerprints}
	}
	ctx := cfg.workspaceContext(ws)
	cfg.ctxMu.Lock()
	defer cfg.ctxMu.Unlock()
	if cfg.ctxFor[contextKey(cleanOrDot(ws.Dir), ws.Kind, true)].err != nil {
		return ""
	}
	return digestOf(ctx)
}

// keepEarlier carries unnamed workspaces only from a linked pair, read under results.lock.
func (r *stageRun) keepEarlier(build, test M) {
	wasBuild, wasTest := readJSON(resultFile(r.rkey, r.tree, "build")), readJSON(resultFile(r.rkey, r.tree, "test"))
	roster := map[string][2]int{} // unique count and highest canonical ordinal per donor workspace
	if storedBuildStatus(wasBuild, r.tree, "") == "missing" || r.sha == "" || str(wasBuild, "commit") != r.sha || str(wasTest, "commit") != r.sha ||
		str(wasBuild, "run_id") == "" || str(wasBuild, "preflight_digest") == "" ||
		linkedTestsStatus(wasTest, r.tree, resultDigest(r.rkey, r.tree, "build"), nil, roster) != "pass" { // shape/link only; never a donor test verdict
		return
	}
	mine := build["workspaces"].(M)
	earlier, _ := wasBuild["workspaces"].(M)
	kept, receipts := map[string]bool{}, M{}
	for id, space := range earlier {
		was, _ := space.(M)
		ws := r.cfg.workspace(id)
		if ws == nil || mine[id] != nil || was == nil || roster[id] != [2]int{len(ws.Tests), len(ws.Tests)} {
			continue
		}
		digest, _, valid := verifiedPreflight(wasBuild, id, r.tree)
		if !valid || str(was, "context_digest") == "" || str(was, "context_digest") != r.receiptContext(ws) {
			continue
		}
		_, receipt := admittedPreflight(wasBuild, id)
		delete(was, "preflight_digest")
		if digest != str(build, "preflight_digest") {
			was["preflight_digest"], receipts[digest], build["preflight_receipts"] = digest, receipt, receipts
		}
		mine[id], kept[id] = was, true
		if str(was, "status") != "pass" {
			build["status"] = "fail"
		}
	}
	outcomes, pass := test["outcomes"].([]M), test["counts"].(M)["pass"].(int) // testDoc just measured the selected rows
	for _, row := range objs(wasTest["outcomes"]) {
		if kept[str(row, "workspace")] {
			outcomes = append(outcomes, row)
			pass += either(str(row, "status") == "pass", 1, 0)
		}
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
			sums, found := step["sha256"]
			row := M{"name": step["name"], "status": stageStatus(str(step, "status")), "seconds": step["seconds"], "folder": either(found, str(step, "artifacts"), ""), "sha256": either[any](found, sums, M{})}
			if stopped(step) { // a step that never started has no log to look in
				row["reason"], row["tail"] = str(step, "reason"), str(step, "tail")
			}
			ok = ok && row["status"] == "pass"
			steps = append(steps, row)
		}
		ok = ok && str(result, "status") == "pass"
		// Bind the exact context that keyed the executed steps. Probing
		// again could relabel an earlier build after an environment change.
		identity := str(result, "toolchain")
		if identity == "" {
			identity = r.receiptContext(ws)
		}
		space := M{"kind": either(ws.Kind == "", "cargo", ws.Kind), "status": either(ok, "pass", "fail"), "steps": steps,
			"context_digest": identity}
		if reason := str(result, "reason"); reason != "" {
			space["reason"] = reason
		}
		spaces[ws.ID], all = space, all && ok
	}
	return M{"schema": "rustright.build/1", "run_id": newID(), "test_policy": "workload-v1", "rust_tests": "not-run", "rust_migration": "open", "commit": r.sha, "tree": r.tree, "preflight_digest": r.preflightDigest,
		"preflight_receipt": r.preflightReceipt, "status": either(all, "pass", "fail"), "workspaces": spaces}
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
			step, found := ran[name]
			status := either(found, stageStatus(str(step, "status")), "missing")
			seconds, _ := num(step, "seconds")
			pass += either(status == "pass", 1, 0)
			outcomes = append(outcomes, M{"workspace": ws.ID, "name": name, "status": status, "seconds": seconds, "log": str(step, "log"), "key": str(step, "key")})
		}
	}
	return M{"schema": testReceiptSchema, "commit": r.sha, "test_policy": "workload-v1", "rust_tests": "not-run", "rust_migration": "open", "tree": r.tree, "status": either(pass == len(outcomes), "pass", "fail"),
		"outcomes": outcomes, "counts": M{"pass": pass, "fail": len(outcomes) - pass, "total": len(outcomes)}}
}

// runCI is the two verbs that end in CI. A repository CI cannot be started on is refused before anything runs (OD-04):
// not a public GitHub repository, no workflow the gate can start, or a commit not yet pushed.
func runCI(a *parsed, route string) int {
	run, err := beginRun(a)
	if err != nil {
		return refused(a, err)
	}
	if route == "ci" {
		if err := notBuiltHere(run.repo, run.cfg.Workspaces...); err != nil {
			return refused(a, err)
		}
	}
	defer holdFolder(route, run.repo, run.sha).leave()
	ids, err := run.cfg.withTesters(a.val["workspace"])
	if err != nil {
		return refused(a, err)
	}
	selected, err := run.selected(ids, route == "remote") // remote takes no --workspace: CI runs every workspace
	if err != nil {
		return refused(a, err)
	}
	if why := needsCommit(run.repo, run.sha, "CI"); why != "" {
		return refused(a, refusal{why})
	}
	if !run.admitPins() {
		return run.reportPreflight(a)
	}
	if why := run.ciStartable(); why != "" {
		return refused(a, refusal{why})
	}
	ref := run.dispatchRef()
	unclaim, err := held.claimBuild(run.rkey, selected)
	if err != nil {
		return refused(a, err)
	}
	defer unclaim()
	slug, why := remoteSource(run.repo, run.sha, ref, "")
	if why != "" {
		return refused(a, refusal{why})
	}
	if kind, err := ghRun("api", "repos/"+slug+"/contents/.github/workflows/"+run.cfg.CI.Workflow, "--jq", ".type"); err != nil || kind != "file" {
		return refused(a, refusal{"cannot verify " + run.cfg.CI.Workflow + " on GitHub's default branch, as workflow dispatch requires"})
	}
	if pass, err := run.preflightInTurn(false); err != nil {
		return refused(a, err)
	} else if !pass {
		return run.reportPreflight(a)
	}
	defer leaveLane()
	out := M{"commit": run.sha, "tree": run.tree, "preflight_digest": run.preflightDigest}
	if route == "ci" { // remote compiles nothing here, and waits for nobody who does
		release, err := run.lockBuilds(selected)
		if err != nil {
			return refused(a, err)
		}
		code, doc := run.buildAndTest("build", selected, !a.flag["json"])
		release() // the copy is free again while GitHub runs the workflow
		if doc == nil {
			return refused(a, refusal{folderProblem(run.repo, run.sha)})
		}
		out["build_digest"], out["test_digest"] = doc["build_digest"], doc["test_digest"]
		if code != exitOK {
			out["status"] = either(code == exitChanged || doc["status"] == "cancelled", str(doc, "status"), either(code == exitFailed, "fail", "refused"))
			a.show(out, nil)
			return code
		}
	}
	code, ci := run.dispatchAndWatch(route, slug, ref, out)
	out["status"], out["ci"] = either(code == exitOK, "pass", either(code == exitFailed, "fail", "refused")), ci
	a.show(out, func(M) {
		details := fmt.Sprintf("%v %v  %v", ci["status"], ci["conclusion"], ci["url"])
		fmt.Println("CI: " + cmp.Or(str(ci, "error"), details))
	})
	return code
}

// dispatchAndWatch starts and watches one workflow attempt and stores its final result by commit, not tree alone.
func (r *stageRun) dispatchAndWatch(route, slug, ref string, local ...M) (int, M) {
	sent := M{}
	wf := r.cfg.CI.Workflow                          // Admission already checked the selected commit's config.
	stop := func(format string, a ...any) (int, M) { // a run that was sent stays named, whatever ended the watch
		sent["status"], sent["error"] = "refused", fmt.Sprintf(format, a...)
		if requestID := str(sent, "request_id"); requestID != "" {
			// An interrupted watcher is not a verdict; retain its exact provider submission.
			if persistErr := writeCompletionPending(requestID, M{"status": "unobserved", "workflow": wf,
				"workflow_run_id": sent["workflow_run_id"], "workflow_run_attempt": sent["workflow_run_attempt"], "url": sent["url"]}); persistErr != nil {
				eprint("gate: watcher state: " + persistErr.Error())
			}
		}
		return exitUsage, sent
	}
	if _, why := remoteSource(r.repo, r.sha, ref, slug); why != "" { // prove the already admitted destination again
		return stop("%s", why)
	} else if stopping.Load() {
		return stop("the gate was told to stop before dispatch; no hosted run was started")
	}
	sent["request_id"] = newID()
	pending := M{
		"slug": slug, "preflight_digest": r.preflightDigest, "status": "submitted", "origin": "gate", "requester": requester(), "repo": r.repo, "repo_key": r.rkey, "commit": r.sha, "tree": r.tree,
		"route": route, "source": r.source, "target": "hosted-ci", "workflow": wf,
		"artifact_identity": M{"workflow": wf, "commit": r.sha, "tree": r.tree}, "policy": "hosted-ci-terminal-receipt",
		"submitted_at": time.Now().UTC().Format(time.RFC3339),
	}
	if len(local) != 0 && route == "ci" {
		pending["build_digest"], pending["test_digest"] = local[0]["build_digest"], local[0]["test_digest"]
	}
	if err := writeCompletionPending(str(sent, "request_id"), pending); err != nil {
		return stop("could not persist the hosted request binding: %v", err)
	}
	localID := detachedID
	if localID == "" && held != nil {
		localID = str(held.rec, "run_id")
	}
	if localID != "" {
		if err := writeJSON(p("events", "links", localID+".json"), M{"request_id": sent["request_id"]}); err != nil {
			return refusedDispatch(sent, pending, fmt.Sprintf("cannot bind watch to request: %v", err))
		}
	}
	answer, code, answered := ghCall(120*time.Second, "api", "-X", "POST", "-H", "X-GitHub-Api-Version: "+ghAPIVersion,
		"repos/"+slug+"/actions/workflows/"+wf+"/dispatches", "-f", "ref="+ref,
		"-f", "inputs[request_id]="+str(sent, "request_id"), "-f", "inputs[expected_sha]="+r.sha, "-f", "inputs[expected_tree]="+r.tree)
	var started struct {
		ID int64 `json:"workflow_run_id"`
	}
	switch {
	case !answered:
		return stop("the CI dispatch %s, and whether GitHub started a run is unknown: verify request %s before retrying", either(stopping.Load(), "was interrupted", "timed out"), sent["request_id"])
	case code != 0 && dispatchRejected(answer):
		return refusedDispatch(sent, pending, "GitHub refused the workflow dispatch")
	case code != 0:
		return stop("gh ended with an error, and whether GitHub started a run is unknown: verify request %s before retrying\n%s", sent["request_id"], answer)
	case json.Unmarshal([]byte(answer), &started) != nil || started.ID <= 0:
		return stop("GitHub's dispatch answer names no workflow run; it may still have started: verify request %s before retrying", sent["request_id"])
	}
	url := fmt.Sprintf("https://github.com/%s/actions/runs/%d", slug, started.ID)
	deadline := time.Now().Add(6 * time.Hour)
	sent["workflow_run_id"], sent["workflow_run_attempt"], sent["url"] = started.ID, 1, url
	if err := writeCompletionPending(str(sent, "request_id"), M{"status": "watching", "workflow_run_id": started.ID, "workflow_run_attempt": 1, "url": url}); err != nil {
		return stop("could not persist hosted run identity %d: %v", started.ID, err)
	}
	failures, limits := 0, 0
	for delay := time.Second; !stopping.Load() && time.Now().Before(deadline); delay = min(delay*2, 15*time.Second) {
		pause := delay
		out, code, ok := ghCall(30*time.Second, "api", "-i", "-H", "X-GitHub-Api-Version: "+ghAPIVersion, fmt.Sprintf("repos/%s/actions/runs/%d/attempts/1", slug, started.ID),
			"--jq", `.status + " " + .head_sha + " " + (.conclusion // "")`)
		if stopping.Load() || !time.Now().Before(deadline) {
			break // a watch already stopped cannot certify a late reply
		}
		headers, said, _ := strings.Cut(strings.ReplaceAll(out, "\r\n", "\n"), "\n\n")
		if f := strings.Fields(said); ok && code == 0 && len(f) >= 2 {
			failures, limits = 0, 0
			switch {
			case f[1] != r.sha && (f[0] == "completed" || len(f[1]) == len(r.sha) && strings.Trim(f[1], "0123456789abcdef") == ""):
				return stop("the run at %s is of commit %s, not of %s: it says nothing about this commit", url, f[1], r.sha)
			case f[0] == "completed" && len(f) < 3:
				return stop("the completed run at %s reports no conclusion", url)
			case f[0] == "completed":
				ci := M{"schema": "rustright.ci/1", "commit": r.sha, "tree": r.tree, "route": route, "run_id": sent["request_id"], "request_id": sent["request_id"], "workflow": wf,
					"repo": r.repo, "repo_key": r.rkey, "source": r.source, "target": "hosted-ci", "origin": "gate",
					"workflow_run_id": started.ID, "workflow_run_attempt": 1, "url": url, "status": "completed", "conclusion": f[2]}
				ci["preflight_digest"] = r.preflightDigest
				if len(local) != 0 && route == "ci" {
					ci["build_digest"], ci["test_digest"] = local[0]["build_digest"], local[0]["test_digest"]
				}
				// Another request may replace the latest slot, never the earlier event receipt.
				if err := retainHosted(ci); err != nil {
					if _, notificationOnly := err.(notificationError); !notificationOnly {
						eprint("gate: cannot retain CI verdict: " + err.Error())
						return exitUsage, ci
					}
					eprint("gate: completion notification pending: " + err.Error())
				}
				return either(f[2] == "success", exitOK, either(f[2] == "failure", exitFailed, exitUsage)), ci
			}
		} else if wait, is := limited(headers, said, time.Now(), limits); is { // no fault of the run's, and it is never sent again
			pause, limits = min(wait, time.Until(deadline)), limits+1
			eprint(fmt.Sprintf("GitHub limits requests: the next look is at %s, and the run goes on at %s", time.Now().Add(pause).Format("15:04:05"), url))
		} else if failures++; failures >= 5 {
			return stop("gh could not read run %d (%s) five times running; the run goes on at %s", started.ID, either(said != "", said, out), url)
		}
		for end := time.Now().Add(pause); time.Now().Before(end) && !stopping.Load(); time.Sleep(100 * time.Millisecond) {
		}
	}
	return stop("stopped watching run %d before a completion was recorded; the run is at %s", started.ID, url)
}
