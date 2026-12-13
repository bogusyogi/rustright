// Broker execution, workspace ownership, durable runner lifecycle and shared jobserver.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Each running job has its own state file and its own lock.
func runLock(id string) string     { return p("jobs", id, "run.lock") }
func runningFile(id string) string { return p("state", "running", id+".json") }

// Windows may report a directory read of a regular file as missing. Verify
// the path separately before treating a missing directory as empty.
func scanDir(dir string) ([]string, error) {
	ids, err := listNames(dir, ".json")
	if os.IsNotExist(err) {
		if _, statErr := os.Lstat(dir); os.IsNotExist(statErr) {
			return ids, nil
		}
	}
	return ids, err
}

func scanLane(lane string) ([]string, error) { return scanDir(p("state", lane)) }

// runningJobs is every job a runner has, or is about to have.
func runningJobs() []M {
	ids, err := scanLane("running")
	if err != nil {
		return []M{{"_unreadable": true}}
	}
	out := []M{}
	for _, id := range ids {
		state := readJSON(runningFile(id))
		out = append(out, either(state != nil && str(state, "id") == id, state, M{"id": id, "_unreadable": true}))
	}
	return out
}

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

// buildDir is the machine's one CARGO_BUILD_BUILD_DIR: Cargo's intermediate files for every repository and
// workspace, so a unit compiled once is not compiled again for the next (Revision 3, RR-02). Cargo decides what is
// fresh; each workspace keeps its own outputs in its own CARGO_TARGET_DIR.
func buildDir() string { return p("cargo-build") }

// goEnv is Go's counterpart of the folders and share the gate gives Cargo (Adrian, 12 December: tests and QA in
// Go): one build cache and one module cache for the machine, generated, never chosen by the app; at most jobs
// packages compiled and tests run at once; the toolchain installed, never one a go.mod asks Go to fetch.
func goEnv(jobs string) []string {
	flags := "-p=" + jobs + " -parallel=" + jobs
	if gotoolUsable() == "" {
		flags += " -toolexec=" + gotoolInstalled()
	}
	return []string{"GOCACHE", p("go-build"), "GOMODCACHE", p("go-mod"), "GOFLAGS", flags, "GOTOOLCHAIN", "local"}
}

// gotoolUsable says why Go's stand-in cannot be Go's door here, or "": it must be installed, and its path must have
// no space, since GOFLAGS splits on spaces.
func gotoolUsable() string {
	switch tool := gotoolInstalled(); {
	case !isFile(tool):
		return "Go's stand-in is not installed (" + tool + "; gate standin install)"
	case strings.ContainsAny(tool, " \t"):
		return "Go's stand-in's path has a space, which GOFLAGS cannot carry (" + tool + "): give the gate a home without one"
	}
	return ""
}

// goReady says why a Go workspace's job may not start, or "" (reviewer 7660580379): Go's door must be in place,
// for without it nothing holds a go build to a lease; and the machine's go must be the pinned toolchain, asked
// within the time the request has left, and never once it has none.
func goReady(ws *Workspace, cwd string, env Env, left float64) string {
	if why := gotoolUsable(); why != "" {
		return "workspace " + ws.ID + ": " + why
	} else if !strings.Contains(env["GOFLAGS"], "-toolexec="+gotoolInstalled()) {
		return "workspace " + ws.ID + ": Go would run without its stand-in"
	} else if left <= 0 {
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
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	return &OsLock{path: filepath.Join(dir, "RustRight", "compile-lane.lock")}
}

// takeLane waits for the compile lane. A job cancelled by name, or one whose request has used its time (G16),
// stops waiting.
func takeLane(lane *OsLock, job M) string {
	for !lane.acquire() {
		if cancelAsked() {
			return "cancelled by name while it waited for the machine's compile lane"
		}
		if d, ok := num(job, "deadline"); ok && now() >= d {
			return "over-deadline: the request's time (G16) ran out while it waited for the machine's compile lane"
		}
		time.Sleep(200 * time.Millisecond)
	}
	return ""
}

func identitiesFile() string { return p("state", "local-identities.json") }

// localIdentities holds the shared build folder to cargo#12516 and #17312: Cargo names the units of a package that
// is not from a registry or git by its name, its version and its path from the workspace's root, so two different
// sources with all three alike would take each other's units. Each identity is recorded with the folder it is built
// from; a second folder is refused while the first is still there. When the first is gone (renamed, retired), that
// package's units are removed from the build folder before the new one is recorded. Run inside the compile lane.
// left is what remains of the request's time (G16): no probe is given more (reviewer 7655098027).
func localIdentities(env Env, roots []string, left func() float64) string {
	known := readJSON(identitiesFile())
	if known == nil {
		known = M{}
	}
	changed := false
	for _, root := range roots {
		// Below Cargo 1.100 a unit is not one folder, so a moved package's units cannot be taken out alone, and a
		// path unit checked by mtime could be taken from the other source: the shared folder is refused there.
		v := exec.Command("cargo", "--version")
		v.Dir, v.Env = root, env.list()
		if left() < 1 {
			return "over-deadline: the request's time (G16) ran out while the local packages were being read"
		}
		if code, out, ok := capture(v, time.Duration(min(60, left())*float64(time.Second))); !ok || code != 0 || !cargoAtLeast(out, 100) {
			return "local-identity: the shared build folder needs Cargo 1.100 or later; " + root + " has " + either(strings.TrimSpace(out) != "", strings.TrimSpace(out), "no answer from cargo --version")
		}
		c := exec.Command("cargo", "metadata", "--format-version", "1", "--locked")
		c.Dir, c.Env = root, env.list()
		code, out, ok := capture(c, time.Duration(min(120, left())*float64(time.Second)))
		if !ok || code != 0 {
			return "could not read the packages of " + root + " (cargo metadata --locked)"
		}
		var meta struct {
			Root     string `json:"workspace_root"`
			Packages []struct {
				Name     string  `json:"name"`
				Version  string  `json:"version"`
				Manifest string  `json:"manifest_path"`
				Source   *string `json:"source"`
			} `json:"packages"`
		}
		if json.Unmarshal([]byte(out), &meta) != nil {
			return "cargo metadata gave no package list for " + root
		}
		for _, pkg := range meta.Packages {
			if pkg.Source != nil {
				continue
			}
			dir := realPath(filepath.Dir(pkg.Manifest))
			rel, _ := filepath.Rel(realPath(meta.Root), dir)
			moved, why := ownIdentity(known, pkg.Name, pkg.Name+"@"+pkg.Version+" at "+filepath.ToSlash(rel), dir)
			if why != "" {
				return why
			}
			changed = changed || moved
		}
	}
	if changed {
		if err := writeJSON(identitiesFile(), known); err != nil {
			return "could not record the local packages: " + err.Error()
		}
	}
	return ""
}

// ownIdentity records that a local package identity is built from dir. Another folder that still exists is refused;
// one that is gone has that package's units taken out of the build folder first. True when the record changed.
func ownIdentity(known M, name, id, dir string) (bool, string) {
	was := str(known, id)
	if was == dir {
		return false, ""
	}
	if was != "" {
		if exists(was) {
			return false, fmt.Sprintf("local-identity: %s is built from %s and from %s; Cargo would give both the same units in the shared build folder. Rename or version one of them", id, was, dir)
		}
		// Only the units built from the old folder: Cargo 1.100 keeps each in build/<name>/<hash>, and its dep-info
		// names the source files it read. A registry crate or another version of that name is left alone.
		units, _ := filepath.Glob(filepath.Join(buildDir(), "*", "build", name, "*"))
		more, _ := filepath.Glob(filepath.Join(buildDir(), "*", "*", "build", name, "*"))
		for _, u := range append(units, more...) {
			reads, known := unitReads(u, was)
			if !known { // fail closed (reviewer 7655098027): a unit that cannot be placed may be the old source's
				return false, fmt.Sprintf("local-identity: %s moved from %s to %s, and unit %s names no source it read, so it cannot be told apart from the old one's; nothing was reassigned", id, was, dir, u)
			} else if !reads {
				continue
			}
			if err := os.RemoveAll(u); err != nil {
				return false, fmt.Sprintf("local-identity: %s moved from %s to %s, and its old units could not be removed: %v", id, was, dir, err)
			}
		}
	}
	known[id] = dir
	return true, ""
}

// cargoAtLeast: does `cargo --version` say at least 1.minor?
func cargoAtLeast(version string, minor int) bool {
	var major, got int
	_, err := fmt.Sscanf(strings.TrimPrefix(strings.TrimSpace(version), "cargo "), "%d.%d", &major, &got)
	return err == nil && (major > 1 || major == 1 && got >= minor)
}

// unitReads: does a unit's dep-info (*.d) name a file under dir? known is false when no dep-info of the unit could
// be read with an absolute source path in it: then whose unit it is cannot be told.
func unitReads(unit, dir string) (reads, known bool) {
	_ = filepath.WalkDir(unit, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".d") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		text := filepath.ToSlash(string(raw))
		known = known || strings.Contains(text, ": /") || regexp.MustCompile(`(?m)(^|\s)[A-Za-z]:/`).MatchString(text)
		if strings.Contains(text, filepath.ToSlash(dir)+"/") {
			reads, known = true, true
			return filepath.SkipAll
		}
		return nil
	})
	return reads, known
}

