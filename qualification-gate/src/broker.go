// Broker execution, workspace ownership, durable runner lifecycle and shared jobserver.
package main

import (
	"cmp"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	if err = cmp.Or(err, out.Close()); err == nil {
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
		switch {
		case info.IsDir():
			return os.MkdirAll(target, 0o755)
		case info.Mode()&os.ModeSymlink != 0: // a link stays a link, to the same place
			link, err := os.Readlink(path)
			if err == nil {
				err = os.Symlink(link, target)
			}
			return err
		case !info.Mode().IsRegular():
			return fmt.Errorf("unsupported output %s (%s)", rel, info.Mode())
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

// After a stopped or failed step, Cargo may have left unrecorded units.
func unfinishedFile() string { return sharedPath("cargo-unfinished") }

func noteUnfinished() { _ = writeBytes(unfinishedFile(), nil) }

// A leftover marker under the compile lease means its owner died before cleanup.
func compilingFile() string { return sharedPath("cargo-compiling") }

// After interruption, drop stale units under the compile lease so Cargo rebuilds dependents before testing.
func clearUnfinished() string {
	if !exists(unfinishedFile()) && !exists(compilingFile()) {
		return "skipped"
	}
	// Keep the compile lease until every reader and removal has completed.
	// A failed inspection is not evidence of a clean target.
	units, err := filepath.Glob(filepath.Join(buildDir(), "*", "build", "*", "*", "fingerprint"))
	more, err2 := filepath.Glob(filepath.Join(buildDir(), "*", "*", "build", "*", "*", "fingerprint"))
	if err != nil || err2 != nil {
		return "removal_failed"
	}
	dirs := append(units, more...)
	var left atomic.Bool
	var workers sync.WaitGroup
	todo := make(chan string, 32)
	for range min(len(dirs), max(1, min(6, budgetNow()))) {
		workers.Go(func() {
			for dir := range todo {
				if err := sweepFingerprint(dir); err != nil && !os.IsNotExist(err) {
					left.Store(true)
					logLine("broker", "could not inspect or remove unfinished unit "+dir+": "+err.Error())
				}
			}
		})
	}
	for _, dir := range dirs {
		todo <- dir
	}
	close(todo)
	workers.Wait()
	if left.Load() {
		return "removal_failed"
	}
	remove(unfinishedFile())
	remove(compilingFile())
	return "swept"
}

func sweepFingerprint(records string) error {
	entries, err := os.ReadDir(records)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || strings.HasPrefix(name, "dep-") || strings.HasPrefix(name, "output-") || strings.HasSuffix(name, ".json") || name == "invoked.timestamp" {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if info.Size() == 0 {
			return os.RemoveAll(filepath.Dir(records))
		}
	}
	return nil
}

// Use shared Go caches, limit parallelism and require the installed toolchain (owner, 12 December).
func goEnv(jobs string) []string {
	return []string{"GOCACHE", p("go-build"), "GOMODCACHE", p("go-mod"), "GOFLAGS", "-p=" + jobs + " -parallel=" + jobs, "GOTOOLCHAIN", "local"}
}

// Check the exact Go toolchain before direct QA or an executable build, within the request deadline.
func goReady(ws *Workspace, cwd string, env Env, left float64) string {
	if left <= 0 {
		return "workspace " + ws.ID + ": the request's deadline has passed"
	}
	deadline := now() + left
	goBin, why := fetchGoBin(ws.Toolchain, env, deadline)
	if why != "" {
		return fmt.Sprintf("workspace %s: %s", ws.ID, why)
	}
	env["PATH"] = filepath.Dir(goBin) + string(os.PathListSeparator) + env["PATH"]
	if code, out, ok := goProbe(goBin, cwd, env, deadline, "env", "GOVERSION"); !ok {
		return "workspace " + ws.ID + ": " + either(code == -1, "the request's deadline has passed", goSilent)
	} else if code != 0 || strings.TrimSpace(out) != ws.Toolchain {
		return fmt.Sprintf("workspace %s pins Go %s; this machine's go is %q", ws.ID, ws.Toolchain, strings.TrimSpace(out))
	}
	return ""
}

// One compile lane per account across all Gate homes (RR-03, E3).
func laneLock() *OsLock {
	return &OsLock{path: sharedPath("compile-lane.lock")}
}

// Repository waits can stop only before admission. Job & toolchain waits also check on admission.
func takeJobLock(lock *OsLock, job M, what string, poll time.Duration, repoWait ...bool) string {
	repo := len(repoWait) != 0 && repoWait[0] // repository waits stop only until admitted
	try, leave := lock.inTurn(what)
	defer leave()
	for {
		held := try()
		if either(repo, !held, endOnStop) && stopping.Load() {
			lock.release()
			return either(repo, "cancelled while it waited for ", "cancelled by name while it waited for ") + what
		}
		if d, ok := num(job, "deadline"); ok && now() >= d {
			lock.release()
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
	for _, slot := range []**OsLock{&ownLane, &testTurn} {
		if lock := *slot; lock != nil {
			lock.release()
			*slot = nil
		}
	}
}

// Rejoin behind waiting apps for each part. Only one test compiler may wait or hold the lane.
var testTurn *OsLock

// testsWaitAtMost is how long one such compile lets others go first. Then it takes its run's own place, and the next one starts at the back again.
var testsWaitAtMost = 30 * time.Minute

// Account for earlier test compilers only after admission. Other locks keep normal aging.
func takeTestTurn(lane *OsLock, came time.Time) string {
	turn := &OsLock{path: sharedPath("compile-tests.lock"), floor: came.UnixNano()}
	done := history.wait("test_lane", turn)
	why := takeJobLock(turn, M{}, "the compile of another build's tests", 50*time.Millisecond)
	done(why)
	if why != "" {
		return why
	}
	testTurn = turn
	lane.floor = afterWaitingApps(lane.path+".queue", time.Now().UnixNano())
	lane.yielded = time.Since(came)
	return ""
}

// Time in line is not the request's: its deadline (G16) moves on by the wait, or a build failed because another ran first.
func takeLane(lane *OsLock, job M) string {
	if ownLane != nil {
		return ""
	}
	came, why := time.Now(), ""
	lineClock.Lock()
	lineClock.start = came
	inLineSince.Store(came.UnixNano())
	lineClock.Unlock()
	if lane.last {
		why = takeTestTurn(lane, came)
	}
	if why == "" {
		done := history.wait("compile", lane)
		why = takeJobLock(lane, M{}, "the machine's compile lane", 50*time.Millisecond)
		done(why)
	}
	lineClock.Lock()
	waited := time.Since(came)
	inLine.Add(waited.Nanoseconds())
	inLineSince.Store(0)
	lineClock.start = time.Time{}
	lineClock.Unlock()
	reapStart := time.Now()
	liveRuns("asked") // the build in front may have been killed while this one waited: its compiler is ended first
	if d, ok := num(job, "deadline"); ok {
		job["deadline"] = d + waited.Seconds() // reaping is work, not time in line
	}
	history.preparation(job, "reap_asked", reapStart, either(why == "", "acquired", "not_acquired"))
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
		info, err := os.Stat(src)
		if err != nil || !(info.IsDir() || info.Mode().IsRegular()) {
			return "declared output is missing: " + rel
		}
		if err := either(info.IsDir(), copyTree, copyFile)(src, dest); err != nil {
			return fmt.Sprintf("could not store output %s: %v", rel, err)
		}
	}
	sums, err := fileEvidence(replacement, step.Outputs)
	if err != nil {
		return "could not read declared outputs"
	}
	// Cache copies follow the local umask; authoritative live modes must come from the producer.
	live := M{}
	for rel := range sums {
		value := str(sums, rel)
		info, err := os.Lstat(filepath.Join(target, filepath.FromSlash(rel)))
		if err != nil {
			return err.Error()
		}
		if info.IsDir() != (value == artifactDirectory) {
			return "declared output changed file type while copied: " + rel
		}
		if info.Mode().IsRegular() {
			digest, _, _ := strings.Cut(value, ":")
			value = digest + ":" + info.Mode().String()
		}
		live[rel] = value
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
	if err = writeJSON(sumsFile(step.Key), M{"stored": sums, "live": live}); err != nil {
		if rerr := os.RemoveAll(destRoot); rerr != nil {
			clean = !hadPrevious
			return fmt.Sprintf("%v; could not remove uncommitted outputs: %v", err, rerr)
		}
		return restore(err)
	}
	return ""
}

// checkSteps is what `gate check` runs of a workspace: its Clippy steps. A one-pass workspace names none, for Clippy is
// its compiler there, so each of its test steps gives one with the same selection. One that gives none is refused:
// a check that ran nothing is no pass.
func checkSteps(steps []planStep, onePass, noCache bool) ([]planStep, string) {
	var only []planStep
	seen, compiles := map[string]bool{}, false
	for _, step := range steps {
		compiles = compiles || step.Class != "package" && namesCargo.MatchString(step.Cmd)
		if isLint.MatchString(step.Cmd) {
			if noCache {
				step.Run, step.Hit = true, false
				step.cacheReason = "cache_disabled"
			}
			only = append(only, step)
			continue
		}
		c, ok := parseCargoTest(step.Cmd)
		if !onePass || !ok {
			continue
		}
		words := append(slices.Clone(c.lead), "cargo clippy")
		words = append(words, c.sel...)
		if !slices.Contains(c.sel, "--release") && !slices.Contains(c.sel, "--profile") {
			words = append(words, "--release")
		}
		cmd := strings.Join(words, " ") + " --no-deps --locked -- -D warnings"
		if !seen[cmd] {
			seen[cmd] = true
			name := fmt.Sprintf("b:%d", len(seen))
			only = append(only, planStep{Name: name, Class: "b", Cmd: cmd, Key: step.Key + "-check", cacheReason: "check_only", Inputs: step.Inputs, Extra: step.Extra, Run: true})
		}
	}
	if onePass && compiles && len(only) == 0 {
		return nil, "this one-pass workspace names no `cargo test` step Gate can read, so `gate check` has nothing to lint it with: use `gate build`"
	}
	return only, ""
}

// Run a workspace job. At lint & compile boundaries, job["after"] selects the next part.
func execute(job M, jobDir string, pause func()) M {
	repo, sha := str(job, "repo"), str(job, "commit")
	wsID, to := str(job, "workspace"), str(job, "to")
	checkOnly := job["check_only"] == true
	if repo == "" || sha == "" || wsID == "" || to == "" || !checkOnly && stageIndex(to) < 1 {
		return refuse("the job file is incomplete")
	}
	jobTree, treeErr := treeOf(repo, sha)
	if !isDir(repo) || treeErr != nil {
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
		_, bad := err.(*ConfigError)
		return refuse(either(bad, "bad step list: ", "") + err.Error())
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
	if err := cfg.admitWorkspaceTests(ws, to, checkOnly); err != nil {
		return refuse(err.Error())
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
	if job["class_a_ok"] != true && !classAPassed(repo, sha, cfg, asked, false) {
		return refuse("class-a-not-passed: Class A has no stored pass for " +
			"every check of this workspace at this commit")
	}
	failNow := func(reason string) M { return M{"status": "fail", "steps": []M{}, "reason": reason} }
	rkey, err := repoKey(repo)
	if err != nil {
		return failNow("could not name the repository: " + err.Error())
	}
	// Workspace outputs are private. Cargo intermediates are shared across Gate homes (RR-02).
	target := outputsDir(rkey, wsID)
	if err := os.MkdirAll(target, 0o755); err != nil {
		return failNow("could not create the workspace output folder: " + err.Error())
	}
	cwd := filepath.Join(repo, filepath.FromSlash(ws.Dir))
	steps, err := workspacePlan(repo, sha, cfg, ws, to, true)
	if err != nil {
		return failNow("could not read the workspace's inputs: " + err.Error())
	}
	width, _ := job["workers"].(int)
	jobs := strconv.Itoa(cmp.Or(width, budgetNow()))
	env := stepEnv(cfg.Env).with(
		"CARGO_TARGET_DIR", target, "CARGO_BUILD_BUILD_DIR", buildDir(), "CARGO_BUILD_JOBS", jobs, "GATE_JOBS", jobs,
		"GATE_COMMIT", sha, "GATE_WORKSPACE", wsID, "GATE_TARGET_DIR", target, "GATE_BUILD_DIR", buildDir(),
		"GATE_HOME", home(), "CARGO_TERM_COLOR", "never").with(goEnv(jobs)...)
	if width > 0 {
		// Split one machine budget among active workspaces, including their Vitest processes.
		env["GOMAXPROCS"] = jobs
		if ws.Kind == "node" {
			env["VITEST_MAX_WORKERS"] = jobs
		}
	}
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
		if why := goReady(ws, cwd, env, capFor(job, ws)); why != "" {
			return refuse(why)
		}
		if len(ws.Inputs) > 0 && len(steps) > 0 { // use only the producer generation admitted in the plan
			owned, why := stageInputs(repo, sha, cfg, ws, cwd, steps[0].Extra.Staged, func() float64 { return capFor(job, ws) })
			if owned {
				defer func() { _ = dropInputs(filepath.Join(cwd, ".gate-inputs")) }()
			}
			if why != "" {
				return refuse(why)
			}
		}
	}
	env["RUSTC_WRAPPER"] = ""     // Stage 2 compiles: an empty wrapper bypasses a stale one in Cargo's config (RUSTDOC is not given: Cargo reads an empty one as a program)
	if ws.OnePass && !checkOnly { // every step of the workspace, the tests too: Cargo must find in each what the others built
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
	moved := func() bool {
		return job["may_move"] == true && !held.compiled && folderProblem(repo, sha) != ""
	}
	if checkOnly {
		only, why := checkSteps(steps, ws.OnePass, job["no_cache"] == true)
		if why != "" {
			return refuse(why)
		}
		steps = only
	}
	if slices.ContainsFunc(steps, func(step planStep) bool { return step.Run }) {
		if held == nil {
			holdFolder("build", repo, sha)
		}
		if why := held.enter(); why != "" {
			return refuse(why)
		}
		if !isDir(cwd) {
			return failNow(fmt.Sprintf("the workspace folder %q is not in the commit", ws.Dir))
		}
		if moved() {
			return M{"status": "moved"}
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
	web := ws.Kind == "node" || ws.Kind == "go" // it compiles Rust only where a step says so, whatever crates lie beside it
	rust := !web && usesCargo(repo, sha, steps) || web && slices.ContainsFunc(steps, func(s planStep) bool { return s.Class != "test" && namesCargo.MatchString(s.Cmd) })
	linted := false
	compile := func(built []planStep, last bool) bool {
		if failed || !rust || !slices.ContainsFunc(built, func(step planStep) bool { return step.Run }) {
			report = append(report, runSteps(job, built, failed, cwd, env, jobDir, ws, sha, target)...)
			return false
		}
		// Serialize compilation across homes. Release the lane before running tests.
		lane, asked := laneLock(), time.Now()
		// A build that has waited half an hour, Adrian's limit for the line, goes behind nobody new any more: its tests are compiled too.
		// Nested test builds running under GATE_ARRIVED keep their parent run's queue place throughout (L317).
		if lane.last = last && !inheritedArrival(); lane.last {
			leaveLane()
			defer leaveLane()
		}
		if !held.compiled {
			held.leave()
		}
		if ownLane == nil {
			start := time.Now()
			ready := warmMembers(repo, sha, jobTree, str(job, "verified_tree"), ws)
			history.preparation(job, "members_before_lane", start, either(ready, "ready", "deferred"))
		}
		why := takeLane(lane, job)
		if why == "" {
			start := time.Now()
			why = held.enter()
			history.preparation(job, "folder_enter", start, either(why == "", "complete", "failed"))
			if ownLane = either(ownLane != nil, ownLane, lane); why != "" {
				leaveLane()
			} else {
				start = time.Now()
				checked := job["may_move"] == true && !held.compiled
				changed := moved()
				recheck := linted || time.Since(asked) > time.Second
				history.preparation(job, "movement", start, either(checked, either(changed, "moved", "stable"), "skipped"))
				if changed {
					return true
				}
				if recheck {
					start = time.Now()
					intact := setupIntact(ws.Setup, built[0].Extra.Setup, cwd, setupMarks(rkey, repo, ws.setupOwner()))
					history.preparation(job, "setup_check", start, either(intact, "intact", "changed"))
					if !intact {
						start = time.Now()
						prepare()
						history.preparation(job, "setup_repair", start, either(failed, "failed", "complete"))
					}
				}
			}
		}
		if why != "" {
			report = append(report, M{"name": "lane", "status": "fail", "reason": why})
			failed = true
			report = append(report, runSteps(job, built, true, cwd, env, jobDir, ws, sha, target)...)
			return false
		}
		held.compiled = true
		start := time.Now()
		sweep := clearUnfinished()
		history.preparation(job, "unfinished_cleanup", start, sweep)
		if !exists(compilingFile()) { // it stays while a unit could not be taken out
			_ = writeBytes(compilingFile(), nil)
			defer remove(compilingFile())
		}
		start = time.Now()
		folder := folderKey(repo)
		members := packageMembers(repo, sha, ws)
		history.preparation(job, "member_lookup", start, "returned")
		start = time.Now()
		why = claimMembers(rkey, folder, members)
		history.preparation(job, "member_claim", start, either(why == "", "complete", "failed"))
		if why != "" {
			report = append(report, M{"name": "members", "status": "fail", "reason": "member-clash", "tail": why})
			failed = true
		}
		report = append(report, runSteps(job, built, failed, cwd, env, jobDir, ws, sha, target)...)
		return false
	}
	// Report lint & type errors across all requested workspaces before compiling any app.
	for i, steps := range [][]planStep{lints, built, testing} {
		if i == 2 {
			env["CARGO_TARGET_DIR"] = testsTargetDir(target, built, testing)
		}
		if checkOnly && i > 0 {
			break
		}
		if compile(steps, i == 2) {
			return M{"status": "moved"}
		}
		env["CARGO_TARGET_DIR"] = target
		failed = failed || slices.ContainsFunc(report, stopped)
		job["failed"], linted = failed, true
		pause()
		failed = failed || str(job, "after") != ""
	}
	if checkOnly {
		if web && rust {
			leaveLane()
		}
		failed = slices.ContainsFunc(report, stopped)
		if after := str(job, "after"); after != "" && !failed {
			return M{"status": "not-run", "steps": report, "reason": "not checked further: " + after + " failed first"}
		}
		return M{"status": either(failed, "fail", either(job["changed"] != nil, "changed", "pass")), "edited": job["changed"], "steps": report, "target": target,
			"steps_from": source, "toolchain": digestOf(cfg.workspaceContext(ws))}
	}
	if web && rust {
		leaveLane() // it is built and tested in one go, and its tests compile nothing
	}
	compiled := slices.Concat(lints, built, testing)
	if len(tests)+len(packed) > 0 && !failed {
		proof := buildOutputProof(steps)
		for _, downstream := range [][]planStep{tests, packed} {
			for i := range downstream {
				if step := &downstream[i]; step.Extra.BuildProof != proof {
					step.Extra.BuildProof, step.Run, step.Hit = proof, true, false
					step.cacheReason = "build_proof_changed"
					step.Key = cacheKey(step.Class, ws.ID, keyedCmd(step.Cmd, ws.OnePass), step.Inputs, step.Extra)
				}
			}
		}
	}
	rewrittenOutputs(target, compiled, report, 0, !failed && slices.ContainsFunc(tests, func(step planStep) bool { return step.Run }))
	failed = failed || slices.ContainsFunc(report, stopped)
	// Tests run without the compile lane, so a test step that compiles is refused as it starts to. The standard (P6) reads only the command, and a
	// changed setting had 30 of 52 app test steps rebuild crates beside another build's compile (ViewRight, HeardRight, 22 December 2026).
	testEnv, retained := env, map[string]bool{}
	if !failed && slices.ContainsFunc(tests, func(step planStep) bool { return step.Run }) {
		for _, step := range testing {
			if _, c, keep := noRunCommand(step.Cmd); keep {
				retained[c.key()], retained[c.docKey()] = true, true
			}
		}
		self, _ := os.Executable()
		testEnv = env.with("GATE_ARRIVED", strconv.FormatInt(arrived.UnixNano(), 10), "GATE_LANE", "test", "RUSTC_WRAPPER", self, "RUSTDOC", self, "GATE_TRIPWIRE", "test", "RUST_TEST_THREADS", either(env["RUST_TEST_THREADS"] != "", env["RUST_TEST_THREADS"], jobs))
	}
	report = append(report, runSteps(job, tests, failed, cwd, testEnv, jobDir, ws, sha, target, retained)...)
	tested := slices.Concat(compiled, tests)
	rewrittenOutputs(target, tested, report, len(compiled), !failed && job["changed"] == nil && slices.ContainsFunc(packed, func(step planStep) bool { return step.Run }))
	failed = failed || slices.ContainsFunc(report, stopped)
	if len(packed) > 0 {
		failed = failed || job["changed"] != nil // a package is of a commit
		if compile(packed, false) {
			return M{"status": "moved"}
		}
		rewritten := rewrittenOutputs(target, slices.Concat(tested, packed), report, len(tested))
		for _, row := range report {
			name := str(row, "name")
			if !strings.HasPrefix(name, "package:") || row["status"] != "pass" {
				continue // cached or unstarted packages have no new verdict
			}
			if rewritten {
				row["status"], row["reason"] = "fail", "unsealed-package"
			} else {
				seconds, _ := num(row, "seconds")
				cachePut(str(row, "key"), "package", stepIdent(rkey, ws.ID, name), sha, str(job, "id"), seconds, str(job, "dirty_anchor"))
			}
		}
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
	// Only a result printed after an announcement can complete it. A nested
	// program may print extra results before the next retained program starts.
	counted := map[int][]int{}
	for _, m := range testsCounted.FindAllStringSubmatchIndex(log, -1) {
		total := 0
		for i := 2; i < len(m); i += 2 {
			v, _ := strconv.Atoi(log[m[i]:m[i+1]])
			total += v
		}
		counted[total] = append(counted[total], m[0])
	}
	programs, announced := testProgram.FindAllStringIndex(log, -1), testsAnnounced.FindAllStringSubmatchIndex(log, -1)
	of := func(at int) int {
		return sort.Search(len(programs), func(k int) bool { return programs[k][0] > at }) - 1
	}
	for i := len(announced) - 1; i >= 0; i-- {
		program := of(announced[i][0])
		if i > 0 && program >= 0 && of(announced[i-1][0]) == program {
			continue // a test may start its own program again
		}
		n, _ := strconv.Atoi(log[announced[i][2]:announced[i][3]])
		results := counted[n]
		if len(results) > 0 && results[len(results)-1] > announced[i][0] {
			counted[n] = results[:len(results)-1]
			continue
		}
		who := "a test program"
		if program >= 0 {
			who = strings.TrimPrefix(strings.TrimSpace(log[programs[program][0]:programs[program][1]]), "$ ")
		}
		return fmt.Sprintf("%s: %d tests were announced and no result came for them, so this is no pass: a test ended the program itself", who, n)
	}
	return ""
}

// compilesTests is Class B's compile of Rust tests, doc tests included. It comes after everything an app needs.
// testsTargetDir is where the test compile links. Cargo links the binaries again there, with the dev-dependencies,
// so beside a product stored from release/ or debug/ it takes a folder of its own and leaves that one as it was.
func testsTargetDir(target string, built, testing []planStep) string {
	if slices.ContainsFunc(testing, func(step planStep) bool { return len(step.Outputs) > 0 }) {
		return target
	}
	for _, step := range built {
		for _, out := range step.Outputs {
			if strings.HasPrefix(out, "release/") || strings.HasPrefix(out, "debug/") {
				return filepath.Join(target, ".tests")
			}
		}
	}
	return target
}

// Guarded Go tests can read the built product but have no need to write
// shared Cargo intermediates. Unknown shell/tool paths retain recovery.
var goTestWork = regexp.MustCompile(`(?:^|[[:space:]&;])go(?:\.exe)?[[:space:]]+(?:test|vet)(?:[[:space:]]|$)`)

func privateTestBuild(env Env, cmd, jobDir string) (Env, string) {
	if env["GATE_LANE"] != "test" || env["GATE_TRIPWIRE"] != "test" || env["RUSTC_WRAPPER"] == "" || env["RUSTDOC"] != env["RUSTC_WRAPPER"] || !goTestWork.MatchString(cmd) || namesCargo.MatchString(strings.ToLower(cmd)) || strings.Contains(strings.ToUpper(cmd), "CARGO_BUILD_BUILD_DIR") {
		return env, ""
	}
	dir, err := os.MkdirTemp(jobDir, "test-cargo-")
	if err != nil {
		return env, ""
	}
	return env.with("CARGO_BUILD_BUILD_DIR", dir), dir
}

var compilesTests = regexp.MustCompile(`\bcargo\s+test\b`)

var namesCargo = regexp.MustCompile(`\b(?:cargo|rustc)\b`)

// Take a Rust slot for Cargo work or a manifest in the tree. Keep non-Rust test fixtures out of line.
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

// Bound each step by its workspace cap & request deadline (G16, RR-04).
func capFor(job M, ws *Workspace) float64 {
	limit, _, _ := stepBudget(job, ws)
	return limit
}

func stepBudget(job M, ws *Workspace) (float64, float64, string) {
	limit := float64(ws.TimeoutS)
	reason := "workspace"
	remaining := -1.0
	if d, ok := num(job, "deadline"); ok {
		if line, ok := num(job, "in_line"); ok { // tested beside the compiles of other parts: what those wait in line is not its time
			d += inLineS() - line
		}
		remaining = max(0, d-now())
		if remaining <= limit {
			limit, reason = remaining, "request"
		}
	}
	return max(limit, 0), remaining, reason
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
func stageInputs(repo, sha string, cfg *Config, ws *Workspace, cwd, expected string, left func() float64) (bool, string) {
	if left() <= 0 { // never staged after the request's time is over (G16, reviewer O24)
		return false, "inputs: the request's deadline has passed: nothing was staged"
	}
	refs, err := inputRefs(repo, sha, cfg, ws)
	if err != nil {
		return false, "inputs: " + err.Error()
	} else if digestOf(refs) != expected {
		return false, "inputs: the admitted producer proof changed before staging; ask again"
	}
	root, at := filepath.Join(cwd, ".gate-inputs"), repo
	for _, part := range append(strings.Split(path.Clean(ws.Dir), "/"), ".gate-inputs") { // the folder and every folder to it
		if at = filepath.Join(at, part); part == "." {
			continue
		} else if info, err := os.Lstat(at); err == nil && info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return false, "inputs: " + at + " is a link or junction: inputs are staged only in a real folder"
		}
	}
	if tracked, err := gitRun(repo, nil, "", "ls-tree", "--name-only", sha, "--", path.Join(ws.Dir, ".gate-inputs")); err != nil {
		return false, "inputs: could not check the reserved folder in the commit: " + err.Error()
	} else if strings.TrimSpace(tracked) != "" {
		return false, "inputs: the commit has a .gate-inputs of its own in " + ws.Dir + ", the gate's folder for inputs"
	} else if info, err := os.Lstat(root); err == nil && (!info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0) {
		return false, "inputs: " + root + " is a link, junction or file, not the gate's folder"
	}
	if i := slices.IndexFunc(refs, func(r inputRef) bool { return r.Sha256 == "" }); i >= 0 {
		r := refs[i]
		return false, fmt.Sprintf("input %s of %s has not passed and been stored for commit %s: build %s first", r.Rel, r.Workspace, sha[:12], r.Workspace)
	}
	if left() <= 0 {
		return false, "inputs: the request's deadline has passed: nothing was staged"
	} else if err := dropInputs(root); err != nil {
		return true, "inputs: the last job's copies could not be removed: " + err.Error()
	}
	entries := []M{}
	for _, r := range refs {
		dst := filepath.Join(root, r.Workspace, filepath.FromSlash(r.Rel))
		if in, err := filepath.Rel(root, dst); err != nil || in == ".." || strings.HasPrefix(in, ".."+string(filepath.Separator)) || filepath.IsAbs(in) {
			return true, "inputs: " + r.Workspace + "/" + r.Rel + " is not inside .gate-inputs"
		} else if left() <= 0 {
			return true, "inputs: the request's deadline has passed"
		} else if err := copyFile(p("artifacts", r.Key, filepath.FromSlash(r.Rel)), dst); err != nil {
			return true, "inputs: " + err.Error()
		} else if fileDigest(dst) != r.Sha256 {
			return true, fmt.Sprintf("input %s of %s is not what was stored (sha256 %s)", r.Rel, r.Workspace, r.Sha256)
		} else if err := os.Chmod(dst, 0o555); err != nil {
			return true, "inputs: " + err.Error()
		}
		entries = append(entries, M{"workspace": r.Workspace, "rel": r.Rel, "sha256": r.Sha256})
	}
	if left() <= 0 {
		return true, "inputs: the request's deadline has passed"
	} else if err := writeJSON(filepath.Join(root, "manifest.json"), M{"schema": "rightkit.gate-inputs/1", "commit": sha, "entries": entries}); err != nil {
		return true, "inputs: " + err.Error()
	}
	return true, ""
}

// targetStep records only what the live target contains. A cached verdict and a retained seal are checked separately.
func targetStep(marker string, step planStep, key string) error {
	if step.Class == "test" {
		return nil
	}
	last := readJSON(marker)
	if key != "" {
		if last == nil {
			last = M{}
		}
		last[step.Name] = key
	} else if last == nil {
		return nil
	} else {
		delete(last, step.Name)
	}
	return writeJSON(marker, last)
}

// stopped says a step failed, or never started because the request's time was over: neither run is a pass.
func stopped(entry M) bool {
	return entry["status"] == "fail" || entry["reason"] == "over-deadline" || entry["reason"] == "cancelled"
}

func runSteps(job M, steps []planStep, failed bool, cwd string, env Env, jobDir string,
	ws *Workspace, sha, target string, retained ...map[string]bool) []M {
	report, repo := []M{}, str(job, "repo")
	tree, _ := treeOf(repo, sha)
	noCache := job["no_cache"] == true
	for n, step := range steps {
		span := history.stage(step.Class, ws.ID, str(job, "id"), n)
		span.stepInputs(step)
		entry := M{"name": step.Name, "cmd": step.Cmd, "key": step.Key}
		if len(step.Outputs) > 0 {
			entry["artifacts"] = p("artifacts", step.Key)
		}
		switch {
		case failed:
			entry["status"] = "not-run"
		case !step.Run: // named with the job that passed it, for admission to follow (SSOT D10)
			entry["status"], entry["passed_in"] = "cached", str(readJSON(cachePath(step.Key)), "job")
		default:
			if cancelled := endOnStop && stopping.Load(); cancelled || capFor(job, ws) < 1 {
				entry["status"], entry["reason"] = "not-run", either(cancelled, "cancelled", "over-deadline")
				entry["tail"] = either(cancelled, "the gate was told to stop before this step started", "the request's time (G16) ran out before this step started")
				span.finish(entry)
				report = append(report, entry)
				failed = true
				continue
			}
			logPath := filepath.Join(jobDir, fmt.Sprintf("%02d-%s.log", n+1, strings.ReplaceAll(step.Name, ":", "-")))
			marker := filepath.Join(target, ".gate-last-built.json")
			if !noCache {
				if err := settled(func() error { return os.Remove(cachePath(step.Key)) }); err != nil && !os.IsNotExist(err) {
					entry["status"], entry["tail"] = "fail", "could not invalidate cached pass: "+err.Error()
				} else if err := targetStep(marker, step, ""); err != nil {
					entry["status"], entry["tail"] = "fail", "could not invalidate target pass: "+err.Error()
				}
			}
			if entry["status"] == "fail" {
				span.finish(entry)
				report = append(report, entry)
				failed = true
				continue
			}
			eprint(fmt.Sprintf("%s %s runs, log %s", ws.ID, step.Name, logPath)) // a test that had failed long ago could not be seen (Legion, 22 December 2026)
			if err := clearOutputs(target, step.Outputs); err != nil {           // a prior output cannot stand in for one this running step does not make
				entry["status"], entry["reason"], failed = "fail", err.Error(), true
				span.finish(entry)
				report = append(report, entry)
				continue
			}
			activePath := p("jobs", str(job, "id"), "active.json")
			_ = writeJSON(activePath, M{"name": step.Name, "cmd": step.Cmd, "key": step.Key, "log": logPath})
			cargo := ws.Kind != "go" && ws.Kind != "node"
			unbind := span.bindCommand(logPath)
			runCmd, built, keep := step.Cmd, cargoTest{}, false
			if cargo && step.Class != "test" {
				runCmd, built, keep = noRunCommand(step.Cmd)
			}
			var code int
			var seconds float64
			var timedOut, handled, docsPassed bool
			var sharedCounts string
			commandEnv, privateDir := privateTestBuild(env, runCmd, jobDir)
			var limit, left float64
			var reason string
			var budgetAt time.Time
			capNow := func() float64 {
				budgetAt = time.Now()
				limit, left, reason = stepBudget(job, ws)
				return limit
			}
			if cargo && step.Class == "test" {
				code, seconds, timedOut, handled = runTestExes(step.Cmd, cwd, target, commandEnv, logPath, capNow(), retained...)
			} else if lint, _ := job["lint_with"].(*jointLint); lint != nil && isLint.MatchString(step.Cmd) {
				code, seconds, timedOut, handled = lint.run(step.Cmd, cwd, env, logPath, capNow())
			} else if groups, _ := job["cargo_steps"].(map[string]*jointCargo); groups != nil && cargo && step.Class != "test" {
				features, _ := job["cargo_features"].(cargoFeatures)
				group := groups[features.normalized(step.Cmd, ws.ID)]
				code, seconds, timedOut, handled, docsPassed = group.run(ws.ID, runCmd, cwd, env, logPath, capNow())
				if handled && group.counts != "" {
					sharedCounts = group.counts
					group.counts = ""
				}
			}
			if !handled {
				var elapsed float64
				code, elapsed, timedOut = runLogged(runCmd, false, cwd, commandEnv, logPath, capNow())
				seconds += elapsed
			}
			if span.h != nil {
				d := M{"input_kind": "command_budget", "stage_id": span.fields["stage_id"], "job_id": job["id"], "role": reason, "reported_ms": limit * 1000, "status": either(privateDir != "", "private_test", "standard"), "timed_out": timedOut, "delegated": handled, "started_at": historyStamp(budgetAt)}
				if left >= 0 {
					d["work_ms"] = max(0, buildCapS-left) * 1000
				}
				span.h.emit("gate.input.observed", time.Now(), d, "")
			}
			if timedOut {
				appendLine(logPath, fmt.Sprintf("Gate limit: %s, %.3f s available, workspace cap %d s, request work remaining %.3f s", reason, limit, ws.TimeoutS, left))
			}
			if privateDir != "" {
				if err := os.RemoveAll(privateDir); err != nil {
					logLine("broker", "could not remove private test build directory: "+err.Error())
				}
			}
			unbind()
			if span.h != nil {
				span.fields["exit_code"] = code
				span.fields["timed_out"] = timedOut
				span.fields["delegated"] = handled
				span.fields["log_role_sha256"] = digestOf(filepath.Base(logPath))
			}
			remove(activePath)
			entry["seconds"] = round3(seconds)
			stepLog, problem := readText(logPath), ""
			entry["log"], entry["crates"] = logPath, cmp.Or(sharedCounts, crateCount(stepLog))
			ok := code == 0
			// A file that changed under the build, whoever changed it, does not end it: what it makes can be used. It is of no one set of files, so
			// this step and the ones after it store no pass. The file is left as it is: it may be somebody's work.
			if edited, err := folderDiffers(repo, tree, 0); err != nil { // fail closed: what cannot be verified is not a pass
				ok, problem = false, "the gate could not compare the folder with the files of this run after this step, so no pass was stored: "+err.Error()
			} else if len(edited) > 0 {
				job["changed"] = edited
			}
			mixed := job["changed"] != nil
			if ok && compilesTests.MatchString(step.Cmd) {
				problem = quitTests(stepLog)
				ok = problem == ""
			}
			if ok && keep {
				probes, _ := job["batch_probes"].(*batchProbes)
				problem = keepBatchTestExes(built, target, cwd, logPath, env, func() float64 { return capFor(job, ws) }, docsPassed, probes)
				if problem == "" && !testExesKept(target, step.Cmd, true) {
					problem = "the retained test output could not be verified"
				}
				ok = problem == ""
			}
			if ok && !mixed && !noCache {
				if err := targetStep(marker, step, step.Key); err != nil {
					problem = "could not persist target pass: " + err.Error()
				} else if problem = copyOutputs(target, step); problem != "" {
					if err := targetStep(marker, step, ""); err != nil {
						problem += "; could not retract target pass: " + err.Error()
					}
				}
				ok = problem == ""
			}
			if ok && mixed {
				entry["status"], entry["reason"], entry["edited"] = "changed", "files-changed", job["changed"]
			} else if ok {
				if !noCache && step.Class != "package" { // publish a new package verdict only after the phase's product seals are checked
					cachePut(step.Key, step.Class, stepIdent(str(job, "repo_key"), ws.ID, step.Name), sha, str(job, "id"), seconds, str(job, "dirty_anchor"))
				}
				entry["status"] = "pass"
			} else {
				failed = true
				if privateDir == "" {
					noteUnfinished()
				}
				if span.h != nil {
					span.h.emit("gate.input.observed", time.Now(), M{"input_kind": "cargo_recovery", "stage_id": span.fields["stage_id"], "job_id": job["id"], "status": either(privateDir != "", "isolated", "requested")}, "")
				}
				stepFailure(entry, code, timedOut)
				files, _ := job["changed"].([]string)
				entry["tail"] = either(problem != "", problem, logTail(logPath)) + either(len(files) > 0, "\nfiles changed while this ran, which may be why: "+someOf(files), "")
			}
		}
		if s := stored(step); s != nil && (entry["status"] == "pass" || entry["status"] == "cached") {
			entry["sha256"] = s["sha256"] // what is kept in its artifacts folder, as recorded (E2)
		}
		span.finish(entry)
		report = append(report, entry)
	}
	return report
}

// Match pkg-config only inside Cargo build-script stderr. A compiler diagnostic can quote the same text.
var missingSystemLibrary = regexp.MustCompile("(?m)^[ \\t]+The system library `[^`\\r\\n]+` required by crate `[^`\\r\\n]+` was not found\\.\\r?$")

// macOS or an antivirus refused the compiler a file of the machine's build folder: macOS did so to three files in one second, and the next build wrote them.
var refusedWrite = regexp.MustCompile(`could not write output to [^\r\n]+: (?:Operation not permitted|Permission denied|Access is denied)`)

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
				if strings.HasPrefix(str(step, "reason"), "lock-fault") {
					return "infrastructure"
				}
				code, _ := num(step, "exit")
				tail := strings.ReplaceAll(str(step, "tail"), "\r\n", "\n")
				_, failure, _ := strings.Cut("\n"+tail, "\nerror: failed to run custom build command for `")
				_, stderr, _ := strings.Cut(failure, "\n  --- stderr\n")
				missing := code == 101 && step["timed_out"] != true && (missingSystemLibrary.MatchString(stderr) || refusedWrite.MatchString(tail))
				setup := strings.HasPrefix(str(step, "name"), "setup:") && (step["cmd"] == nil || step["reason"] != nil || step["timed_out"] == true || unreachable.MatchString(tail))
				if setup || missing || toolMissing(int(code), tail) {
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
