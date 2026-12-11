// Broker execution, workspace ownership, durable runner lifecycle and shared jobserver.
package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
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

// A package Cargo.lock gives a source is not the workspace's own: a registry's or a git repository's, the same wherever it is built.
var lockName = regexp.MustCompile(`(?m)^name = "([^"]+)"\r?\nversion = "[^"]+"\r?\nsource = `)

// seed gives a build folder that has compiled nothing yet the compiled crates another build folder holds, where the
// workspace's Cargo.lock names them: copies, with their times. Cargo's own fingerprints then decide which of them
// it uses, so a crate compiled for one workspace or app is not compiled again for the next (D4, D32). The lock file
// is the workspace folder's, or one folder below it (a Tauri app: the frontend's folder, with src-tauri in it).
// Everything comes from one folder: the same crate compiled in two folders is not the same file (the compiler
// writes the folder into it), and a crate fits only the build of its dependencies it was compiled against.
func seed(release, cwd string) {
	names := map[string]bool{}
	below, _ := filepath.Glob(filepath.Join(cwd, "*", "Cargo.lock"))
	for _, lock := range append(below, filepath.Join(cwd, "Cargo.lock")) {
		for _, m := range lockName.FindAllStringSubmatch(readText(lock), -1) {
			names[strings.ReplaceAll(m[1], "-", "_")] = true
		}
	}
	// What of another folder the workspace's lock file names, as (area, name). Until Cargo 1.100 a folder held
	// every crate's files side by side, named crate-hash, in deps, build and .fingerprint. Since 1.100 each
	// package has a folder of its own, build/<package>, with everything of it inside.
	wanted := func(other string) (out [][2]string) {
		for _, area := range either(isDir(filepath.Join(other, ".fingerprint")), []string{".fingerprint", "build", "deps"}, []string{"build"}) {
			entries, _ := os.ReadDir(filepath.Join(other, area))
			for _, e := range entries {
				name := strings.ReplaceAll(e.Name(), "-", "_")
				i := strings.LastIndex(name, "_")
				if (e.IsDir() && names[name]) || (i > 0 && (names[name[:i]] || names[strings.TrimPrefix(name[:i], "lib")])) {
					out = append(out, [2]string{area, e.Name()})
				}
			}
		}
		return out
	}
	// The folders of the gate's jobs that are running now. One is copied from only while Cargo's lock there can be
	// taken: between two of its steps. A job's tests compile nothing (G11), so its folder is not counted then.
	inUse := map[string]bool{}
	for _, job := range runningJobs() {
		if truthy(job["_unreadable"]) {
			return
		}
		inUse[held(job)] = true
	}
	others, _ := filepath.Glob(p("builds", "*", "target", "*", "release"))
	// The folder that holds the most of the crates: counted where the compiled crates are, one entry each.
	most := func(other string) (n int) {
		for _, it := range wanted(other) {
			if it[0] == either(isDir(filepath.Join(other, ".fingerprint")), "deps", "build") {
				n++
			}
		}
		return n
	}
	sort.SliceStable(others, func(a, b int) bool { return most(others[a]) > most(others[b]) })
	for _, other := range either(hasCompiled(release), nil, others) {
		ws := filepath.Dir(other)
		if other == release || !hasCompiled(other) {
			continue
		}
		// Cargo writing there now for a job of the gate's (a step of the job it is copied from) is waited for, two
		// minutes at most, rather than the folder passed over for a cold build (O1). A Cargo of no job's is not.
		done, free, locks := cargoLocked(other)
		ofAJob := inUse[filepath.Base(filepath.Dir(filepath.Dir(ws)))+"\x00"+filepath.Base(ws)]
		for wait := time.Now().Add(2 * time.Minute); !free && ofAJob && time.Now().Before(wait); done, free, locks = cargoLocked(other) {
			time.Sleep(200 * time.Millisecond)
		}
		if !free || (!locks && ofAJob) {
			continue // not from a folder Cargo is writing to now, nor from a running job's whose Cargo could not be held off
		}
		// A few at once (O6, 11 December): one after another, a large app's registry crates took most of a minute.
		items, work, wg := wanted(other), make(chan [2]string), sync.WaitGroup{}
		for n := 0; n < min(4, max(1, len(items))); n++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for it := range work {
					_ = copyTree(filepath.Join(other, it[0], it[1]), filepath.Join(release, it[0], it[1]))
				}
			}()
		}
		for _, it := range items {
			work <- it
		}
		close(work)
		wg.Wait()
		done()
		return // the one that holds the most of what the workspace needs, and only that one
	}
}

