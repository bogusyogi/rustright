// Broker execution, workspace ownership, durable runner lifecycle and shared jobserver.
package main

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func refuse(reason string) M { return M{"status": "refused", "reason": reason, "steps": []M{}} }

func copyFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, st.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		_ = os.Chtimes(dest, st.ModTime(), st.ModTime())
	}
	return err
}

func copyTree(src, dest string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dest, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if info.Mode()&os.ModeSymlink != 0 { // a link stays a link, to the same place
			link, err := os.Readlink(path)
			if err == nil {
				err = os.Symlink(link, target)
			}
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		return copyFile(path, target)
	})
}

// RR-02 shares Cargo intermediates across workspaces. Final targets stay private.
func buildDir() string { return sharedPath("cargo-build") }

// unfinishedFile is there once a step has not passed or a runner has stopped since the build folder was looked at:
// Cargo may have been stopped there before it recorded what it compiled (the lab, 15 December 2026).
func unfinishedFile() string { return sharedPath("cargo-unfinished") }

func noteUnfinished() { _ = writeBytes(unfinishedFile(), nil) }

// After interruption, drop stale units under the compile lease so Cargo rebuilds dependents before testing.
func clearUnfinished() {
	if !exists(unfinishedFile()) {
		return
	}
	left := false // the note stays until every unfinished unit is out, so a sweep that stops is done again
	units, _ := filepath.Glob(filepath.Join(buildDir(), "*", "build", "*", "*", "fingerprint"))
	more, _ := filepath.Glob(filepath.Join(buildDir(), "*", "*", "build", "*", "*", "fingerprint"))
	for _, records := range append(units, more...) {
		entries, _ := os.ReadDir(records)
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || strings.HasPrefix(name, "dep-") || strings.HasPrefix(name, "output-") || strings.HasSuffix(name, ".json") || name == "invoked.timestamp" {
				continue
			}
			if info, err := e.Info(); err == nil && info.Size() == 0 {
				if err := os.RemoveAll(filepath.Dir(records)); err != nil {
					left = true
					logLine("broker", "could not take out the unfinished unit "+filepath.Dir(records)+": "+err.Error())
				}
				break
			}
		}
	}
	if !left {
		remove(unfinishedFile())
	}
}

// Use shared Go caches, limit parallelism and require the installed toolchain (owner, 12 December).
func goEnv(jobs string) []string {
	flags := "-p=" + jobs + " -parallel=" + jobs
	return []string{"GOCACHE", p("go-build"), "GOMODCACHE", p("go-mod"), "GOFLAGS", flags, "GOTOOLCHAIN", "local"}
}

// Check the exact Go toolchain before direct QA or an executable build, within the request deadline.
func goReady(ws *Workspace, cwd string, env Env, left float64) string {
	if left <= 0 {
		return "workspace " + ws.ID + ": the request's deadline has passed"
	}
	c := exec.Command("go", "env", "GOVERSION")
	c.Dir, c.Env = cwd, env.list()
	quiet(c)
	if code, out, _ := capture(c, time.Duration(min(left, 30)*float64(time.Second))); code != 0 || strings.TrimSpace(out) != ws.Toolchain {
		return fmt.Sprintf("workspace %s pins Go %s; this machine's go is %q", ws.ID, ws.Toolchain, strings.TrimSpace(out))
	}
	return ""
}

// laneLock is the machine's one compile lane (RR-03): one for the user account whatever GATE_HOME a gate runs with,
// so a second home cannot open a second lane beside the first. Same-account trust (E3, option B), not a wall.
func laneLock() *OsLock {
	return &OsLock{path: sharedPath("compile-lane.lock")}
}

