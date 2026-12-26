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
	"sort"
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

// windowsLinkErrB says what a refused link needs on Windows, where making one takes Developer Mode or the right to make links (P102, 26 December 2026).
func windowsLinkErrB(err error) error {
	if err != nil && os.PathSeparator == '\\' {
		return fmt.Errorf("a link in a stored output could not be made: Windows needs Developer Mode or the right to make symbolic links: %w", err)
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
			return windowsLinkErrB(err)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		return copyFile(path, target)
	})
}

// RR-02 shares Cargo intermediates across workspaces. Final targets stay private.
func buildDir() string { return sharedPath("cargo-build") }

// hostTriple is the machine's own target as `rustc -vV` names it in a workspace's toolchain, or nothing.
func hostTriple(toolchain []string) string {
	if len(toolchain) < 2 {
		return ""
	}
	_, rest, _ := strings.Cut(toolchain[1], "\nhost: ")
	host, _, _ := strings.Cut(rest, "\n")
	return strings.TrimSpace(host)
}

// unfinishedFile is there once a step has not passed or a runner has stopped since the build folder was looked at:
// Cargo may have been stopped there before it recorded what it compiled (the lab, 15 December 2026).
func unfinishedFile() string { return sharedPath("cargo-unfinished") }

// noteUnfinished says the build folder may hold units that were not finished. A failure to write it is said, not hidden: the next build then
// cannot know what this one left, so the line is the only word about it (attack 24, 1).
func noteUnfinished() {
	if err := writeBytes(unfinishedFile(), nil); err != nil {
		eprint("gate: the unfinished note could not be written, so the next build cannot know what this one left: " + err.Error())
	}
}

// noteCompilingB writes the marker a compile holds while it works; without it a compile that is killed leaves units the next build takes for done
// (attack 24, 2).
func noteCompilingB() error { return writeBytes(compilingFile(), nil) }

// compilingFile is there while a build compiles. One that finds it there as it begins knows that the build before it was killed, or the
// machine stopped: that one could leave no note (24 December 2026). The compile lane lets one build at a time write it.
func compilingFile() string { return sharedPath("cargo-compiling") }