// hasCompiled says whether Cargo has compiled anything in a build folder's profile folder: its fingerprints are
// there, in .fingerprint until Cargo 1.100 and in build/<package>/<hash>/fingerprint since.
func hasCompiled(release string) bool {
	found, _ := filepath.Glob(filepath.Join(release, "build", "*", "*", "fingerprint"))
	return isDir(filepath.Join(release, ".fingerprint")) || len(found) > 0
}

// cargoLocked takes, as Cargo takes them, the locks Cargo keeps in a build folder (their names have changed between
// Cargo's versions: those there are taken), so a Cargo that starts there meanwhile waits. false: Cargo holds one now.
// The last answer says whether there was any lock to take.
func cargoLocked(release string) (func(), bool, bool) {
	var held []func()
	done := func() {
		for _, f := range held {
			f()
		}
	}
	for _, name := range []string{".cargo-lock", ".cargo-build-lock", ".cargo-artifact-lock"} {
		if path := filepath.Join(release, name); isFile(path) {
			f, ok := lockAsCargo(path)
			if !ok {
				done()
				return nil, false, true
			}
			held = append(held, f)
		}
	}
	return done, true, len(held) > 0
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
	// Each workspace has its own copy of the commit and its own fixed
	// target folder, so two workspaces of one repository build side by side.
	base := p("builds", rkey, "ws", wsID)
	src := filepath.Join(base, "src")
	target := p("builds", rkey, "target", wsID)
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
	rewritten, known, err := syncCopy(repo, sha, src, filepath.Join(base, "index"), setupKeep(repo, sha, ws.Setup, filepath.Join(base, "setup", wsID), ws.Dir, "workspace:"+wsID))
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
	seed(filepath.Join(target, "release"), cwd)

	tokens := os.Getenv("GATE_TOKENS")
	budget := cargoBudget(tokens != "")
	jobs := strconv.Itoa(budget["jobs"].(int))
	env := stepEnv(cfg.Env).with(
		"CARGO_TARGET_DIR", target, "CARGO_BUILD_JOBS", jobs, "GATE_JOBS", jobs,
		"GATE_COMMIT", sha, "GATE_WORKSPACE", wsID, "GATE_TARGET_DIR", target,
		"GATE_HOME", home(), "CARGO_TERM_COLOR", "never")
	if tokens != "" {
		// Cargo runs one compiler of its own and one more for each token in this job's pool.
		env["CARGO_MAKEFLAGS"] = "--jobserver-auth=" + tokens
	}
	wrapper := standinPath()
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
			env.with("GATE_LANE", "setup"), jobDir, ws.TimeoutS, "workspace:"+wsID, cfg.context(ws.Dir), notePid,
			func() string { return setupCopyProblem(repo, sha, src, filepath.Join(base, "index")) })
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
		delete(testEnv, "CARGO_MAKEFLAGS")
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
			if step.Class == "b" || step.Class == "build" { // its folder holds what that step compiled (O1)
				markCompiled(str(job, "id"))
			}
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
			if why := sealedSigner(step); why != "" {
				entry["status"], entry["reason"], entry["tail"] = "fail", "not-the-sealed-signer", why
				report = append(report, entry)
				failed = true
				continue
			}
			bound := setLease(lease, job, step)
			if bound != nil { // written with the step's root, before anything it starts may compile
				bound["target"] = target
			}
			code, seconds, timedOut := runLogged(step.Cmd, len(step.Signs) > 0, cwd, env, logPath, float64(ws.TimeoutS), func(pid int) {
				if bound != nil {
					bound["root"] = pid
					_ = writeJSON(p("leases", lease), bound)
				}
				if notePid != nil {
					notePid(pid)
				}
			})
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
				cachePut(step.Key, step.Class, ws.ID, sha, str(job, "id"), seconds, step.Cmd, step.Inputs, step.Extra)
				entry["status"] = "pass"
				if step.Class == "b" || step.Class == "build" { // what its repository's other first builds wait for (O1)
					markCompiled(str(job, "id"))
				}
			} else {
				failed = true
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

// markCompiled says, once, when a job's first compile step passed (O1).
func markCompiled(id string) {
	if f, err := os.OpenFile(p("jobs", id, "compiled"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644); err == nil {
		_ = f.Close()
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

// testsRunning settles test runs whose runner died, and returns the
// workspaces whose tests are still running.
func testsRunning() map[string]bool {
	ids, err := scanLane("testing")
	if err != nil {
		return map[string]bool{"": true}
	}
	busy := map[string]bool{}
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
					busy[""] = true
				}
				return
			}
			if !acquired {
				busy[held(marker)] = true
				return
			}
			if !isFile(p("jobs", id, "result.json")) {
				if pid := stepGroup(marker); pid > 0 {
					endGroup(pid)
				}
				if !finishJob(marker, M{"status": "interrupted", "steps": []M{}, "reason": "the runner stopped while this job's tests were running"}, marker["started"]) {
					busy[held(marker)] = true
					return
				}
			}
			remove(path)
		}(id)
	}
	return busy
}