// Both locks can be held by another process. Check the stop conditions after
// each attempt, including the one that acquires the lock, before doing work.
func takeJobLock(lock *OsLock, job M, what string, poll time.Duration) string {
	for {
		held := lock.acquire()
		if endOnStop && stopping.Load() {
			if held {
				lock.release()
			}
			return "cancelled by name while it waited for " + what
		}
		if d, ok := num(job, "deadline"); ok && now() >= d {
			if held {
				lock.release()
			}
			return "over-deadline: the request's time (G16) ran out while it waited for " + what
		}
		if held {
			return ""
		}
		time.Sleep(poll)
	}
}

func takeLane(lane *OsLock, job M) string {
	return takeJobLock(lane, job, "the machine's compile lane", 200*time.Millisecond)
}

// clearOutputs removes declared outputs from the target, refusing any path that leaves it through a link.
func clearOutputs(target string, outputs []string) error {
	for _, rel := range outputs {
		clean := path.Clean(filepath.ToSlash(rel))
		if clean == "." || clean == "" || clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("declared output is not inside target: %s", rel)
		}
		out := filepath.Join(target, filepath.FromSlash(clean))
		if actual, err := filepath.EvalSymlinks(out); err == nil && actual != filepath.Join(realPath(target), filepath.FromSlash(clean)) {
			return fmt.Errorf("declared output traverses a symbolic link: %s", rel)
		}
		if err := os.RemoveAll(out); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// copyOutputs stages declared outputs and atomically swaps them into place.
func copyOutputs(target string, step planStep) string {
	if len(step.Outputs) == 0 {
		return ""
	}
	destRoot := p("artifacts", step.Key)
	if err := os.MkdirAll(filepath.Dir(destRoot), 0o755); err != nil {
		return err.Error()
	}
	stage, err := os.MkdirTemp(filepath.Dir(destRoot), ".outputs-")
	if err != nil {
		return err.Error()
	}
	clean := true
	defer func() {
		if clean {
			_ = os.RemoveAll(stage)
		}
	}()
	replacement, backup := filepath.Join(stage, "new"), filepath.Join(stage, "previous")
	for _, rel := range step.Outputs {
		src, dest := filepath.Join(target, filepath.FromSlash(rel)), filepath.Join(replacement, filepath.FromSlash(rel))
		if actual, err := filepath.EvalSymlinks(src); err == nil && actual != filepath.Join(realPath(target), filepath.FromSlash(rel)) {
			return "declared output traverses a symbolic link: " + rel
		}
		switch {
		case isDir(src):
			err = copyTree(src, dest)
		case isFile(src):
			err = copyFile(src, dest)
		default:
			return "declared output is missing: " + rel
		}
		if err != nil {
			return fmt.Sprintf("could not store output %s: %v", rel, err)
		}
	}
	sums := outputSums(replacement)
	if sums == nil {
		return "could not read declared outputs"
	}
	if err = settled(func() error { return os.Rename(destRoot, backup) }); err != nil && !os.IsNotExist(err) {
		return err.Error()
	}
	hadPrevious := err == nil
	restore := func(problem error) string {
		if hadPrevious {
			if rerr := settled(func() error { return os.Rename(backup, destRoot) }); rerr != nil {
				clean = false
				return fmt.Sprintf("%v; previous outputs remain at %s: %v", problem, backup, rerr)
			}
		}
		return problem.Error()
	}
	if err = settled(func() error { return os.Rename(replacement, destRoot) }); err != nil {
		return restore(err)
	}
	if err = writeJSON(sumsFile(step.Key), sums); err != nil {
		if rerr := os.RemoveAll(destRoot); rerr != nil {
			clean = !hadPrevious
			return fmt.Sprintf("%v; could not remove uncommitted outputs: %v", err, rerr)
		}
		return restore(err)
	}
	return ""
}

// execute runs one job: one workspace of one commit, Stage 2 under the compile lane and Stage 3 outside it.
func execute(job M, jobDir string) M {
	repo, sha := str(job, "repo"), str(job, "commit")
	wsID, to := str(job, "workspace"), str(job, "to")
	if repo == "" || sha == "" || wsID == "" || to == "" || stageIndex(to) < 1 {
		return refuse("the job file is incomplete")
	}
	if !isDir(repo) || !commitExists(repo, sha) {
		return refuse("the commit is not in that repository")
	}
	if !ownsTrees() {
		return refuse("no-process-ownership: this system gives the gate no Job Object, so nothing could end what a step starts")
	}
	if why := diskShort(); why != "" {
		return refuse(why)
	}
	cfg, source, err := resolveConfig(repo, sha)
	if err != nil {
		if _, bad := err.(*ConfigError); bad {
			return refuse("bad step list: " + err.Error())
		}
		return refuse(err.Error())
	}
	ws := cfg.workspace(wsID)
	if ws == nil {
		return refuse(fmt.Sprintf("the step list declares no workspace %q", wsID))
	}
	if deadline, ok := num(job, "deadline"); ok {
		cfg.deadline = deadline
	}
	if err := cfg.checkContext(true, to, []string{wsID}); err != nil {
		return refuse(err.Error())
	}
	if ws.TimeoutS > stepTimeoutS { // G16; a list that asks for more is refused when it is read, and here again
		return refuse(fmt.Sprintf("over-60m: workspace %q asks for %d seconds, and no step may run longer than %d", wsID, ws.TimeoutS, stepTimeoutS))
	}
	if d, ok := num(job, "deadline"); ok && now() >= d {
		return refuse("over-deadline: the request's time (G16) ran out before this workspace started")
	}
	if str(job, "steps_digest") != cfg.digest() {
		return refuse("step-list-changed: the step list in force is not the " +
			"one this job was checked under; run the gate again")
	}
	if !classAPassed(repo, sha, cfg) {
		return refuse("class-a-not-passed: Class A has no stored pass for " +
			"every check of this commit")
	}
	failNow := func(reason string) M { return M{"status": "fail", "steps": []M{}, "reason": reason} }
	rkey, err := repoKey(repo)
	if err != nil {
		return failNow("could not name the repository: " + err.Error())
	}
	// One copy of the commit for the repository, kept in place so unchanged files keep their times; each workspace
	// has its own outputs folder, and Cargo's intermediate files are the machine's one build folder (RR-02).
	base := p("builds", rkey)
	src := filepath.Join(base, "src")
	target := outputsDir(rkey, wsID)
	_ = os.MkdirAll(target, 0o755)
	var keep []string // what every workspace's setup left in the one copy stays there
	for i := range cfg.Workspaces {
		w := &cfg.Workspaces[i]
		keep = append(keep, setupKeep(repo, sha, w.Setup, filepath.Join(base, "setup", w.ID), w.Dir, "workspace:"+w.ID)...)
	}
	if _, _, err := syncCopy(repo, sha, src, filepath.Join(base, "index"), keep); err != nil {
		return failNow("could not move the build copy to the commit: " + err.Error())
	}
	cwd := filepath.Join(src, filepath.FromSlash(ws.Dir))
	if !isDir(cwd) {
		return failNow(fmt.Sprintf("the workspace folder %q is not in the commit", ws.Dir))
	}
	steps, err := workspacePlan(repo, sha, cfg, ws, to, true)
	if err != nil {
		return failNow("could not read the workspace's inputs: " + err.Error())
	}
	budget := cargoBudget()
	jobs := strconv.Itoa(budget["jobs"].(int))
	env := stepEnv(cfg.Env).with(
		"CARGO_TARGET_DIR", target, "CARGO_BUILD_BUILD_DIR", buildDir(), "CARGO_BUILD_JOBS", jobs, "GATE_JOBS", jobs,
		"GATE_COMMIT", sha, "GATE_WORKSPACE", wsID, "GATE_TARGET_DIR", target, "GATE_BUILD_DIR", buildDir(),
		"GATE_HOME", home(), "CARGO_TERM_COLOR", "never").with(goEnv(jobs)...)
	if ws.Kind == "go" {
		env = env.with("GOENV", "off", "GOWORK", "off", "GOPROXY", "off", "CGO_ENABLED", "0", "GOTOOLCHAIN", "local",
			"GOFLAGS", env["GOFLAGS"]+" -mod=readonly -trimpath")
		for _, key := range []string{"GOCACHE", "GOMODCACHE"} { // a cache the caller names is the one Go uses
			if value := os.Getenv(key); value != "" {
				env[key] = value
			}
		}
		if why := goReady(ws, cwd, env, capFor(job, ws)); why != "" {
			return refuse(why)
		}
		if len(ws.Inputs) > 0 { // the producers' stored outputs, staged read-only once their jobs are over
			if _, why := stageInputs(repo, sha, cfg, ws, cwd, rkey, func() float64 { return capFor(job, ws) }); why != "" {
				return refuse(why)
			}
		}
	}
	env["RUSTC_WRAPPER"] = "" // Stage 2 compiles: an empty wrapper bypasses a stale one in Cargo's config (RUSTDOC is not given: Cargo reads an empty one as a program)
	if ws.OnePass {           // every step of the workspace, the tests too: Cargo must find in each what the others built
		env["RUSTC_WORKSPACE_WRAPPER"], env["CLIPPY_ARGS"] = "clippy-driver", "-Dwarnings__CLIPPY_HACKERY__"
	}
	report, failed := []M{}, false
	anyRun := false
	for _, step := range steps {
		anyRun = anyRun || step.Run
	}
	if anyRun {
		var ok bool
		report, ok = setupRun(repo, sha, ws.Setup, cwd, filepath.Join(base, "setup", wsID),
			env.with("GATE_LANE", "setup"), jobDir, func() float64 { return capFor(job, ws) }, "workspace:"+wsID, cfg.workspaceContext(ws),
			func() string { return setupCopyProblem(repo, sha, src, filepath.Join(base, "index")) })
		for _, entry := range report {
			if s, timed := num(entry, "seconds"); timed {
				noteSeconds("setup", stepIdent(str(job, "repo_key"), wsID, str(entry, "name")), s)
			}
		}
		if failed = !ok; failed {
			noteUnfinished()
		} else {
			if problem := setupCopyProblem(repo, sha, src, filepath.Join(base, "index")); problem != "" {
				report = append(report, M{"name": "setup:verify", "status": "fail", "reason": "edited-the-commit", "tail": problem})
				failed = true
			}
		}
	}
	env = env.with("GATE_LANE", "build", "CARGO_TERM_VERBOSE", "true")
	var built, tests []planStep
	for _, step := range steps {
		if step.Class == "test" {
			tests = append(tests, step)
		} else {
			built = append(built, step)
		}
	}
	func() {
		compiles := false
		for _, step := range built {
			compiles = compiles || step.Run
		}
		if !compiles || failed || ws.Kind == "node" || ws.Kind == "go" { // Go takes no compile lane (OD-11)
			report = append(report, runSteps(job, built, failed, cwd, env, jobDir, ws, sha, target, base, src)...)
			return
		}
		// One compile at a time on the machine (RR-03): the lane is held for the compile steps, and given back
		// before the tests, which compile nothing.
		lane := laneLock()
		if why := takeLane(lane, job); why != "" {
			report = append(report, M{"name": "lane", "status": "fail", "reason": why})
			failed = true
			report = append(report, runSteps(job, built, true, cwd, env, jobDir, ws, sha, target, base, src)...)
			return
		}
		defer lane.release()
		clearUnfinished()
		if why := claimMembers(rkey, packageMembers(repo, sha, ws)); why != "" {
			report = append(report, M{"name": "members", "status": "fail", "reason": "member-clash", "tail": why})
			failed = true
		}
		report = append(report, runSteps(job, built, failed, cwd, env, jobDir, ws, sha, target, base, src)...)
	}()
	for _, entry := range report {
		failed = failed || entry["status"] == "fail"
	}
	// Tests run without the compile lane: a test step that tries to compile is refused.
	testEnv := env
	if !failed && slices.ContainsFunc(tests, func(step planStep) bool { return step.Run }) {
		testEnv = env.with("GATE_LANE", "test", "RUST_TEST_THREADS", either(env["RUST_TEST_THREADS"] != "", env["RUST_TEST_THREADS"], jobs))
	}
	report = append(report, runSteps(job, tests, failed, cwd, testEnv, jobDir, ws, sha, target, base, src)...)
	for _, entry := range report {
		failed = failed || entry["status"] == "fail"
	}
	return M{"status": either(failed, "fail", "pass"), "steps": report, "budget": budget, "target": target, "snapshot": src,
		"steps_from": source, "toolchain": digestOf(cfg.workspaceContext(ws))}
}

// capFor is how long a step may still run: its workspace's cap, and never past its request's deadline (G16, RR-04).
// Hitting it ends the step and what it started, as the cap always has.
func capFor(job M, ws *Workspace) float64 {
	limit := float64(ws.TimeoutS)
	if d, ok := num(job, "deadline"); ok {
		limit = min(limit, d-now())
	}
	return max(limit, 0)
}

// Stage verified, passed SHA-256 inputs read-only with the
// rightkit.gate-inputs/1 manifest. Refuse committed staging paths, links and junctions.
func stageInputs(repo, sha string, cfg *Config, ws *Workspace, cwd, rkey string, left func() float64) ([]inputRef, string) {
	if left() <= 0 { // never staged after the request's time is over (G16, reviewer O24)
		return nil, "inputs: the request's deadline has passed: nothing was staged"
	}
	refs, err := inputRefs(repo, sha, cfg, ws)
	if err != nil {
		return nil, "inputs: " + err.Error()
	}
	root, at := filepath.Join(cwd, ".gate-inputs"), strings.TrimSuffix(cwd, filepath.FromSlash(ws.Dir))
	for _, part := range append(strings.Split(path.Clean(ws.Dir), "/"), ".gate-inputs") { // the folder and every folder to it
		if at = filepath.Join(at, part); part == "." {
			continue
		} else if info, err := os.Lstat(at); err == nil && info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return nil, "inputs: " + at + " is a link or junction: inputs are staged only in the gate's own folder"
		}
	}
	if tracked, _ := gitRun(repo, nil, "", "ls-tree", "--name-only", sha, "--", path.Join(ws.Dir, ".gate-inputs")); strings.TrimSpace(tracked) != "" {
		return nil, "inputs: the commit has a .gate-inputs of its own in " + ws.Dir + ", the gate's folder for inputs"
	} else if info, err := os.Lstat(root); err == nil && (!info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0) {
		return nil, "inputs: " + root + " is a link, junction or file, not the gate's folder"
	}
	if err := filepath.WalkDir(root, func(at string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			return either(err != nil, err, fmt.Errorf("%s is a link or junction", at))
		}
		return os.Chmod(at, 0o755) // the last job's read-only copies, so they can be removed
	}); err != nil && !os.IsNotExist(err) {
		return nil, "inputs: " + err.Error()
	} else if err := os.RemoveAll(root); err != nil {
		return nil, "inputs: the last job's copies could not be removed: " + err.Error()
	}
	entries := []M{}
	for _, r := range refs {
		dst := filepath.Join(root, r.Workspace, filepath.FromSlash(r.Rel))
		if in, err := filepath.Rel(root, dst); err != nil || in == ".." || strings.HasPrefix(in, ".."+string(filepath.Separator)) || filepath.IsAbs(in) {
			return nil, "inputs: " + r.Workspace + "/" + r.Rel + " is not inside .gate-inputs"
		} else if r.Sha256 == "" {
			return nil, fmt.Sprintf("input %s of %s has not passed and been stored for commit %s: build %s first", r.Rel, r.Workspace, sha[:12], r.Workspace)
		} else if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return nil, "inputs: " + err.Error()
		} else if err := copyFile(p("artifacts", r.Key, filepath.FromSlash(r.Rel)), dst); err != nil {
			return nil, "inputs: " + err.Error()
		} else if fileDigest(dst) != r.Sha256 {
			return nil, fmt.Sprintf("input %s of %s is not what was stored (sha256 %s)", r.Rel, r.Workspace, r.Sha256)
		} else if err := os.Chmod(dst, 0o555); err != nil {
			return nil, "inputs: " + err.Error()
		}
		entries = append(entries, M{"workspace": r.Workspace, "rel": r.Rel, "sha256": r.Sha256})
	}
	if err := writeJSON(filepath.Join(root, "manifest.json"), M{"schema": "rightkit.gate-inputs/1", "commit": sha, "entries": entries}); err != nil {
		return nil, "inputs: " + err.Error()
	}
	return refs, ""
}