// cargoRoots are the folders of the workspace holding a Cargo.lock in the commit: each is a Cargo workspace's root.
func cargoRoots(repo, sha, src, dir string) []string {
	base := strings.TrimPrefix(path.Clean("/"+dir), "/")
	names, _ := gitRun(repo, nil, "", "ls-tree", "-r", "--name-only", sha, "--", either(base == "", ".", base))
	var roots []string
	for _, name := range strings.Split(names, "\n") {
		if path.Base(name) == "Cargo.lock" {
			roots = append(roots, filepath.Join(src, filepath.FromSlash(path.Dir(name))))
		}
	}
	// The Cargo workspace a workspace sits below is guarded too, even when the folder has a lock of its own (an app
	// with its own fixture lock under a root, reviewer 7655098027): the nearest ancestor lock is always a root.
	for d := base; d != "" && d != "."; {
		d = path.Dir(d)
		if _, ok := readCommitFile(repo, sha, path.Join(d, "Cargo.lock")); ok {
			roots = append(roots, filepath.Join(src, filepath.FromSlash(d)))
			break
		}
		if d == "." || d == "/" {
			break
		}
	}
	return roots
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

// sealedSigner checks, just before a signing step runs, that every program it
// starts is the one the owner's list gives the digest of.
func sealedSigner(step planStep) string {
	for i := 0; i+1 < len(step.Signs); i += 2 {
		raw, err := os.ReadFile(step.Signs[i])
		if got := sha256Hex(raw); err != nil || got != step.Signs[i+1] {
			return fmt.Sprintf("%s is not the sealed signing program the step list names (%v, sha256 %s)", step.Signs[i], err, got)
		}
	}
	return ""
}

func testingPath(id string) string { return p("state", "testing", id+".json") }
func testsLock(id string) string   { return p("jobs", id, "tests.lock") }

// execute runs one job. giveBack returns the broker to the next job; it is
// called before the job's tests run.
func execute(job M, jobDir string, notePid func(int), giveBack func()) M {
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
	if err := cfg.checkContext(); err != nil {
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
	// gate trim removes build folders nobody has used for weeks, under its lock, after seeing no job. A job
	// that was started just after it looked waits here until it is done, and marks its own folder as used:
	// trim does not take a folder away under a build (the review of 9c854ca, 1.4).
	for retention := (&OsLock{path: workspaceRetentionLock()}); ; time.Sleep(100 * time.Millisecond) {
		if retention.acquire() {
			_ = os.MkdirAll(target, 0o755)
			used(filepath.Join(target, ".gate-last-built.json"), base)
			retention.release()
			break
		}
	}
	// A new commit gives the build a new GATE_COMMIT and a new HEAD in the
	// copy's git folder: what reads either rebuilds, and the audit expects it.
	moved := strings.TrimSpace(readText(filepath.Join(src, ".git", "HEAD"))) != sha
	var keep []string // what every workspace's setup left in the one copy stays there
	for i := range cfg.Workspaces {
		w := &cfg.Workspaces[i]
		keep = append(keep, setupKeep(repo, sha, w.Setup, filepath.Join(base, "setup", w.ID), w.Dir, "workspace:"+w.ID)...)
	}
	rewritten, known, err := syncCopy(repo, sha, src, filepath.Join(base, "index"), keep)
	if err != nil {
		return failNow("could not move the build copy to the commit: " + err.Error())
	}
	if moved {
		rewritten = append(rewritten, ".git/HEAD", "GATE_COMMIT")
	}
	noteSync(base, rewritten, known)
	cwd := filepath.Join(src, filepath.FromSlash(ws.Dir))
	if !isDir(cwd) {
		return failNow(fmt.Sprintf("the workspace folder %q is not in the commit", ws.Dir))
	}
	// Another workspace's stored outputs, verified, before this job is planned: its tests are keyed on exactly what
	// was staged, never on an input not yet there (Gate boss's review of e1191cce).
	staged := ""
	if len(ws.Inputs) > 0 {
		refs, why := stageInputs(repo, sha, cfg, ws, cwd, str(job, "repo_key"), func() float64 { return capFor(job, ws) })
		if why != "" {
			return failNow(why)
		}
		staged = digestOf(refs)
	}
	steps, err := workspacePlan(repo, sha, cfg, ws, to, true)
	for _, step := range steps { // the tests are keyed on exactly the inputs staged, or nothing runs
		if step.Class == "test" && step.Extra.Inputs != staged {
			return failNow("an input changed between its copy and the plan: nothing was built")
		}
	}
	if err != nil {
		return failNow("could not read the workspace's inputs: " + err.Error())
	}
	budget := cargoBudget()
	jobs := strconv.Itoa(budget["jobs"].(int))
	env := stepEnv(cfg.Env).with(
		"CARGO_TARGET_DIR", target, "CARGO_BUILD_BUILD_DIR", buildDir(), "CARGO_BUILD_JOBS", jobs, "GATE_JOBS", jobs,
		"GATE_COMMIT", sha, "GATE_WORKSPACE", wsID, "GATE_TARGET_DIR", target, "GATE_BUILD_DIR", buildDir(),
		"GATE_HOME", home(), "CARGO_TERM_COLOR", "never").with(goEnv(jobs)...)
	wrapper := standinPath()
	if wrapper != "" {
		env["RUSTC_WRAPPER"], env["RUSTDOC"] = wrapper, wrapper
	}
	if ws.Kind == "go" { // read-only from go.sum, no network, no go.work; setup alone may fetch into the gate's cache
		env = env.with("GOFLAGS", env["GOFLAGS"]+" -mod=readonly -trimpath", "GOWORK", "off", "GOPROXY", "off")
		if why := goReady(ws, cwd, env, capFor(job, ws)); why != "" {
			return failNow(why + ": nothing was built")
		}
	}
	if ws.OnePass { // every step of the workspace, the tests too: Cargo must find in each what the others built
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
			env.with("GATE_LANE", "setup", "GOPROXY", either(ws.Kind == "go", "", env["GOPROXY"])), jobDir, func() float64 { return capFor(job, ws) }, "workspace:"+wsID, cfg.context(ws.Dir), notePid,
			func() string { return setupCopyProblem(repo, sha, src, filepath.Join(base, "index")) })
		for _, entry := range report {
			if s, timed := num(entry, "seconds"); timed {
				noteSeconds("setup", stepIdent(str(job, "repo_key"), wsID, str(entry, "name")), s)
			}
		}
		failed = !ok
		if ok {
			if problem := setupCopyProblem(repo, sha, src, filepath.Join(base, "index")); problem != "" {
				report = append(report, M{"name": "setup:verify", "status": "fail", "reason": "edited-the-commit", "tail": problem})
				failed = true
			}
		}
		for _, entry := range report { // what a setup step made again no journal describes: this job's rebuilds are not judged by it
			if entry["status"] == "pass" {
				noteSync(base, nil, false)
			}
		}
	}
	// The lease is what lets the compiler stand-in compile. It exists only
	// while this job's steps run.
	lease := newLease(str(job, "id"))
	env = env.with("GATE_LEASE", lease, "GATE_LANE", "build", "CARGO_TERM_VERBOSE", "true")
	var built, tests []planStep
	for _, step := range steps {
		if step.Class == "test" {
			tests = append(tests, step)
		} else {
			built = append(built, step)
		}
	}
	stopSample := make(chan struct{})
	sampleStats := make(chan M, 1)
	go sampleHostMetrics(filepath.Join(jobDir, "metrics.jsonl"), stopSample, sampleStats)
	func() {
		defer endLease(lease)
		compiles := false
		for _, step := range built {
			compiles = compiles || step.Run
		}
		if !compiles || failed {
			report = append(report, runSteps(job, built, failed, cwd, env, jobDir, ws, sha, target, base, src, notePid)...)
			return
		}
		// One compile at a time on the machine (RR-03): the lane is held for the compile steps, and given back
		// before the tests, which compile nothing.
		lane := laneLock()
		if why := takeLane(lane, job); why != "" {
			report = append(report, M{"name": "lane", "status": "fail", "reason": why})
			failed = true
			report = append(report, runSteps(job, built, true, cwd, env, jobDir, ws, sha, target, base, src, notePid)...)
			return
		}
		defer lane.release()
		if why := localIdentities(env.with("GATE_LANE", "setup"), cargoRoots(repo, sha, src, ws.Dir), func() float64 { return capFor(job, ws) }); why != "" {
			report = append(report, M{"name": "identity", "status": "fail", "reason": "local-identity", "tail": why})
			failed = true
		}
		report = append(report, runSteps(job, built, failed, cwd, env, jobDir, ws, sha, target, base, src, notePid)...)
	}()
	close(stopSample)
	if stats := <-sampleStats; stats != nil {
		for k, v := range stats {
			budget[k] = v
		}
		// What this workspace's job added to the memory in use: the most seen is what the broker plans with.
		if grew, ok := num(stats, "grew_mb"); ok {
			if before, known := num(readJSON(memoryFile(rkey, wsID)), "grew_mb"); !known || grew > before {
				_ = writeJSON(memoryFile(rkey, wsID), M{"grew_mb": grew, "job": str(job, "id")})
			}
		}
	}
	for _, entry := range report {
		failed = failed || entry["status"] == "fail"
	}
	// The broker's part is over. Tests run without the lease and without
	// the broker: a test step that tries to compile is refused.
	anyTest := false
	for _, step := range tests {
		anyTest = anyTest || step.Run
	}
	if anyTest && !failed {
		id := str(job, "id")
		marker := M{"id": id, "repo": repo, "repo_key": rkey, "commit": sha, "workspace": wsID, "to": to, "started": now(), "runner_pid": os.Getpid()}
		// Only once the tests are on record: giving the job's place back without that record would leave it in
		// no lane while its tests run, and another job could then take the workspace (the review of 9c854ca, 1.7,
		// asked for the place back either way; a machine that cannot write the record keeps the place instead).
		if writeJSON(testingPath(id), marker) == nil {
			giveBack()
		}
		// Tests run beside other jobs' compiles and hold no place (G11). Their threads are held to the budget, not
		// every core, so the machine's share is not exceeded by one test run (D41; the audit of 11 December, R1).
		testEnv := env.with("GATE_LANE", "test", "RUST_TEST_THREADS", either(env["RUST_TEST_THREADS"] != "", env["RUST_TEST_THREADS"], jobs))
		delete(testEnv, "GATE_LEASE")
		report = append(report, runSteps(job, tests, false, cwd, testEnv, jobDir, ws, sha, target, base, src, func(pid int) {
			marker["step_pid"], marker["boot"], marker["leader_start"] = pid, bootID(), leaderStart(pid)
			_ = writeJSON(testingPath(id), marker)
		})...)
	} else {
		report = append(report, runSteps(job, tests, failed, cwd, env, jobDir, ws, sha, target, base, src, nil)...)
	}
	for _, entry := range report {
		failed = failed || entry["status"] == "fail"
	}
	return M{"status": either(failed, "fail", "pass"), "steps": report, "budget": budget, "target": target, "snapshot": src,
		"steps_from": source, "standin": wrapper != "", "toolchain": digestOf(cfg.context(ws.Dir))}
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

// stageInputs copies a workspace's inputs into <cwd>/.gate-inputs/<workspace>/<rel>, read-only, each checked against
// the SHA-256 stored when its producer passed, with .gate-inputs/manifest.json (rightkit.gate-inputs/1, agreed
// with RightKit 13 December); no path reaches the steps any other way. While a job of a producer for this commit is
// queued or running it waits, within the request's time, reading the queue only; then it resolves the inputs once.
// An input not passed and stored, or not what was stored, fails the job before it is planned. The folder must be
// the gate's: not in the commit, and no link or junction. Gives the staged inputs, or why not.
func stageInputs(repo, sha string, cfg *Config, ws *Workspace, cwd, rkey string, left func() float64) ([]inputRef, string) {
	for _, in := range ws.Inputs {
		for jobPending(rkey, in.Workspace, sha) && left() > 0 {
			time.Sleep(5 * time.Second) // the queue only, nothing hashed
		}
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
		if r.Sha256 == "" {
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

// jobPending says whether a job of that workspace, for that commit, is queued or running: the queue and the running
// lane only, never the history of jobs.
func jobPending(rkey, wsID, sha string) bool {
	var paths []string
	for _, id := range namesIn(p("queue"), ".json") {
		paths = append(paths, p("queue", id+".json"))
	}
	for _, id := range namesIn(p("state", "running"), ".json") {
		paths = append(paths, p("jobs", id, "job.json"))
	}
	for _, at := range paths {
		job := readJSON(at)
		if str(job, "repo_key") == rkey && str(job, "workspace") == wsID && str(job, "commit") == sha {
			return true
		}
	}
	return false
}

// The Go tool treats -o as cwd-relative. Bind both ends to the same gate-owned target
// without changing cwd (module resolution) or passing the physical path through a shell.
var goTestFile = regexp.MustCompile(`^\.gate-go/[A-Za-z0-9_-][A-Za-z0-9_.-]*\.test(\.exe)?$`)

// goProgramFile is a program a Go workspace's b builds for its tests to run (RightKit's CLI, the gate itself), never
// compiled by a test: `go build [flags] -o .gate-go/<name>{exe} ./<package>`, kept in the gate's target.
var goProgramFile = regexp.MustCompile(`^\.gate-go/[A-Za-z0-9_-][A-Za-z0-9_.-]*$`)

// goPackage is a Go command's one package: "." or a plain ./path inside the module, no pattern, file or redirect.
func goPackage(p string) bool {
	return p == "." || strings.HasPrefix(p, "./") && !badPath(p) && path.Clean(p) == strings.TrimSuffix(p, "/") &&
		!strings.ContainsAny(p, "*?[\\") && !strings.Contains(p, "...") && !strings.HasSuffix(p, ".go")
}

// goTestDir is the package folder, from the workspace's, that a Go test binary runs in, as go test runs it: its
// one producer's package (RightKit, 13 December: a test reads its testdata from there). "" for any other step.
func (ws *Workspace) goTestDir(class, cmd string) string {
	if w := words(cmd); ws.Kind == "go" && class == "test" && len(w) > 0 {
		for _, b := range ws.B {
			if bw := words(b.Cmd); len(bw) == 6 && strings.Join(bw[:4], " ") == "go test -c -o" && len(b.Outputs) == 1 &&
				b.Outputs[0] == executableOutput(w[0]) {
				return path.Clean(bw[5])
			}
		}
	}
	return ""
}

func (ws *Workspace) goTestArgs(class, cmd string, outputs []string, target string) ([]string, error) {
	if ws.Kind != "go" || !(strings.HasPrefix(strings.Join(strings.Fields(cmd), " "), "go test") || strings.Contains(cmd, ".gate-go")) {
		return nil, nil
	}
	w := words(cmd)
	for n := range w { // an output named with {exe} is named so in the command too
		w[n] = executableOutput(w[n])
	}
	i, o := 0, slices.Index(w, "-o")
	switch {
	case class == "b" && len(w) == 6 && strings.Join(w[:4], " ") == "go test -c -o" &&
		len(outputs) == 1 && outputs[0] == w[4] && goPackage(w[5]):
		i = 4
	case class == "b" && len(w) >= 5 && w[0] == "go" && w[1] == "build" && o == len(w)-3 && len(outputs) == 1 &&
		outputs[0] == w[o+1] && goProgramFile.MatchString(w[o+1]) && !strings.HasSuffix(w[o+1], ".test") && goPackage(w[len(w)-1]):
		for _, flag := range w[2:o] {
			if !strings.HasPrefix(flag, "-") || strings.HasPrefix(flag, "-o=") || strings.HasPrefix(flag, "--o") {
				return nil, fmt.Errorf("%s: go build takes options, one -o <declared output> and one package: %s", ws.ID, cmd)
			}
		}
		i = o + 1
	case class == "test" && len(w) > 0 && len(outputs) == 0:
		found := 0
		for _, b := range ws.B {
			if len(b.Outputs) == 1 && b.Outputs[0] == w[0] && strings.HasPrefix(strings.Join(strings.Fields(b.Cmd), " "), "go test -c -o ") {
				found++
			}
		}
		if found != 1 {
			return nil, fmt.Errorf("%s: Go test needs one declared producer: %s", ws.ID, cmd)
		}
	default:
		return nil, fmt.Errorf("%s: expected go test -c -o <declared output> ./package in b or its binary in tests: %s", ws.ID, cmd)
	}
	if !goTestFile.MatchString(w[i]) && !(i > 4 && goProgramFile.MatchString(w[i])) {
		return nil, fmt.Errorf("%s: invalid Go test output %q", ws.ID, w[i])
	}
	if target == "" { // plan only
		return w, nil
	}
	w[i] = filepath.Join(target, filepath.FromSlash(w[i]))
	dir := filepath.Dir(w[i])
	if err := os.Mkdir(dir, 0755); err != nil && !os.IsExist(err) {
		return nil, err
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("invalid Go output directory %s", dir)
	}
	if info, err := os.Lstat(w[i]); !(class == "b" && os.IsNotExist(err)) && (err != nil || !info.Mode().IsRegular()) {
		return nil, fmt.Errorf("missing or invalid Go test binary %s", w[i])
	}
	return w, nil
}

func runSteps(job M, steps []planStep, failed bool, cwd string, env Env, jobDir string,
	ws *Workspace, sha, target, base, src string, notePid func(int)) []M {
	report := []M{}
	var listed M // the build folder as the step just before left it, when that step listed it (O4)
	for n, step := range steps {
		previous := listed
		listed = nil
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
			// What is there before the step, not its products: as the step before left it, when it listed the folder
			// after it ran; nothing of the gate's between two steps writes there (O4, 11 December: the folder was
			// listed twice between every two steps, hashing large bundles each time).
			before := previous
			if before == nil {
				before, _ = fileEvidence(target, false)
			}
			want, lease := expected(base, ws, step), env["GATE_LEASE"]
			if marks := readJSON(marksFile(base, ws.ID)); marks != nil { // a step that never ends leaves no mark: the next run is not judged by it
				delete(marks, stepIdentity(ws.ID, step))
				_ = writeJSON(marksFile(base, ws.ID), marks)
			}
			if capFor(job, ws) < 1 {
				entry["status"], entry["reason"] = "fail", "over-deadline"
				entry["tail"] = "the request's time (G16) ran out before this step started"
				report = append(report, entry)
				failed = true
				continue
			}
			if why := sealedSigner(step); why != "" {
				entry["status"], entry["reason"], entry["tail"] = "fail", "not-the-sealed-signer", why
				report = append(report, entry)
				failed = true
				continue
			}
			args, err := ws.goTestArgs(step.Class, step.Cmd, step.Outputs, target)
			if err != nil {
				entry["status"], entry["tail"], failed = "fail", err.Error(), true
				report = append(report, entry)
				continue
			}
			stepDir := cwd // a Go test binary runs in its package's folder, as go test runs it
			if dir := ws.goTestDir(step.Class, step.Cmd); dir != "" {
				stepDir = filepath.Join(cwd, filepath.FromSlash(dir))
				if info, err := os.Lstat(stepDir); err != nil || !info.IsDir() {
					entry["status"], entry["tail"], failed = "fail", "the Go test's package folder "+dir+" is not a folder of the commit", true
					report = append(report, entry)
					continue
				}
			}
			bound := setLease(lease, job, step)
			if bound != nil { // written with the step's root, before anything it starts may compile
				bound["target"], bound["build_dir"] = target, buildDir()
			}
			code, seconds, timedOut := runLogged(step.Cmd, len(step.Signs) > 0, stepDir, env, logPath, capFor(job, ws), func(pid int) {
				if bound != nil {
					bound["root"], bound["root_started"] = pid, strconv.FormatInt(started(pid), 10)
					_ = writeJSON(p("leases", lease), bound)
				}
				if notePid != nil {
					notePid(pid)
				}
			}, args...)
			entry["seconds"] = round3(seconds)
			entry["log"] = logPath
			problem := ""
			ok := code == 0
			if found := auditReview(base, src, str(job, "repo"), sha, ws, step, want, logPath, ok, str(job, "id")); found != nil {
				entry["cache"] = found
			}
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
				noteSync(base, edited, true)
				ok, entry["edited"], entry["reason"] = false, edited, "edited-the-commit"
				problem = "this step changed files of the commit: " + strings.Join(edited, ", ") +
					"\nThey were put back. What it built is not a build of the commit, so no pass was stored."
			case moved != "":
				linkGit(str(job, "repo"), sha, src, index)
				ok, entry["reason"] = false, "edited-the-commit"
				problem = "this step left the commit: " + moved +
					".\nIt was put back. What it built is not a build of the commit, so no pass was stored."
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
				after, err := fileEvidence(target, false)
				if err == nil {
					listed = after
				}
				files, _ := last["files"].(M)
				owners, _ := last["owners"].(M)
				files, owners = either(files == nil, M{}, files), either(owners == nil, M{}, owners)
				for rel := range files { // a record of Cargo's working files, from an older gate, goes; so does what is gone
					if _, there := after[rel]; !there {
						if was := str(owners, rel); was != "" && was != step.Name {
							delete(last, was) // the step that made it is no longer built here: its file is gone
						}
						delete(files, rel)
						delete(owners, rel)
					}
				}
				for rel, v := range after { // what this step wrote is its own, and only that is on record
					if reflect.DeepEqual(before[rel], v) {
						continue
					}
					for _, other := range steps { // a step whose output this one rewrote is no longer built here
						for _, out := range other.Outputs {
							if other.Name != step.Name && (rel == out || strings.HasPrefix(rel, out+"/")) {
								delete(last, other.Name)
							}
						}
					}
					if was := str(owners, rel); was != "" && was != step.Name {
						delete(last, was) // a file another step made, rewritten here: that step's build is gone
					}
					files[rel], owners[rel] = v, step.Name
				}
				if err == nil {
					last["files"], last["owners"] = files, owners
					err = writeJSON(filepath.Join(target, ".gate-last-built.json"), last)
				}
				if err != nil {
					ok, problem = false, "could not persist target pass: "+err.Error()
				}
			}
			if ok {
				cachePut(step.Key, step.Class, stepIdent(str(job, "repo_key"), ws.ID, step.Name), sha, str(job, "id"), seconds,
					keyedCmd(step.Cmd, step.Signs, ws.OnePass), step.Inputs, step.Extra)
				entry["status"] = "pass"
			} else {
				failed = true
				noteSeconds(step.Class, stepIdent(str(job, "repo_key"), ws.ID, step.Name), seconds) // G16: a failed or ended run counts
				entry["status"] = "fail"
				entry["exit"] = code
				entry["timed_out"] = timedOut
				entry["tail"] = either(problem != "", problem, logTail(logPath))
				if marker := filepath.Join(target, ".gate-last-built.json"); step.Class == "test" && strings.Contains(str(entry, "tail"), "compiler admission refused") {
					last := readJSON(marker) // what the tests needed is not built: the next request asks Cargo again
					_ = writeJSON(marker, M{"files": last["files"], "owners": last["owners"]})
				}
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

// outcomeOf sorts a job result into the kinds Legion's failure rules tell
// apart, so nothing downstream has to guess from an exit code:
//
//	pass            every step passed or had a stored pass
//	code-failure    a Class B, build or package step failed
//	refused         the broker's door turned the job away; nothing ran
//	cancelled       taken out of the queue before it started
//	infrastructure  the gate, a setup step or the machine failed, not the code;
//	                an unexpected rebuild is one of these
func outcomeOf(result M) string {
	switch str(result, "status") {
	case "pass", "refused", "cancelled":
		return str(result, "status")
	case "fail":
		for _, step := range objs(result["steps"]) {
			if str(step, "status") == "fail" {
				if strings.HasPrefix(str(step, "name"), "setup:") {
					return "infrastructure"
				}
				return "code-failure"
			}
		}
	}
	return "infrastructure"
}

func finishJob(job M, result M, started any) bool {
	id := str(job, "id")
	result["outcome"] = outcomeOf(result)
	result["job"], result["id"] = id, id // "id" is the name the receipt contract reads
	for _, f := range []string{"repo", "commit", "workspace", "to"} {
		result[f] = job[f]
	}
	if started != nil {
		result["started"] = started
	}
	if rkey, vd := str(job, "repo_key"), str(job, "class_a_sha256"); rkey != "" && vd != "" {
		result["class_a_verdict"] = p("verdicts", rkey, str(job, "commit"), vd+".json")
	}
	result["ended"] = now()
	result["gate_commit"] = gateCommit()
	written := writeJSON(p("jobs", id, "result.json"), result) == nil
	logLine("broker", fmt.Sprintf("end %s %s", id, str(result, "status")))
	return written
}

func sampleHostMetrics(path string, stop <-chan struct{}, out chan<- M) {
	f, _ := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if f != nil {
		defer f.Close()
	}
	samples, minFree, peakUsed, firstUsed := 0, -1.0, 0.0, 0.0
	record := func() {
		total, free, ok := memoryMB()
		if !ok {
			return
		}
		used := total - free
		firstUsed = either(samples == 0, used, firstUsed)
		samples, peakUsed, minFree = samples+1, max(peakUsed, used), either(minFree < 0 || free < minFree, free, minFree)
		if f != nil {
			_, _ = fmt.Fprintf(f, "{\"ts\":%.3f,\"mem_total_mb\":%.1f,\"mem_free_mb\":%.1f,\"mem_used_mb\":%.1f}\n", now(), total, free, used)
		}
	}
	record()
	tk := time.NewTicker(time.Second)
	defer tk.Stop()
	for {
		select {
		case <-stop:
			out <- either(samples == 0, M(nil), M{"samples": samples, "min_mem_free_mb": round3(minFree), "peak_mem_used_mb": round3(peakUsed),
				"grew_mb": round3(max(0, peakUsed-firstUsed))})
			return
		case <-tk.C:
			record()
		}
	}
}

func over(id string) bool {
	return isFile(p("jobs", id, "result.json")) && !lockHeld(runLock(id)) && !lockHeld(testsLock(id))
}

func jobFile(path, id string) M {
	job := readJSON(path)
	if job == nil {
		job = M{}
	}
	job["id"] = id
	return job
}

// runJob is the runner. It holds its job's lock for as long as the job takes.
func runJob(jobID string) int {
	ensureHome()
	cancelFile = p("jobs", jobID, "cancel")
	lock := &OsLock{path: runLock(jobID)}
	deadline := time.Now().Add(10 * time.Second)
	for !lock.acquire() {
		if time.Now().After(deadline) {
			return 3
		}
		time.Sleep(100 * time.Millisecond)
	}
	testHold := &OsLock{path: testsLock(jobID)}
	if !acquireSoon(testHold) {
		lock.release()
		return 3
	}
	defer testHold.release()
	jobDir := p("jobs", jobID)
	job := jobFile(filepath.Join(jobDir, "job.json"), jobID)
	state := readJSON(runningFile(jobID))
	if state == nil {
		state = copyMap(job)
		state["started"] = now()
	}
	state["runner_started"] = true
	state["runner_pid"] = os.Getpid()
	_ = writeJSON(runningFile(jobID), state)
	given := false
	giveBack := func() {
		if !given {
			given = true
			remove(runningFile(jobID))
			lock.release()
		}
	}
	notePid := func(pid int) {
		if !given {
			state["step_pid"], state["boot"], state["leader_start"] = pid, bootID(), leaderStart(pid)
			_ = writeJSON(runningFile(jobID), state)
		}
	}
	var result M
	func() {
		// a broken job must not leave the lock stuck
		defer func() {
			if r := recover(); r != nil {
				result = M{"status": "fail", "steps": []M{}, "reason": fmt.Sprintf("runner error: %v", r)}
			}
		}()
		result = execute(job, jobDir, notePid, giveBack)
	}()
	if cancelAsked() && str(result, "status") != "pass" {
		result["status"] = "cancelled"
		result["reason"] = "cancelled by name while it was running; the step in progress was stopped"
	}
	if !finishJob(job, result, state["started"]) {
		lock.release()
		return 3 // its state file stays, so the broker records the job as interrupted
	}
	remove(testingPath(jobID))
	giveBack()
	return 0
}

// Each job owns its workspace through the test stage.
func held(job M) string { return str(job, "repo_key") + "\x00" + str(job, "workspace") }

// stepGroup is the process group a dead runner's step left, if it is still
// there and still the gate's own: recorded on this boot of the machine, and
// led, while its leader lives, by the process that started then. A number
// is given out again, after a restart and within one, and a group ended by
// number alone could be anyone's.
func stepGroup(state M) int {
	pid, _ := num(state, "step_pid")
	ours := func() bool { at := leaderStart(int(pid)); return at == "" || at == str(state, "leader_start") }
	return either(pid > 0 && str(state, "boot") == bootID() && groupAlive(int(pid)) && ours(), int(pid), 0)
}

// testsRunning settles test runs whose runner died, and returns what the tests still running hold: their
// workspace, and their repository's one copy at their commit ("" when a record cannot be read).
func testsRunning() map[string]string {
	ids, err := scanLane("testing")
	if err != nil {
		return map[string]string{"": "?"}
	}
	busy := map[string]string{}
	for _, id := range ids {
		func(id string) {
			lock := &OsLock{path: testsLock(id)}
			acquired := lock.acquire()
			if acquired {
				defer lock.release()
			}
			path := testingPath(id)
			marker := readJSON(path)
			if str(marker, "id") != id || str(marker, "repo_key") == "" || str(marker, "workspace") == "" {
				if _, err := os.Lstat(path); !os.IsNotExist(err) && !(acquired && setAside(path, id, "tests")) {
					busy[""] = "?"
				}
				return
			}
			if !acquired {
				busy[held(marker)], busy[str(marker, "repo_key")] = "yes", str(marker, "commit")
				return
			}
			if !isFile(p("jobs", id, "result.json")) {
				if pid := stepGroup(marker); pid > 0 {
					endGroup(pid)
				}
				if !finishJob(marker, M{"status": "interrupted", "steps": []M{}, "reason": "the runner stopped while this job's tests were running"}, marker["started"]) {
					busy[held(marker)], busy[str(marker, "repo_key")] = "yes", str(marker, "commit")
					return
				}
			}
			remove(path)
		}(id)
	}
	return busy
}

// nextJob is the oldest queued job the machine's one compile lane can take (RR-03): none while a job of this gate
// is running, and none whose workspace's tests are running or whose repository's copy is held at another commit by
// tests. A job held that way does not hold up the jobs behind it.
func nextJob(running []M) string {
	busy := testsRunning()
	if len(running) > 0 || busy[""] != "" {
		return ""
	}
	for _, id := range namesIn(p("queue"), ".json") {
		path := p("queue", id+".json")
		job := readJSON(path)
		rkey := str(job, "repo_key")
		if commit, inUse := busy[rkey]; job != nil && rkey != "" && (busy[held(job)] != "" || (inUse && commit != str(job, "commit"))) {
			continue
		}
		return path
	}
	return ""
}

func runnerUp(id string) bool {
	state := readJSON(runningFile(id))
	return state != nil && truthy(state["runner_started"])
}

// claim moves a queued job to running. It is false when the job is no longer
// queued (cancelled meanwhile), and then nothing of it says it runs. A job
// is never without a file that says where it is.
func claim(path, jobID string, state M) bool {
	if writeJSON(runningFile(jobID), state) != nil {
		return false
	} else if !remove(path) {
		remove(runningFile(jobID))
		return false
	}
	return true
}

func dispatchJob(path string) {
	jobID := strings.TrimSuffix(filepath.Base(path), ".json")
	job := jobFile(path, jobID)
	jobDir := p("jobs", jobID)
	_ = os.MkdirAll(jobDir, 0o755)
	started := now()
	_ = writeJSON(filepath.Join(jobDir, "job.json"), job)
	state := copyMap(job)
	state["started"] = started
	state["runner_started"] = false
	if !claim(path, jobID, state) {
		return
	}
	commit := str(job, "commit")
	logLine("broker", fmt.Sprintf("start %s %s %s", jobID, str(job, "workspace"), commit[:min(len(commit), 12)]))
	resultPath := filepath.Join(jobDir, "result.json")
	self, err := os.Executable()
	var gone <-chan struct{}
	if err == nil {
		gone, err = spawnDetached([]string{self, "_runner", jobID}, os.Environ())
	}
	if err != nil {
		if finishJob(job, M{"status": "fail", "steps": []M{},
			"reason": fmt.Sprintf("could not start the runner: %v", err)}, started) {
			remove(runningFile(jobID))
		}
		return
	}
	// The pass goes on while the runner starts (O2, 11 December: each start held the broker for as long as the
	// runner took to come up, and every job behind it waited). One that never comes up is failed here, within the
	// 20 seconds settle leaves a runner to start.
	go func() {
		for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); {
			if isFile(resultPath) || runnerUp(jobID) {
				return
			}
			select {
			case <-gone:
				deadline = time.Now()
			case <-time.After(50 * time.Millisecond):
			}
		}
		if !isFile(resultPath) && !runnerUp(jobID) {
			if finishJob(job, M{"status": "fail", "steps": []M{}, "reason": "the runner did not start"}, started) {
				remove(runningFile(jobID))
			}
		}
	}()
}

// setAside recovers from a lane's record that cannot be read (the Dell review, 1.8). Unread, it keeps every
// workspace waiting, since it could hold any of them. The caller holds the job's lock, so no runner has it; once
// the record is a minute old (not one being replaced this instant) it is moved to state/damaged, and the job,
// if it had no result, ends as interrupted. The log says so.
func setAside(path, id, lane string) bool {
	info, err := os.Stat(path)
	if err == nil && time.Since(info.ModTime()) < time.Minute {
		return false
	}
	if !isFile(p("jobs", id, "result.json")) && !finishJob(jobFile(p("jobs", id, "job.json"), id),
		M{"status": "interrupted", "steps": []M{}, "reason": "its " + lane + " record could not be read and no runner held it"}, nil) {
		return false
	}
	_ = os.MkdirAll(p("state", "damaged"), 0o755)
	if os.Rename(path, p("state", "damaged", lane+"-"+id+".json")) != nil {
		return false
	}
	logLine("broker", fmt.Sprintf("set aside %s's unreadable %s record (state/damaged); no runner held it", id, lane))
	return true
}

// settle closes out what dead runners left behind, and returns the jobs
// still running.
func settle() []M {
	alive := []M{}
	for _, state := range runningJobs() {
		func(state M) {
			jobID := str(state, "id")
			started, _ := num(state, "started")
			if truthy(state["_unreadable"]) {
				if lock := (&OsLock{path: runLock(jobID)}); jobID == "" || !lock.acquire() {
					alive = append(alive, state)
				} else if func() bool { defer lock.release(); return !setAside(runningFile(jobID), jobID, "running") }() {
					alive = append(alive, state)
				}
				return
			}
			if !truthy(state["runner_started"]) && now()-started < 20 {
				alive = append(alive, state)
				return
			}
			lock := &OsLock{path: runLock(jobID)}
			if !lock.acquire() {
				alive = append(alive, state)
				return
			}
			defer lock.release()
			// Re-read under the runner lock so a runner that just claimed or finished is never misread.
			current := readJSON(runningFile(jobID))
			if str(current, "id") != jobID {
				if _, err := os.Lstat(runningFile(jobID)); !os.IsNotExist(err) {
					alive = append(alive, state)
				}
				return
			}
			state = current
			started, _ = num(state, "started")
			if !truthy(state["runner_started"]) && now()-started < 20 {
				alive = append(alive, state)
				return
			}
			// Only durable markers prove handover, read under the runner lock.
			if isFile(p("jobs", jobID, "result.json")) || exists(testingPath(jobID)) {
				remove(runningFile(jobID))
				return
			}
			// Its runner never started: the broker that was starting it died first.
			// The job never ran, so it goes back to the queue, once.
			if state["runner_started"] == false && !truthy(state["requeued"]) && isFile(p("jobs", jobID, "job.json")) {
				job := jobFile(p("jobs", jobID, "job.json"), jobID)
				job["requeued"] = true
				if writeJSON(p("queue", jobID+".json"), job) != nil || !remove(runningFile(jobID)) {
					alive = append(alive, state)
				}
				return
			}
			dropLeases(jobID)
			reason := "the runner stopped while this job was running"
			if pid := stepGroup(state); pid > 0 {
				endGroup(pid)
				reason += "; what it left running was ended"
			}
			if finishJob(state, M{"status": "interrupted", "steps": []M{}, "reason": reason}, state["started"]) {
				remove(runningFile(jobID))
			} else {
				alive = append(alive, state)
			}
		}(state)
	}
	return alive
}

// expireQueued ends the queued jobs whose request has used its time (G16): they never start.
func expireQueued() {
	for _, id := range namesIn(p("queue"), ".json") {
		if d, ok := num(readJSON(p("queue", id+".json")), "deadline"); ok && now() >= d {
			cancelQueued(id, "over-deadline: the request's time (G16) ran out while this job was queued; nothing ran")
		}
	}
}

// roomFor: may the queued job start? It compiles alone (RR-03), but tests may run beside it: what it was seen to
// need (memoryNeed) must then fit in the memory free, with a fifth of the memory left above that (B2). A job with
// nothing beside it runs.
func roomFor(q string) bool {
	total, free, ok := memoryNow()
	testing, _ := scanLane("testing")
	if !ok || len(testing) == 0 {
		return true
	}
	job := readJSON(q)
	return free-memoryNeed(str(job, "repo_key"), str(job, "workspace"), total) >= memoryFloor*total
}

// dispatch starts the next job when the lane is free. One dispatcher for resident and one-shot operation.
func dispatch(running []M) bool {
	expireQueued()
	q := nextJob(running) // asked at every pass: it also settles a test runner that died
	if q == "" || !roomFor(q) {
		return false
	}
	dispatchJob(q)
	return true
}

func brokerServe() int {
	ensureHome()
	lock := &OsLock{path: p("state", "broker.lock")}
	if !acquireSoon(lock) {
		eprint("The broker is already running on this machine.")
		return 3
	}
	defer lock.release()
	watchStopSignals()
	// Its identity as it started (IF-1), in the shape the service answers a ping with, for RightKit's door.
	alive := serviceIdentity()
	alive["at"] = now()
	_ = writeJSON(p("state", "broker.alive"), alive)
	logLine("broker", fmt.Sprintf("up pid=%d jobs=%d", os.Getpid(), budgetNow()))
	for !stopping.Load() {
		if !dispatch(settle()) {
			time.Sleep(100 * time.Millisecond)
		}
	}
	// Jobs in hand keep running in their runners and write their own results.
	logLine("broker", "down")
	return 0
}
