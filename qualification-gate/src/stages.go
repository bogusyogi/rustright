// The 0.6.0 stages, run in this process with no service: Stage 1 `gate preflight`. Each stage leaves one atomic
// result file under <GATE_HOME>/results/<repo_key>/<commit>/, and the next stage reads the one before it.
package main

import (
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

// preflight is Stage 0 and 1: the snapshot, and every check of the commit under the rustc tripwire. A check that
// passed for the same inputs is not run again. It writes snapshot.json, preflight.json and today's verdict file.
func (r *stageRun) runPreflight() error {
	started := now()
	r.cfg.probeOnly, r.cfg.deadline = true, started+stepTimeoutS
	if err := r.cfg.checkContext(false, "check", nil); err != nil {
		return refusal{"could not fingerprint the machine: " + err.Error()}
	}
	logDir := p("logs", "checks", r.rkey, r.sha[:12])
	classA, err := classARun(r.repo, r.sha, r.cfg, r.rkey, logDir, started+stepTimeoutS)
	if err != nil {
		return refusal{"could not move the check copy to the commit: " + err.Error()}
	}
	if _, err := writeVerdict(r.rkey, r.sha, r.tree, r.cfg.digest(), classA); err != nil {
		return refusal{"could not persist the verdict: " + err.Error()}
	}
	checks, pass := []M{}, 0
	for _, row := range objs(classA["checks"]) {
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
	run, err := openRun(a)
	if err != nil {
		return refused(a, err)
	}
	release, err := run.lockRepo()
	if err != nil {
		return refused(a, err)
	}
	defer release()
	if err := run.runPreflight(); err != nil {
		return refused(a, err)
	}
	return run.reportPreflight(a)
}

// lockRepo is one stage run at a time for a repository: its checks share one copy of the commit, and so do its
// builds and tests. A run waits for the one before it, and stops waiting when it is told to stop.
func (r *stageRun) lockRepo() (func(), error) {
	lock := &OsLock{path: p("builds", r.rkey, "stage.lock")}
	for end := time.Now().Add(stepTimeoutS * time.Second); !lock.acquire(); time.Sleep(100 * time.Millisecond) {
		if stopping.Load() || time.Now().After(end) {
			return nil, refusal{"another run of this repository did not end"}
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
	return either(r.preflight["status"] == "pass", exitOK, exitFailed)
}

// cmdBuild is `gate build [repo] [--commit SHA] [--workspace ID]... [--to package] [--json]`: Stages 1 to 3 here.
// It exits 0 only when preflight.json, build.json and test.json all say pass.
func cmdBuild(args []string) int {
	a, err := parseArgs(args, []string{"commit", "workspace", "to"}, []string{"json", "detach"})
	if to := a.one("to", "build"); err != nil || len(a.pos) > 1 || to != "build" && to != "package" {
		eprint("usage: gate build [repo] [--commit SHA] [--workspace ID]... [--to package] [--detach] [--json]")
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
	selected, err := run.selected(a.val["workspace"])
	if err != nil {
		return refused(a, err)
	}
	release, err := run.lockRepo()
	if err != nil {
		return refused(a, err)
	}
	defer release()
	if !run.preflightPassed() {
		if err := run.runPreflight(); err != nil {
			return refused(a, err)
		}
		if run.preflight["status"] != "pass" { // Stage 2 does not start on a commit that failed Stage 1
			return run.reportPreflight(a)
		}
	}
	code, doc := run.buildAndTest(a.one("to", "build"), selected, !a.flag["json"])
	if a.flag["json"] {
		printJSON(doc)
	}
	return code
}

// selected is the workspaces a request names, or all of them, in the order their outputs are needed.
func (r *stageRun) selected(only []string) ([]*Workspace, error) {
	if len(setOf(only)) != len(only) {
		return nil, refusal{"duplicate workspace selector"}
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
	verdict, _ := os.ReadFile(p("verdicts", r.rkey, r.sha+".json"))
	deadline, results, code := now()+stepTimeoutS, map[string]M{}, exitOK
	for _, ws := range selected {
		id := newID()
		job := M{"id": id, "repo": r.repo, "repo_key": r.rkey, "commit": r.sha, "workspace": ws.ID, "to": to,
			"steps_digest": r.cfg.digest(), "created": now(), "class_a_sha256": sha256Hex(verdict), "deadline": deadline}
		if err := writeJSON(p("jobs", id, "job.json"), job); err != nil {
			results[ws.ID] = refuse("could not record the job: " + err.Error())
			continue
		}
		runJob(id)
		result := readJSON(p("jobs", id, "result.json"))
		if result == nil {
			result = refuse("the runner left no result")
		}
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
	build, test := r.buildDoc(selected, results), r.testDoc(selected, results)
	_ = writeJSON(resultFile(r.rkey, r.sha, "build"), build)
	test["build_digest"] = resultDigest(r.rkey, r.sha, "build")
	_ = writeJSON(resultFile(r.rkey, r.sha, "test"), test)
	status := either(build["status"] == "pass" && test["status"] == "pass", "pass", "fail")
	code = either(status == "pass", exitOK, max(code, exitFailed))
	return code, M{"commit": r.sha, "tree": r.tree, "status": status, "preflight_digest": resultDigest(r.rkey, r.sha, "preflight"),
		"build_digest": resultDigest(r.rkey, r.sha, "build"), "test_digest": resultDigest(r.rkey, r.sha, "test"), "build": build, "test": test}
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