// nextJob is the oldest queued job whose workspace is free. A job whose
// workspace is busy does not hold up the jobs behind it.
func nextJob(running []M) string {
	busy, building := testsRunning(), map[string]bool{}
	for _, job := range running {
		// A job building its repository's crates for the first time holds up the repository's other first builds
		// only until its first compile step has passed: from then they take what it compiled (O1, 11 December: they
		// waited for its whole job, its tests included, with most cores idle).
		busy[held(job)] = true
		building[str(job, "repo_key")] = building[str(job, "repo_key")] || !isFile(p("jobs", str(job, "id"), "compiled"))
		busy[""] = busy[""] || truthy(job["_unreadable"])
	}
	if busy[""] {
		return ""
	}
	// A build folder that has compiled, and no job uses now. Looked for only when a first build asks (O3, 11
	// December: every pass globbed every build folder, 7% of a core with nothing queued).
	idle := sync.OnceValue(func() bool {
		warm, _ := filepath.Glob(p("builds", "*", "target", "*", "release"))
		return slices.ContainsFunc(warm, func(dir string) bool {
			ws := filepath.Dir(dir)
			return hasCompiled(dir) && !busy[filepath.Base(filepath.Dir(filepath.Dir(ws)))+"\x00"+filepath.Base(ws)]
		})
	})
	for _, id := range namesIn(p("queue"), ".json") {
		path := p("queue", id+".json")
		job := readJSON(path)
		rkey := str(job, "repo_key")
		// A workspace's first build, when it takes crates from a registry, waits while a job of its repository
		// builds and no build folder on the machine is free to copy from. It then starts with what that job
		// compiled (seed): the crates they share are compiled once. From its second build on it runs beside the others.
		first := building[rkey] && truthy(job["shares_crates"]) && !isFile(lastBuiltFile(rkey, str(job, "workspace"))) && !idle()
		if job != nil && rkey != "" && (busy[held(job)] || first) {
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

func dispatchJob(path, tokens string) {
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
		gone, err = spawnDetached([]string{self, "_runner", jobID}, append(os.Environ(), "GATE_TOKENS="+tokens))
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

// One dispatcher for resident and one-shot operation. No CI-only scheduling rules.
// The allowance is a sum the broker keeps: a running job has one compiler of its
// own and the tokens the broker put in its pool, never more than the budget
// together (D41). A job that ends, however it ends, is no longer counted.
type scheduler struct {
	budget int
	pools  map[string]*jobPool
	held   M // job: the tokens the broker gave it and has not taken back
	turn   int
	back   chan string        // a token claimed from this job has come back
	asked  string             // the job a token is being claimed from
	began  map[string]float64 // job: memory in use when it was started, MB
}

func newScheduler() *scheduler {
	held := readJSON(p("state", "grants.json"))
	return &scheduler{budget: budgetNow(), pools: map[string]*jobPool{}, held: either(held == nil, M{}, held), back: make(chan string, 64),
		began: map[string]float64{}}
}

// share counts what the running jobs hold, after taking back every token
// that lies unused, and answers what is free.
func (s *scheduler) share(running []M) int {
	live := map[string]bool{}
	for _, job := range running {
		id := str(job, "id")
		live[id] = true
		if _, known := s.pools[id]; !known { // running since before this broker started
			s.pools[id], _ = openPool(id, false)
			if _, counted := s.held[id]; s.pools[id] == nil || !counted {
				s.held[id] = either(s.pools[id] == nil, float64(s.budget-1), 0) // no pool: its cargo counts for itself, to the whole budget
			}
		}
	}
	free := s.budget
	for id := range s.held {
		if !live[id] {
			if s.pools[id] != nil {
				s.pools[id].close()
			}
			delete(s.pools, id)
			delete(s.held, id)
			delete(s.began, id)
			s.asked = either(s.asked == id, "", s.asked)
			continue
		}
		n, _ := num(s.held, id)
		if s.pools[id] != nil {
			n -= float64(s.pools[id].idle(int(n)))
		}
		s.held[id] = n
		free -= 1 + int(n)
	}
	return free
}

// roomFor: may the queued job start beside those running? What it needs (memoryNeed) must fit in the memory free
// less what each running job may still take: its need, less what memory in use has grown since it started (all of
// its need when that is not known). A fifth of the memory stays free above that. Two first builds started a moment
// apart are not both admitted on memory neither has used yet. It only ever delays a start: a job alone runs.
func (s *scheduler) roomFor(q string, running []M) bool {
	total, free, ok := memoryNow()
	if !ok {
		return true
	}
	job := readJSON(q)
	left := free - memoryNeed(str(job, "repo_key"), str(job, "workspace"), total)
	for _, r := range running {
		start, known := s.began[str(r, "id")]
		left -= max(0, memoryNeed(str(r, "repo_key"), str(r, "workspace"), total)-either(known, max(0, total-free-start), 0))
	}
	return left >= memoryFloor*total
}

func (s *scheduler) dispatch(running []M) bool {
	was := digestOf(s.held)
	for ; len(s.back) > 0; s.asked = "" { // a token claimed from a job is the broker's again
		id := <-s.back
		n, _ := num(s.held, id)
		s.held[id] = max(n-1, 0)
	}
	free, started := s.share(running), false
	q := nextJob(running) // asked at every pass: it also settles a test runner that died, when there is no room too
	if q != "" && free > 0 && (len(running) == 0 || s.roomFor(q, running)) {
		id := strings.TrimSuffix(filepath.Base(q), ".json")
		if total, free, ok := memoryNow(); ok {
			s.began[id] = total - free
		}
		pool, auth := openPool(id, true)
		if pool != nil || len(running) == 0 {
			s.pools[id], s.held[id] = pool, either(pool == nil, float64(s.budget-1), 0)
			free -= 1 + int(s.held[id].(float64))
			dispatchJob(q, auth)
			started, q = true, ""
		}
	}
	// A job waits and every place is in use: the next token to come back to a job that holds some is kept for it.
	for id, pool := range s.pools {
		if n, _ := num(s.held, id); q != "" && free <= 0 && s.asked == "" && pool != nil && n > 0 {
			s.asked = id
			pool.claim(id, s.back)
		}
	}
	// What is free goes to the running jobs in turn, less a place for a job that waits; unused, it is taken back at the next pass.
	ids := []string{}
	for id, pool := range s.pools {
		if pool != nil {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for keep := either(q != "", 1, 0); free > keep && len(ids) > 0; free-- {
		id := ids[s.turn%len(ids)]
		s.turn++
		n, _ := num(s.held, id)
		s.pools[id].give(1)
		s.held[id] = n + 1
	}
	if digestOf(s.held) != was {
		_ = writeJSON(p("state", "grants.json"), s.held)
	}
	return started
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
	_ = writeJSON(p("state", "broker.alive"), M{"pid": os.Getpid(), "at": now()})
	logLine("broker", fmt.Sprintf("up pid=%d budget=%d", os.Getpid(), budgetNow()))
	scheduler := newScheduler()
	for !stopping.Load() {
		if !scheduler.dispatch(settle()) {
			select { // a token given back wakes the broker at once (O2)
			case id := <-scheduler.back:
				scheduler.back <- id
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	// Jobs in hand keep running in their runners and write their own results.
	logLine("broker", "down")
	return 0
}
