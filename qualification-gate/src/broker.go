// Broker execution, workspace ownership, durable runner lifecycle and shared jobserver.
package main

import (
	"debug/buildinfo"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	// A missing door must fail closed when a child tries to compile, including an opaque check script.
	// Direct Go QA deliberately uses its own environment without -toolexec after preflight has passed.
	flags := "-p=" + jobs + " -parallel=" + jobs + " -toolexec=" + gotoolInstalled()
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
		if cancelAsked() || endOnStop && stopping.Load() {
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

func identitiesFile() string { return sharedPath("local-identities.json") }

// Under the compile lock and deadline, reject duplicate live Cargo identities and retire old ones (cargo#12516, #17312).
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

// rustc quotes spaces in dep-info prerequisites. Split before converting Windows separators.
var depWord = regexp.MustCompile(`(?:\\ |[^ \t\r\n])+`)
var depDrive = regexp.MustCompile(`^[A-Za-z]:[\\/]`)

func depPath(s string) string {
	if depDrive.MatchString(s) {
		s = strings.ReplaceAll(s, `\`, "/")
	}
	return path.Clean(filepath.ToSlash(s))
}

// unitReads: does a unit's dep-info (*.d) name a file under dir? known is false when no dep-info of the unit could
// be read with an absolute source path in it: then whose unit it is cannot be told.
func unitReads(unit, dir string) (reads, known bool) {
	prefix := depPath(dir) + "/"
	_ = filepath.WalkDir(unit, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".d") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		// Outputs, phony targets and env-dep comments are not evidence about the source.
		text := strings.NewReplacer("\\\r\n", " ", "\\\n", " ").Replace(string(raw))
		for _, line := range strings.Split(text, "\n") {
			_, deps, ok := strings.Cut(line, ": ")
			if !ok || strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			for _, word := range depWord.FindAllString(deps, -1) {
				src := depPath(strings.ReplaceAll(word, `\ `, " "))
				if !strings.HasPrefix(src, "/") && !depDrive.MatchString(src) {
					continue
				}
				known = true
				if strings.HasPrefix(src, prefix) {
					reads = true
					return filepath.SkipAll
				}
			}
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

// Mark the outputs while trim is excluded. A job stopped while waiting
// must return before creating a folder, syncing sources or starting setup.
func markWorkspaceUsed(job M, base, target string) string {
	retention := &OsLock{path: workspaceRetentionLock()}
	if why := takeJobLock(retention, job, "the workspace retention lock", 100*time.Millisecond); why != "" {
		return why
	}
	defer retention.release()
	_ = os.MkdirAll(target, 0o755)
	used(filepath.Join(target, ".gate-last-built.json"), base)
	return ""
}

// execute runs one job. giveBack returns the broker to the next job; it is
// called before the job's tests run.
func execute(job M, jobDir string, notePid registerStep, giveBack func()) M {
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
	if err := cfg.checkContext(to, []string{wsID}); err != nil {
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
	// Take the trim lock before marking the folder in use, including jobs started during trim (9c854ca, 1.4).
	// Matches trim.go's lock order (workspace retention before shared build retention).
	if why := markWorkspaceUsed(job, base, target); why != "" {
		return refuse(why)
	}
	if ws.Kind != "node" && ws.Kind != "go" {
		pin, why := pinSharedBuild(job)
		if why != "" {
			return refuse(why)
		}
		defer pin.release()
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
		env = env.with("GOENV", "off", "GOWORK", "off", "GOPROXY", "off", "CGO_ENABLED", "0")
		if why := gotoolUsable(); why != "" {
			return refuse(why)
		}
		if why := goReady(ws, cwd, env, capFor(job, ws)); why != "" {
			return refuse(why)
		}
	}
	wrapper := standinPath()
	if ws.Kind == "node" && (wrapper == "" || !isDir(nativeDir())) {
		return refuse("node capability needs the compiler stand-ins installed: hidden Rust or native compilation must be refused")
	}
	if wrapper != "" {
		env["RUSTC_WRAPPER"], env["RUSTDOC"] = wrapper, wrapper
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
			env.with("GATE_LANE", "setup"), jobDir, func() float64 { return capFor(job, ws) }, "workspace:"+wsID, cfg.workspaceContext(ws), notePid,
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
		if !compiles || failed || ws.Kind == "node" {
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
		if ws.Kind == "go" {
			report = append(report, runSteps(job, built, false, cwd, env, jobDir, ws, sha, target, base, src, notePid)...)
			return
		}
		clearUnfinished()
		if why := localIdentities(env.with("GATE_LANE", "setup"), cargoRoots(repo, sha, src, ws.Dir), func() float64 { return capFor(job, ws) }); why != "" {
			report = append(report, M{"name": "identity", "status": "fail", "reason": "local-identity", "tail": why})
			failed = true
		}
		report = append(report, runSteps(job, built, failed, cwd, env, jobDir, ws, sha, target, base, src, notePid)...)
	}()
	close(stopSample)
	if stats := <-sampleStats; stats != nil {
		maps.Copy(budget, stats)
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
	if !failed && slices.ContainsFunc(tests, func(step planStep) bool { return step.Run }) {
		id := str(job, "id")
		marker := M{"id": id, "repo": repo, "repo_key": rkey, "commit": sha, "workspace": wsID, "to": to, "started": now(), "runner_pid": os.Getpid()}
		// Retain the compile lane if the test lane cannot record this job (9c854ca, 1.7).
		if writeJSON(testingPath(id), marker) == nil {
			notePid = recordStep(testingPath(id), marker)
			giveBack()
		}
		// G11, D41. Tests share the thread budget and have no compile lease.
		testEnv := env.with("GATE_LANE", "test", "RUST_TEST_THREADS", either(env["RUST_TEST_THREADS"] != "", env["RUST_TEST_THREADS"], jobs))
		delete(testEnv, "GATE_LEASE")
		report = append(report, runSteps(job, tests, false, cwd, testEnv, jobDir, ws, sha, target, base, src, notePid)...)
	} else {
		report = append(report, runSteps(job, tests, failed, cwd, env, jobDir, ws, sha, target, base, src, nil)...)
	}
	for _, entry := range report {
		failed = failed || entry["status"] == "fail"
	}
	return M{"status": either(failed, "fail", "pass"), "steps": report, "budget": budget, "target": target, "snapshot": src,
		"steps_from": source, "standin": wrapper != "", "toolchain": digestOf(cfg.workspaceContext(ws))}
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

// After observing the producer queue, stage verified, passed SHA-256 inputs read-only with the
// rightkit.gate-inputs/1 manifest. Refuse committed staging paths, links and junctions.
func stageInputs(repo, sha string, cfg *Config, ws *Workspace, cwd, rkey string, left func() float64) ([]inputRef, string) {
	if left() <= 0 { // never staged after the request's time is over (G16, reviewer O24)
		return nil, "inputs: the request's deadline has passed: nothing was staged"
	}
	for _, in := range ws.Inputs { // the broker starts this job only after them (nextJob): one still queued is a fault
		if jobPending(rkey, in.Workspace, sha) {
			return nil, "inputs: a job of " + in.Workspace + " for this commit is still queued: its outputs are not yet stored"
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

func runSteps(job M, steps []planStep, failed bool, cwd string, env Env, jobDir string,
	ws *Workspace, sha, target, base, src string, notePid registerStep) []M {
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
			// O4. The gate leaves the target untouched between steps so the previous listing is the next baseline.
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
			bound := setLease(lease, job, step)
			if bound != nil { // written with the step's root, before anything it starts may compile
				bound["target"], bound["build_dir"] = target, buildDir()
			}
			var argv []string
			if ws.Kind == "go" {
				dest := filepath.Join(target, step.Outputs[0])
				if err := os.Remove(dest); err != nil && !os.IsNotExist(err) {
					entry["status"], entry["reason"], failed = "fail", err.Error(), true
					report = append(report, entry)
					continue
				}
				argv = []string{"go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false", "-o", dest, "."}
				entry["argv"] = argv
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
				code, seconds, timedOut, handled = runTestExes(step.Cmd, cwd, target, env, logPath, capFor(job, ws), notePid)
			}
			if !handled {
				code, seconds, timedOut = runLogged(runCmd, len(step.Signs) > 0, cwd, env, logPath, capFor(job, ws), bindStep(lease, bound, notePid), argv...)
			}
			remove(activePath)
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
			if ok && ws.Kind == "go" {
				if _, err := buildinfo.ReadFile(filepath.Join(target, step.Outputs[0])); err != nil {
					ok, problem = false, "missing Go executable: "+err.Error()
				}
			}
			if ok && keep {
				problem = keepTestExes(built, target, cwd, logPath, env, func() float64 { return capFor(job, ws) }, bindStep(lease, bound, notePid))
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
				noteUnfinished()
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
	ended := now()
	result["ended"] = ended
	result["gate_commit"] = gateCommit()
	addTiming(job, result, ended)
	keepInterruptedStep(id, result)
	if str(result, "status") == "cancelled" {
		if pid, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(readText(p("jobs", id, "cancel")), "pid="))); err == nil {
			result["cancelled_by_pid"] = pid
		}
	}
	readyMu.Lock()
	delete(readyAt, id)
	readyMu.Unlock()
	written := writeJSON(p("jobs", id, "result.json"), result) == nil
	logLine("broker", fmt.Sprintf("end %s %s", id, str(result, "status")))
	return written
}

// addTiming divides a job's time: queue wait (necessary), ready-but-idle time, and what no step accounts for.
func addTiming(job, result M, ended float64) {
	queued, idle := 0.0, 0.0
	if created, ok := num(job, "created"); ok {
		if started, ok := num(result, "started"); ok {
			if ready, ok := num(job, "ready_at"); ok && ready >= created && ready <= started {
				idle = started - ready
			}
			queued = max(0, started-created-idle)
			worked := 0.0
			for _, s := range stepList(result["steps"]) {
				w, _ := num(s, "seconds")
				worked += w
			}
			result["unattributed_seconds"] = round3(max(0, ended-started-worked))
		} else {
			queued = max(0, ended-created)
		}
	}
	result["queued_seconds"], result["idle_seconds"] = round3(queued), round3(idle)
}

func stepList(v any) []M {
	switch x := v.(type) {
	case []M:
		return x
	case []any:
		var out []M
		for _, e := range x {
			if m, ok := e.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

// keepInterruptedStep names the step that was running when an interrupted job's runner died, with its last output.
func keepInterruptedStep(id string, result M) {
	if str(result, "status") != "interrupted" || len(stepList(result["steps"])) > 0 {
		return
	}
	if a := readJSON(p("jobs", id, "active.json")); str(a, "name") != "" {
		result["steps"] = []M{{"name": a["name"], "cmd": a["cmd"], "key": a["key"], "log": a["log"],
			"status": "interrupted", "tail": logTail(str(a, "log"))}}
		remove(p("jobs", id, "active.json"))
	}
}

func sampleHostMetrics(path string, stop <-chan struct{}, out chan<- M) {
	f, _ := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if f != nil {
		defer f.Close()
	}
	samples, minFree, peakUsed, firstUsed := 0, -1.0, 0.0, 0.0
	loads, lastLoad, peakLoad := 0, 0.0, 0.0
	record := func() {
		if l, ok := cpuLoad(); ok {
			loads, lastLoad, peakLoad = loads+1, l, max(peakLoad, l)
			if f != nil {
				_, _ = fmt.Fprintf(f, "{\"ts\":%.3f,\"cpu_load\":%.2f}\n", now(), l)
			}
		}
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
			stats := either(samples == 0, M(nil), M{"samples": samples, "min_mem_free_mb": round3(minFree), "peak_mem_used_mb": round3(peakUsed),
				"grew_mb": round3(max(0, peakUsed-firstUsed))})
			if stats != nil && loads > 0 {
				stats["cpu_load"], stats["peak_cpu_load"] = round3(lastLoad), round3(peakLoad)
			}
			out <- stats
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
	notePid := recordStep(runningFile(jobID), state)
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
		prevReason := str(result, "reason")
		result["reason"] = "cancelled by name while it was running; the step in progress was stopped"
		if strings.Contains(prevReason, "waited for") { // cancelled at a lock, before any step ran
			result["reason"] = "cancelled by name while it was running: " + strings.TrimPrefix(prevReason, "cancelled by name while it ") + " before any step"
		}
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

func recordStep(path string, state M) registerStep {
	return func(pid int) error {
		boot, start := bootID(), leaderStart(pid)
		if runtime.GOOS == "linux" && (boot == "" || !strings.HasPrefix(start, "ticks:")) {
			return fmt.Errorf("cannot establish step identity for %d", pid)
		}
		state["step_pid"], state["boot"], state["leader_start"] = pid, boot, start
		return writeJSON(path, state)
	}
}

// Only recover a group on this boot when the leader is gone or its recorded start still matches.
func stepGroup(state M) int {
	pid, _ := num(state, "step_pid")
	ours := func() bool {
		at := leaderStart(int(pid))
		current, _, _ := strings.Cut(at, "|")
		recorded, _, _ := strings.Cut(str(state, "leader_start"), "|")
		return recorded != "" && (current == recorded || at == "" && leaderGone(int(pid)))
	}
	return either(pid > 1 && str(state, "boot") != "" && str(state, "boot") == bootID() && groupAlive(int(pid)) && ours(), int(pid), 0)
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
				noteUnfinished()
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

// RR-03. Select the oldest eligible job. Skip workspaces or conflicting checkouts
// held by tests without blocking jobs behind them.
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

// Move from queued to running without leaving a gap or reviving a cancelled job.
func claim(path, jobID string, state M) bool {
	if writeJSON(runningFile(jobID), state) != nil {
		return false
	} else if !remove(path) {
		remove(runningFile(jobID))
		return false
	}
	return true
}

// readyAt is when a queued job could first have started, so its wait can be told from time spent ready and idle.
var (
	readyAt = map[string]float64{}
	readyMu sync.Mutex
)

func dispatchJob(path string) {
	jobID := strings.TrimSuffix(filepath.Base(path), ".json")
	job := jobFile(path, jobID)
	jobDir := p("jobs", jobID)
	readyMu.Lock()
	ready, ok := readyAt[jobID]
	delete(readyAt, jobID)
	readyMu.Unlock()
	if ok {
		job["ready_at"] = ready
	}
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
	// O2. Continue dispatching while the runner starts and fail it within the 20 seconds allowed by settle.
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

// Dell review 1.8. Under the job lock, quarantine unreadable records older than
// a minute and mark unfinished jobs interrupted so they stop blocking every workspace.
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
			noteUnfinished()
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

// RR-03/B2. A lone build may start. Beside tests, keep 20% free after the predicted peak.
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
	if q == "" {
		return false
	}
	readyMu.Lock()
	if id := strings.TrimSuffix(filepath.Base(q), ".json"); readyAt[id] == 0 {
		readyAt[id] = now()
	}
	readyMu.Unlock()
	if !roomFor(q) {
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