func runSteps(job M, steps []planStep, failed bool, cwd string, env Env, jobDir string,
	ws *Workspace, sha, target, base, src string) []M {
	report := []M{}
	for n, step := range steps {
		entry := M{"name": step.Name, "cmd": step.Cmd, "key": step.Key}
		if step.Why != "" {
			entry["why"] = step.Why
		}
		if len(step.Outputs) > 0 {
			entry["artifacts"] = p("artifacts", step.Key)
		}
		switch {
		case failed:
			entry["status"] = "not-run"
		case !step.Run: // named with the job that passed it, for admission to follow (SSOT D10)
			entry["status"], entry["passed_in"] = "cached", str(readJSON(cachePath(step.Key)), "job")
		default:
			logPath := filepath.Join(jobDir, fmt.Sprintf("%02d-%s.log", n+1, strings.ReplaceAll(step.Name, ":", "-")))
			if moved := copyIdentity(sha, src); moved != "" {
				entry["status"], entry["reason"] = "fail", "edited-the-commit"
				entry["tail"] = "before this step ran, the gate's copy was no longer the commit: " + moved
				report = append(report, entry)
				failed = true
				continue
			}
			if step.Class != "test" {
				marker := filepath.Join(target, ".gate-last-built.json")
				if last := readJSON(marker); last != nil {
					delete(last, step.Name)
					if err := writeJSON(marker, last); err != nil {
						entry["status"], entry["tail"] = "fail", "could not invalidate target pass: "+err.Error()
						report = append(report, entry)
						failed = true
						continue
					}
				}
			}
			remove(cachePath(step.Key))
			if capFor(job, ws) < 1 {
				entry["status"], entry["reason"] = "fail", "over-deadline"
				entry["tail"] = "the request's time (G16) ran out before this step started"
				report = append(report, entry)
				failed = true
				continue
			}
			if step.Class == "package" { // an earlier archive must not stand in for one this step fails to write
				if err := clearOutputs(target, step.Outputs); err != nil {
					entry["status"], entry["reason"], failed = "fail", err.Error(), true
					report = append(report, entry)
					continue
				}
			}
			activePath := p("jobs", str(job, "id"), "active.json")
			_ = writeJSON(activePath, M{"name": step.Name, "cmd": step.Cmd, "key": step.Key, "log": logPath})
			cargo := ws.Kind != "go" && ws.Kind != "node"
			runCmd, built, keep := step.Cmd, cargoTest{}, false
			if cargo && step.Class != "test" {
				runCmd, built, keep = noRunCommand(step.Cmd)
			}
			var code int
			var seconds float64
			var timedOut, handled bool
			if cargo && step.Class == "test" {
				code, seconds, timedOut, handled = runTestExes(step.Cmd, cwd, target, env, logPath, capFor(job, ws))
			}
			if !handled {
				code, seconds, timedOut = runLogged(runCmd, false, cwd, env, logPath, capFor(job, ws))
			}
			remove(activePath)
			entry["seconds"] = round3(seconds)
			entry["log"] = logPath
			problem := ""
			ok := code == 0
			// The job builds a commit. A step that changes the commit's
			// own files has built something else: put them back and fail.
			index := filepath.Join(base, "index")
			edited, known := copyDiffers(str(job, "repo"), sha, src, index, true)
			moved := copyIdentity(sha, src)
			switch {
			case !known:
				// Fail closed: what cannot be verified is not a pass.
				ok, entry["reason"] = false, "edited-the-commit"
				problem = "the gate could not compare its copy with the commit after this step, so no pass was stored."
			case len(edited) > 0:
				restoreFiles(str(job, "repo"), src, index, edited)
				ok, entry["edited"], entry["reason"] = false, edited, "edited-the-commit"
				problem = "this step changed files of the commit: " + strings.Join(edited, ", ") +
					"\nThey were put back. What it built is not a build of the commit, so no pass was stored."
			case moved != "":
				linkGit(str(job, "repo"), sha, src, index)
				ok, entry["reason"] = false, "edited-the-commit"
				problem = "this step left the commit: " + moved +
					".\nIt was put back. What it built is not a build of the commit, so no pass was stored."
			}
			if ok && keep {
				problem = keepTestExes(built, target, cwd, logPath, env, func() float64 { return capFor(job, ws) })
				ok = problem == ""
			}
			if ok {
				problem = copyOutputs(target, step)
				ok = problem == ""
			}
			if ok && step.Class != "test" {
				last := readJSON(filepath.Join(target, ".gate-last-built.json"))
				if last == nil {
					last = M{}
				}
				last[step.Name] = step.Key
				if err := writeJSON(filepath.Join(target, ".gate-last-built.json"), last); err != nil {
					ok, problem = false, "could not persist target pass: "+err.Error()
				}
			}
			if ok {
				cachePut(step.Key, step.Class, stepIdent(str(job, "repo_key"), ws.ID, step.Name), sha, str(job, "id"), seconds,
					keyedCmd(step.Cmd, ws.OnePass), step.Inputs, step.Extra)
				entry["status"] = "pass"
			} else {
				failed = true
				noteUnfinished()
				noteSeconds(step.Class, stepIdent(str(job, "repo_key"), ws.ID, step.Name), seconds) // G16: a failed or ended run counts
				entry["status"] = "fail"
				entry["exit"] = code
				entry["timed_out"] = timedOut
				entry["tail"] = either(problem != "", problem, logTail(logPath))
			}
		}
		if s := stored(step); s != nil && (entry["status"] == "pass" || entry["status"] == "cached") {
			entry["sha256"] = s["sha256"] // what is kept in its artifacts folder, as recorded (E2)
		}
		report = append(report, entry)
	}
	return report
}

// -- the runner: one process per job ------------------------------------------

// Match pkg-config only inside Cargo build-script stderr. A compiler diagnostic can quote the same text.
var missingSystemLibrary = regexp.MustCompile("(?m)^[ \\t]+The system library `[^`\\r\\n]+` required by crate `[^`\\r\\n]+` was not found\\.\\r?$")

// Map terminal results to Legion's pass, code-failure, refused, cancelled and infrastructure outcomes.
func outcomeOf(result M) string {
	switch str(result, "status") {
	case "pass", "refused", "cancelled":
		return str(result, "status")
	case "fail":
		for _, step := range objs(result["steps"]) {
			if str(step, "status") == "fail" {
				code, _ := num(step, "exit")
				tail := strings.ReplaceAll(str(step, "tail"), "\r\n", "\n")
				_, failure, _ := strings.Cut("\n"+tail, "\nerror: failed to run custom build command for `")
				_, stderr, _ := strings.Cut(failure, "\n  --- stderr\n")
				missing := code == 101 && step["timed_out"] != true && missingSystemLibrary.MatchString(stderr)
				if strings.HasPrefix(str(step, "name"), "setup:") || missing {
					return "infrastructure"
				}
				return "code-failure"
			}
		}
	}
	return "infrastructure"
}