// After interruption, drop stale units under the compile lease so Cargo rebuilds dependents before testing.
func clearUnfinished() {
	if !exists(unfinishedFile()) && !exists(compilingFile()) {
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
		remove(compilingFile())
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
	goBin, why := fetchGoBin(ws.Toolchain, env, now()+left)
	if why != "" {
		return fmt.Sprintf("workspace %s: %s", ws.ID, why)
	}
	c := exec.Command(goBin, "env", "GOVERSION")
	c.Dir, c.Env = cwd, env.list()
	quiet(c)
	if code, out, ok := capture(c, time.Duration(min(left, goAnswerS)*float64(time.Second))); !ok {
		return "workspace " + ws.ID + ": " + goSilent
	} else if code != 0 || strings.TrimSpace(out) != ws.Toolchain {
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
	try, leave := lock.inTurn(what)
	defer leave()
	// The deadline is a stamp of the wall clock. What is left of it is counted from here on the monotonic clock, so setting the clock back
	// does not lengthen this wait (six1, 3).
	d, hasDeadline := num(job, "deadline")
	limit := time.Now().Add(time.Duration((d - now()) * float64(time.Second)))
	for {
		held := try()
		if endOnStop && stopping.Load() {
			if held {
				lock.release()
			}
			return "cancelled by name while it waited for " + what
		}
		if hasDeadline && !time.Now().Before(limit) {
			if held {
				lock.release()
			}
			return "over-deadline: the request's time (G16) ran out while it waited for " + what
		}
		if held {
			return ""
		}
		if err := lock.lasting(); err != nil {
			return err.Error()
		}
		time.Sleep(poll)
	}
}

// ownLane is the compile lane while this run has it: from its first compile until leaveLane, whatever parts it builds in between.
var ownLane *OsLock

func leaveLane() {
	if ownLane != nil {
		ownLane.release()
		ownLane = nil
	}
	if testTurn != nil {
		testTurn.release()
		testTurn = nil
	}
}

// testTurn is held by the one compile of tests that may stand in the compile lane or wait for it. It takes a new place behind everyone
// there and leaves after each part, so a build of an app never waits for more than one ("they don't fight for resources", Adrian, 23 December 2026).
var testTurn *OsLock

// testsWaitAtMost is how long one such compile lets others go first. Then it takes its run's own place, and the next one starts at the back again.
var testsWaitAtMost = 30 * time.Minute

// othersWait says whether another build stands in line for the compile lane this run holds.
func othersWait() bool {
	queue := laneLock().path + ".queue"
	waiting, _ := os.ReadDir(queue)
	return slices.ContainsFunc(waiting, func(w os.DirEntry) bool { return lockHeld(filepath.Join(queue, w.Name())) })
}

// Time in line is not the request's: its deadline (G16) moves on by the wait, or a build failed because another ran first.
func takeLane(lane *OsLock, job M) string {
	if ownLane != nil {
		return ""
	}
	came := now()
	inLineSince.Store(time.Now().UnixNano())
	why := ""
	if lane.last {
		turn := &OsLock{path: sharedPath("compile-tests.lock")}
		if why = takeJobLock(turn, M{}, "the compile of another build's tests", 50*time.Millisecond); why == "" {
			testTurn = turn
		}
	}
	if why == "" {
		why = takeJobLock(lane, M{}, "the machine's compile lane", 50*time.Millisecond)
	}
	inLine.Add(time.Now().UnixNano() - inLineSince.Load()) // counted before it ends: a test beside it must not lose this time for a moment
	inLineSince.Store(0)
	liveRuns("asked") // the build in front may have been killed while this one waited: its compiler is ended first
	if d, ok := num(job, "deadline"); ok {
		job["deadline"] = d + now() - came
	}
	return why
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
// It pauses twice: linted, then compiled. job["after"] then names the part of this build that failed, and it goes no further.
func execute(job M, jobDir string, pause func()) M {
	repo, sha := str(job, "repo"), str(job, "commit")
	wsID, to := str(job, "workspace"), str(job, "to")
	if repo == "" || sha == "" || wsID == "" || to == "" || stageIndex(to) < 1 {
		return refuse("the job file is incomplete")
	}
	if _, err := treeOf(repo, sha); !isDir(repo) || err != nil {
		return refuse("the files asked for are not in that repository")
	}
	if !ownsTrees() {
		return refuse("no-process-ownership: this system gives the gate no Job Object, so nothing could end what a step starts")
	}
	if why := diskShort(); why != "" {
		return refuse(why)
	}
	list, _ := job["list"].(stepList)
	if list == nil {
		list = readOnce(repo, sha)
	}
	cfg, source, err := list()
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
		cfg.ctxMu.Lock() // the crates of a build share it
		cfg.deadline = deadline
		cfg.history = str(job, "history")
		cfg.ctxMu.Unlock()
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
	// A named check's pass is kept under all the names asked for: asked with this workspace alone, a build of two was always refused (0.6.22 to 0.6.24).
	asked := strings.Fields(str(job, "named"))
	if !slices.Contains(asked, ws.ID) {
		asked = []string{ws.ID}
	}
	if !classAPassed(repo, sha, cfg, asked, false) {
		return refuse("class-a-not-passed: Class A has no stored pass for " +
			"every check of this workspace at this commit")
	}
	failNow := func(reason string) M { return M{"status": "fail", "steps": []M{}, "reason": reason} }
	rkey, err := repoKey(repo)
	if err != nil {
		return failNow("could not name the repository: " + err.Error())
	}
	// The steps run in the caller's checkout; each workspace has its own outputs folder, and Cargo's intermediate files
	// are the machine's one build folder (RR-02).
	target := outputsDir(rkey, wsID)
	_ = os.MkdirAll(target, 0o755)
	cwd := filepath.Join(repo, filepath.FromSlash(ws.Dir))
	steps, err := workspacePlan(repo, sha, cfg, ws, to, true)
	if err != nil {
		return failNow("could not read the workspace's inputs: " + err.Error())
	}
	jobs := strconv.Itoa(budgetNow())
	env := stepEnv(cfg.Env).with(
		"CARGO_TARGET_DIR", target, "CARGO_BUILD_BUILD_DIR", buildDir(), "CARGO_BUILD_JOBS", jobs, "GATE_JOBS", jobs,
		"GATE_COMMIT", sha, "GATE_WORKSPACE", wsID, "GATE_TARGET_DIR", target, "GATE_BUILD_DIR", buildDir(),
		"GATE_HOME", home(), "CARGO_TERM_COLOR", "never").with(goEnv(jobs)...)
	// A step list that names an output under release/ or debug/ keeps Cargo's layout without a target: its file would not be where it says.
	inProfileFolder := func(s Step) bool {
		return slices.ContainsFunc(s.Outputs, func(o string) bool { return strings.HasPrefix(o, "release/") || strings.HasPrefix(o, "debug/") })
	}
	if host := hostTriple(cfg.workspaceContext(ws).Toolchain); ws.HostTarget && host != "" && !slices.ContainsFunc(ws.Build, inProfileFolder) {
		env["CARGO_BUILD_TARGET"] = host
	}
	if v := minimumMacOS(repo, sha, ws.Dir); v != "" && env["MACOSX_DEPLOYMENT_TARGET"] == "" {
		env["MACOSX_DEPLOYMENT_TARGET"] = v
	}
	if name := missingProgram(steps, env); name != "" {
		return refuse(fmt.Sprintf("tool-missing: this machine has no program %q on PATH, which a step of %s runs; nothing was started", name, wsID))
	}
	if ws.Kind == "go" {
		env = env.with("GOENV", "off", "GOWORK", "off", "GOPROXY", "off", "CGO_ENABLED", "0", "GOTOOLCHAIN", "local",
			"GOFLAGS", env["GOFLAGS"]+" -mod=readonly -trimpath")
		for _, key := range []string{"GOCACHE", "GOMODCACHE"} { // a cache the caller names is the one Go uses
			if value := os.Getenv(key); value != "" {
				env[key] = value
			}
		}
		if goBin, why := fetchGoBin(ws.Toolchain, env, now()+capFor(job, ws)); why == "" && goBin != "" {
			env["PATH"] = filepath.Dir(goBin) + string(os.PathListSeparator) + env["PATH"]
		}
		if why := goReady(ws, cwd, env, capFor(job, ws)); why != "" {
			return refuse(why)
		}
		if len(ws.Inputs) > 0 { // the producers' stored outputs, staged read-only once their jobs are over
			defer func() { _ = dropInputs(filepath.Join(cwd, ".gate-inputs")) }()
			if _, why := stageInputs(repo, sha, cfg, ws, cwd, rkey, func() float64 { return capFor(job, ws) }); why != "" {
				return refuse(why)
			}
		}
	}
	env["RUSTC_WRAPPER"] = "" // Stage 2 compiles: an empty wrapper bypasses a stale one in Cargo's config (RUSTDOC is not given: Cargo reads an empty one as a program)
	if ws.OnePass {           // every step of the workspace, the tests too: Cargo must find in each what the others built
		env["RUSTC_WORKSPACE_WRAPPER"], env["CLIPPY_ARGS"] = "clippy-driver", "-Dwarnings__CLIPPY_HACKERY__"
	}
	report, prepared, failed := []M{}, 0, false
	prepare := func() {
		steps, ok := setupRun(repo, sha, ws.Setup, cwd, setupMarks(rkey, repo, ws.setupOwner()),
			env.with("GATE_LANE", "setup"), jobDir, func() float64 { return capFor(job, ws) }, ws.setupOwner(), cfg.workspaceContext(ws))
		for _, step := range steps {
			if step["status"] == "changed" {
				job["changed"] = step["edited"]
			}
		}
		report, prepared, failed = append(steps, report[prepared:]...), len(steps), failed || !ok
		if !ok {
			noteUnfinished()
		}
	}
	// Before anything is compiled, files that changed since the checks are checked and built as they are now, in the same place in line.
	moved := func() M {
		if job["may_move"] == true && !held.compiled && folderProblem(repo, sha) != "" {
			return M{"status": "moved"}
		}
		return nil
	}
	anyRun := false
	for _, step := range steps {
		anyRun = anyRun || step.Run
	}
	if anyRun {
		if held == nil {
			holdFolder("build", repo, sha)
		}
		if why := held.enter(); why != "" {
			return refuse(why)
		}
		if !isDir(cwd) {
			return failNow(fmt.Sprintf("the workspace folder %q is not in the commit", ws.Dir))
		}
		if other := moved(); other != nil {
			return other
		}
		prepare()
	}
	env = env.with("GATE_LANE", "build", "GATE_KIND", ws.Kind, "CARGO_TERM_VERBOSE", "true")
	var lints, built, testing, tests, packed []planStep
	for _, step := range steps {
		switch step.Class {
		case "test":
			tests = append(tests, step)
		case "package":
			packed = append(packed, step)
		default:
			if isLint.MatchString(step.Cmd) {
				lints = append(lints, step)
			} else if compilesTests.MatchString(step.Cmd) {
				testing = append(testing, step)
			} else {
				built = append(built, step)
			}
		}
	}
	// it compiles Rust only where a step says so, whatever crates lie beside it; a tauri build compiles Rust too (26 December 2026)
	web := ws.Kind == "node" || ws.Kind == "go"
	rust := !web && usesCargo(repo, sha, steps) || web && slices.ContainsFunc(steps, func(s planStep) bool { return s.Class != "test" && namesRustA.MatchString(s.Cmd) })
	var other M
	linted := false
	compile := func(built []planStep, last bool) {
		settleReadsA(job, ws, repo, built) // before the lane is asked for: a stored step that must run after all takes it too (26 December 2026)
		compiles := false
		for _, step := range built {
			compiles = compiles || step.Run
		}
		if !compiles || failed || !rust {
			if last { // P185: the lane an earlier part took is given back before the tests, which compile nothing (26 December 2026)
				leaveLane()
			}
			report = append(report, runSteps(job, built, failed, cwd, env, jobDir, ws, sha, target)...)
			return
		}
		// One compile at a time on the machine (RR-03): the lane is held for the compile steps, and given back
		// before the tests, which compile nothing.
		// Until this run has compiled something, it is not at work in the folder while it waits, and looks again when its turn comes.
		lane, asked := laneLock(), time.Now()
		// A compile of tests that has let others go first for testsWaitAtMost (30 minutes, DESKTOP-RELEASE-DECISIONS.md) takes its run's place:
		// the limit is for one such compile, as lock.go measures it (P089, 26 December 2026).
		if lane.last = last; last {
			leaveLane()
			defer leaveLane()
		}
		if !held.compiled {
			held.leave()
		}
		why := takeLane(lane, job)
		if why == "" {
			why = held.enter()
			if ownLane = either(ownLane != nil, ownLane, lane); why != "" {
				leaveLane()
			} else if other = moved(); other != nil {
				return
			} else if (linted || time.Since(asked) > time.Second) && !setupIntact(repo, sha, ws.Setup, cwd, setupMarks(rkey, repo, ws.setupOwner()), ws.setupOwner(), cfg.workspaceContext(ws)) {
				prepare() // what it made was changed while this run waited, or by the part linted after it
			}
		}
		if why != "" {
			report = append(report, M{"name": "lane", "status": "fail", "reason": why})
			failed = true
			report = append(report, runSteps(job, built, true, cwd, env, jobDir, ws, sha, target)...)
			return
		}
		held.compiled = true
		if clearUnfinished(); !exists(compilingFile()) { // it stays while a unit could not be taken out
			if err := noteCompilingB(); err != nil { // refused: nothing compiles without the marker (attack 24, 2)
				report = append(report, M{"name": "compile", "status": "fail", "reason": "the compile marker could not be written: " + err.Error()})
				failed = true
				report = append(report, runSteps(job, built, true, cwd, env, jobDir, ws, sha, target)...)
				return
			}
			defer remove(compilingFile())
		}
		if why := claimMembers(rkey, folderKey(repo), packageMembers(repo, sha, ws)); why != "" {
			report = append(report, M{"name": "members", "status": "fail", "reason": "member-clash", "tail": why})
			failed = true
		}
		report = append(report, runSteps(job, built, failed, cwd, env, jobDir, ws, sha, target)...)
	}
	// Every part is linted before one is compiled, so one build names every lint and type error of the app (Adrian, 23 December 2026: of 50
	// failed builds 20 had one, and agents fixed them one build at a time).
	for i, steps := range [][]planStep{lints, built, testing} {
		compile(steps, i == 2)
		if other != nil {
			return other
		}
		failed = failed || slices.ContainsFunc(report, stopped)
		job["failed"], linted = failed, true
		pause()
		failed = failed || str(job, "after") != ""
	}
	if web {
		leaveLane() // it is built and tested in one go, and its tests compile nothing
	}
	rewrittenOutputs(target, built, report)
	// Tests run without the compile lane, so a test step that compiles is refused as it starts to. The standard (P6) reads only the command, and a
	// changed setting had 30 of 52 app test steps rebuild crates beside another build's compile (ViewRight, HeardRight, 22 December 2026).
	settleReadsA(job, ws, repo, tests) // before the environment and the lane are chosen from the Run flags: a stored test whose files a step of this job rebuilt runs too (26 December 2026)
	testEnv := env
	if !failed && slices.ContainsFunc(tests, func(step planStep) bool { return step.Run }) {
		self, _ := os.Executable()
		testEnv = env.with("GATE_ARRIVED", strconv.FormatInt(arrived.UnixNano(), 10), "GATE_LANE", "test", "RUSTC_WRAPPER", self, "GATE_TRIPWIRE", "test", "RUST_TEST_THREADS", either(env["RUST_TEST_THREADS"] != "", env["RUST_TEST_THREADS"], jobs))
	}
	report = append(report, runSteps(job, tests, failed, cwd, testEnv, jobDir, ws, sha, target)...)
	for _, entry := range report {
		failed = failed || stopped(entry)
	}
	if len(packed) > 0 {
		failed = failed || job["changed"] != nil // a package is of a commit
		compile(packed, false)
	}
	failed = slices.ContainsFunc(report, stopped)
	if after := str(job, "after"); after != "" && !failed {
		return M{"status": "not-run", "steps": report, "reason": "not built further: " + after + " failed first"}
	}
	return M{"status": either(failed, "fail", either(job["changed"] != nil, "changed", "pass")), "edited": job["changed"], "steps": report, "target": target,
		"steps_from": source, "toolchain": digestOf(cfg.workspaceContext(ws))}
}

// isLint is Class B's Rust lint, which compiles.
var isLint = regexp.MustCompile(`\bcargo\s+clippy\b`)

var (
	testsAnnounced = regexp.MustCompile(`(?m)running (\d+) tests?\s*$`)
	testsCounted   = regexp.MustCompile(`test result: \w+\. (\d+) passed; (\d+) failed; (\d+) ignored; (\d+) measured`)
	testProgram    = regexp.MustCompile(`(?m)^(?:\s*(?:Running|Doc-tests)|\$) .+$`)
)

// quitTests says which Rust test program announced its tests and gave no result for them: one that calls exit(0) halfway ends as a pass, and
// Cargo sees the exit code alone. Announcements and results are matched by number, for programs that print at the same time. Only a program's
// first announcement is its own: a test may start its program again, print through it and end it on purpose.
func quitTests(log string) string {
	counted := map[int]int{}
	for _, m := range testsCounted.FindAllStringSubmatch(log, -1) {
		total := 0
		for _, n := range m[1:] {
			v, _ := strconv.Atoi(n)
			total += v
		}
		counted[total]++
	}
	programs, announced := testProgram.FindAllStringIndex(log, -1), testsAnnounced.FindAllStringSubmatchIndex(log, -1)
	of := func(at int) int { // the program whose output this is in
		return sort.Search(len(programs), func(k int) bool { return programs[k][0] > at }) - 1
	}
	for i := len(announced) - 1; i >= 0; i-- { // the result that is missing is of the last one of that number
		program := of(announced[i][0])
		if i > 0 && program >= 0 && of(announced[i-1][0]) == program {
			continue
		}
		n, _ := strconv.Atoi(log[announced[i][2]:announced[i][3]])
		if counted[n]--; counted[n] < 0 {
			who := "a test program"
			if program >= 0 {
				who = strings.TrimPrefix(strings.TrimSpace(log[programs[program][0]:programs[program][1]]), "$ ")
			}
			return fmt.Sprintf("%s: %d tests were announced and no result came for them, so this is no pass: a test ended the program itself", who, n)
		}
	}
	return ""
}

// compilesTests is Class B's compile of Rust tests, doc tests included. It comes after everything an app needs.
var compilesTests = regexp.MustCompile(`\bcargo\s+test\b`)

var namesCargo = regexp.MustCompile(`\b(?:cargo|rustc)\b`)

// usesCargo is whether a workspace can compile Rust: "the lock is a cargo lock" (Adrian, 22 December 2026). Whatever else a repository
// builds takes no place in the line: the steps of Gate's own tests stood in it by the hundred, in front of the apps.
func usesCargo(repo, sha string, steps []planStep) bool {
	if slices.ContainsFunc(steps, func(s planStep) bool { return namesCargo.MatchString(s.Cmd) }) {
		return true
	}
	files, _, err := commitFiles(repo, sha)
	for name := range files {
		if path.Base(name) == "Cargo.toml" {
			return true
		}
	}
	return err != nil
}

// capFor is how long a step may still run: its workspace's cap, and never past its request's deadline (G16, RR-04).
// Hitting it ends the step and what it started, as the cap always has.
func capFor(job M, ws *Workspace) float64 {
	limit := float64(ws.TimeoutS)
	if d, ok := num(job, "deadline"); ok {
		if line, ok := num(job, "in_line"); ok { // tested beside the compiles of other parts: what those wait in line is not its time
			d += inLineS() - line
		}
		limit = min(limit, d-now())
	}
	return max(limit, 0)
}

// dropInputs removes the staged inputs, which are read-only, and never what a link among them leads to.
func dropInputs(root string) error {
	if err := filepath.WalkDir(root, func(at string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			return either(err != nil, err, fmt.Errorf("%s is a link or junction", at))
		}
		return os.Chmod(at, 0o755)
	}); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.RemoveAll(root)
}

// Stage verified, passed SHA-256 inputs read-only with the rightkit.gate-inputs/1 manifest. Refuse committed staging paths, links and junctions.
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
			return nil, "inputs: " + at + " is a link or junction: inputs are staged only in a real folder"
		}
	}
	if tracked, _ := gitRun(repo, nil, "", "ls-tree", "--name-only", sha, "--", path.Join(ws.Dir, ".gate-inputs")); strings.TrimSpace(tracked) != "" {
		return nil, "inputs: the commit has a .gate-inputs of its own in " + ws.Dir + ", the gate's folder for inputs"
	} else if info, err := os.Lstat(root); err == nil && (!info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0) {
		return nil, "inputs: " + root + " is a link, junction or file, not the gate's folder"
	}
	if err := dropInputs(root); err != nil {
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

// stopped says a step failed, or never started because the request's time was over: neither run is a pass.
func stopped(entry M) bool { return entry["status"] == "fail" || entry["reason"] == "over-deadline" }

func runSteps(job M, steps []planStep, failed bool, cwd string, env Env, jobDir string,
	ws *Workspace, sha, target string) []M {
	report, repo := []M{}, str(job, "repo")
	tree, _ := treeOf(repo, sha)
	for n, step := range steps {
		entry := M{"name": step.Name, "cmd": step.Cmd, "key": step.Key}
		if len(step.Outputs) > 0 {
			entry["artifacts"] = p("artifacts", step.Key)
		}
		switch {
		case failed:
			entry["status"] = "not-run"
		case !step.Run: // named with the job that passed it, for admission to follow (SSOT D10); the planner has checked its read files (26 December 2026)
			entry["status"], entry["passed_in"] = "cached", str(readJSON(cachePath(step.Key)), "job")
		default:
			logPath := filepath.Join(jobDir, fmt.Sprintf("%02d-%s.log", n+1, strings.ReplaceAll(step.Name, ":", "-")))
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
			if !removeRecord(cachePath(step.Key)) { // P041: a stored answer that stays must not be read as this run's pass
				entry["status"], entry["tail"] = "fail", "the stored answer of this step could not be removed, so the step is not run"
				report = append(report, entry)
				failed = true
				continue
			}
			eprint(fmt.Sprintf("%s %s runs, log %s", ws.ID, step.Name, logPath)) // a test that had failed long ago could not be seen (Legion, 22 December 2026)
			if capFor(job, ws) < 1 {
				entry["status"], entry["reason"], entry["tail"] = "not-run", "over-deadline", "the request's time (G16) ran out before this step started"
				report = append(report, entry)
				failed = true
				continue
			}
			if step.Class == "package" || step.Class == "build" && len(step.Outputs) > 0 { // an earlier archive must not stand in for one this step fails to write
				if err := clearOutputs(target, step.Outputs); err != nil {
					entry["status"], entry["reason"], failed = "fail", err.Error(), true
					report = append(report, entry)
					continue
				}
			}
			cargo := ws.Kind != "go" && ws.Kind != "node"
			runCmd, built, keep := step.Cmd, cargoTest{}, false
			if cargo && step.Class != "test" {
				runCmd, built, keep = noRunCommand(step.Cmd)
			}
			started := stepStartA(target) // the file system's time of this step's start, against which its changed files are judged (26 December 2026)
			var code int
			var seconds float64
			var timedOut, handled, killed bool
			if cargo && step.Class == "test" {
				code, seconds, timedOut, handled = runTestExes(step.Cmd, cwd, target, env, logPath, capFor(job, ws))
			} else if lint, _ := job["lint_with"].(*jointLint); lint != nil && isLint.MatchString(step.Cmd) {
				code, seconds, timedOut, handled = lint.run(step.Cmd, cwd, env, logPath, capFor(job, ws))
			}
			if !handled {
				code, seconds, timedOut, killed = runLoggedEnded(runCmd, false, cwd, env, logPath, capFor(job, ws))
			}
			entry["seconds"] = round3(seconds)
			entry["log"], entry["crates"] = logPath, crateCount(logPath)
			problem := ""
			code = refusedExit(code, logPath) // P120: red whatever the shell returned (26 December 2026)
			ok := code == 0
			// A file that changed under the build, whoever changed it, does not end it: what it makes can be used. It is of no one set of files, so
			// this step and the ones after it store no pass. The file is left as it is: it may be somebody's work.
			if edited, err := folderDiffers(repo, tree); err != nil { // fail closed: what cannot be verified is not a pass
				ok, problem = false, "the gate could not compare the folder with the files of this run after this step, so no pass was stored: "+err.Error()
			} else if len(edited) > 0 {
				job["changed"] = edited
			}
			mixed := job["changed"] != nil
			if ok && compilesTests.MatchString(step.Cmd) {
				problem = quitTests(readText(logPath))
				ok = problem == ""
			}
			var reasoned []string // P165: ignored tests that give a reason, named in the step's entry (26 December 2026)
			if ok && cargo && step.Class == "test" {
				problem, reasoned = testsRan(readText(logPath))
				ok = problem == ""
			}
			if len(reasoned) > 0 {
				entry["ignored"] = reasoned
			}
			if ok && keep {
				problem = keepTestExes(built, target, cwd, logPath, env, func() float64 { return capFor(job, ws) })
				ok = problem == ""
			}
			if ok && !mixed {
				problem = copyOutputs(target, step)
				ok = problem == ""
			}
			if ok && !mixed && step.Class != "test" {
				last := readJSON(filepath.Join(target, ".gate-last-built.json"))
				if last == nil {
					last = M{}
				}
				last[step.Name] = step.Key
				if err := writeJSON(filepath.Join(target, ".gate-last-built.json"), last); err != nil {
					ok, problem = false, "could not persist target pass: "+err.Error()
				}
			}
			// A file this step changed while it ran, after the program that names it was linked, was changed under its hands, as a changed folder is:
			// its pass is not kept (26 December 2026).
			if ok && !mixed && listsReadsA(ws, step.Cmd) {
				if newer, err := changedDuringA(repo, sha, target, started); err != nil {
					ok, problem = false, "the files this step changed could not be compared: "+err.Error()
				} else if len(newer) > 0 {
					job["changed"], mixed = newer, true
				}
			}
			// A cargo step's pass keeps the files its units read inside the repository and the commit does not hold (26 December 2026).
			var reads []M
			var readsUnits string
			if ok && !mixed && listsReadsA(ws, step.Cmd) {
				var readsErr error
				if reads, readsUnits, readsErr = readsOfA(repo, sha, target); readsErr != nil {
					ok, problem = false, "the files this step read could not be listed: "+readsErr.Error()
				}
			}
			if ok && mixed {
				entry["status"], entry["reason"], entry["edited"] = "changed", "files-changed", job["changed"]
			} else if ok {
				cachePut(step.Key, step.Class, stepIdent(str(job, "repo_key"), ws.ID, step.Name), sha, str(job, "id"), seconds,
					keyedCmd(step.Cmd, ws.OnePass), step.Inputs, step.Extra)
				entry["status"] = "pass"
				// Without its list a pass is not kept: the step then runs once more. No dep-info file at all is "none": no list is kept (26 December 2026).
				if keepsListA(ws, step.Cmd, readsUnits) { // a script with no dep-info keeps an empty list, so its pass stands (26 December 2026)
					if reads == nil {
						reads = []M{}
					}
					if err := cacheReadsPut(step.Key, reads, readsUnits); err != nil {
						removeRecord(cachePath(step.Key))
						failed = true
						entry["status"], entry["tail"] = "fail", "the files this step read could not be recorded, so its pass is not kept: "+err.Error()
					}
				}
			} else {
				failed = true
				noteUnfinished()
				entry["status"] = "fail"
				entry["exit"] = code
				entry["timed_out"] = timedOut
				if problem == "" && killed { // ended from outside by a signal, not by its code: the wait status says so (P188, 26 December 2026)
					entry["reason"] = "killed"
				}
				entry["tail"] = either(problem != "", problem, logTail(logPath)) + changedNote(job, "\nfiles changed while this ran, which may be why: ")
			}
		}
		if s := stored(step); s != nil && (entry["status"] == "pass" || entry["status"] == "cached") {
			entry["sha256"] = s["sha256"] // what is kept in its artifacts folder, as recorded (E2)
		}
		report = append(report, entry)
	}
	return report
}

// changedNote names the files that changed under a job, after what is given, or is "".
func changedNote(job M, before string) string {
	files, _ := job["changed"].([]string)
	return either(len(files) > 0, before+someOf(files), "")
}

// Match pkg-config only inside Cargo build-script stderr. A compiler diagnostic can quote the same text.
var missingSystemLibrary = regexp.MustCompile("(?m)^[ \\t]+The system library `[^`\\r\\n]+` required by crate `[^`\\r\\n]+` was not found\\.\\r?$")

// macOS or an antivirus refused the compiler a file of the machine's build folder: macOS did so to three files in one second, and the next build wrote them.
var refusedWrite = regexp.MustCompile(`could not write output to [^\r\n]+: (?:Operation not permitted|Permission denied|Access is denied)`)

// The tripwire's refusals (tripwire.go): a step that compiled is red whatever its shell returned, `rustc x || true` included.
var refusedCompile = regexp.MustCompile(`gate: (?:Rust is compiled only by|a test step compiles no Rust|preflight compiles no Rust)`)

// refusedExit is a step's exit code, made red when its log holds a compile Gate refused: every step kind calls it (P120, 26 December 2026).
func refusedExit(code int, logPath string) int {
	if code == 0 && refusedCompile.MatchString(readText(logPath)) {
		return 1
	}
	return code
}

// unreachable is a setup step that could not fetch. Any other command of a setup that fails is a fault of the code it prepares: each was
// called the machine's, and the owner of the code was told nothing was wrong with it (23 December 2026).
var unreachable = regexp.MustCompile(`ENOTFOUND|ETIMEDOUT|ECONNRE|EAI_AGAIN|ERR_PNPM_META_FETCH_FAIL|[Cc]ould not resolve host`)

// Map terminal results to Legion's pass, code-failure, refused, cancelled and infrastructure outcomes.
func outcomeOf(result M) string {
	switch str(result, "status") {
	case "pass", "refused", "cancelled", "changed", "not-run":
		return str(result, "status")
	case "fail":
		for _, step := range objs(result["steps"]) {
			if str(step, "status") == "fail" {
				if strings.HasPrefix(str(step, "reason"), "lock-fault") || str(step, "reason") == "killed" {
					return "infrastructure"
				}
				code, _ := num(step, "exit")
				tail := strings.ReplaceAll(str(step, "tail"), "\r\n", "\n")
				_, failure, _ := strings.Cut("\n"+tail, "\nerror: failed to run custom build command for `")
				_, stderr, _ := strings.Cut(failure, "\n  --- stderr\n")
				missing := code == 101 && step["timed_out"] != true && (missingSystemLibrary.MatchString(stderr) || refusedWrite.MatchString(tail))
				setup := strings.HasPrefix(str(step, "name"), "setup:") && (step["cmd"] == nil || step["reason"] != nil || step["timed_out"] == true || unreachable.MatchString(tail))
				if setup || missing || toolMissing(int(code), tail) || int(code) == machineFaultB {
					return "infrastructure"
				}
				return "code-failure"
			}
		}
	}
	if strings.HasPrefix(str(result, "reason"), "over-deadline") ||
		slices.ContainsFunc(objs(result["steps"]), func(step M) bool { return str(step, "reason") == "over-deadline" }) {
		return "over-limit" // the request's own time ran out: neither its code nor the machine failed (HeardRight on the Dell, 23 December 2026)
	}
	return "infrastructure"
}
