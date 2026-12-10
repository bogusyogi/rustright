// Broker execution, workspace ownership, durable runner lifecycle and shared jobserver.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// Each running job has its own state file and its own lock.
func runLock(id string) string     { return p("jobs", id, "run.lock") }
func runningFile(id string) string { return p("state", "running", id+".json") }

// runningJobs is every job a runner has, or is about to have.
func runningJobs() []M {
	out := []M{}
	for _, id := range namesIn(p("state", "running"), ".json") {
		if state := readJSON(runningFile(id)); state != nil {
			out = append(out, state)
		}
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

// cargoProducts is the names of the targets the workspace in dir builds, as
// productName gives them, from cargo metadata; none where it cannot say.
func cargoProducts(dir string, env Env) map[string]bool {
	c := exec.Command("cargo", "metadata", "--no-deps", "--offline", "--format-version", "1")
	c.Dir, c.Env = dir, env.list()
	quiet(c)
	out, _ := c.Output()
	var meta struct {
		Packages []struct{ Targets []struct{ Name string } }
	}
	names := map[string]bool{}
	if json.Unmarshal(out, &meta) == nil {
		for _, pkg := range meta.Packages {
			for _, t := range pkg.Targets {
				names[productName(t.Name)], names["lib"+productName(t.Name)] = true, true
			}
		}
	}
	return names
}

// productName is a file's name without its extensions, with - read as _.
func productName(path string) string {
	name, _, _ := strings.Cut(filepath.Base(path), ".")
	return strings.ReplaceAll(name, "-", "_")
}

// copyOutputs returns a problem, or "" when every declared output was stored.
// An output this step did not write is stored only if it is one of the
// commit's own Cargo products, which Cargo leaves as they are when nothing in
// them changed: anything else was left by an earlier commit. A named output
// of that kind fails the step; inside a declared folder it is left out.
func copyOutputs(target string, step planStep, since time.Time, products func() map[string]bool) string {
	if len(step.Outputs) == 0 {
		return ""
	}
	destRoot := p("artifacts", step.Key)
	_ = os.RemoveAll(destRoot) // never mix a new output with what was there
	remove(sumsFile(step.Key))
	for _, rel := range step.Outputs {
		src := filepath.Join(target, filepath.FromSlash(rel))
		dest := filepath.Join(destRoot, filepath.FromSlash(rel))
		left := func(path string) bool {
			info, err := os.Stat(path)
			return err == nil && info.ModTime().Before(since.Truncate(time.Second)) && !products()[productName(path)]
		}
		var err error
		switch {
		case isDir(src):
			if err = copyTree(src, dest); err == nil {
				err = filepath.Walk(src, func(path string, info os.FileInfo, werr error) error {
					if rel, _ := filepath.Rel(src, path); werr == nil && !info.IsDir() && left(path) {
						return os.Remove(filepath.Join(dest, rel))
					}
					return werr
				})
			}
		case left(src):
			return "declared output " + rel + " was not written by this step and is not a product of this commit: it is left from an earlier build"
		case isFile(src):
			err = copyFile(src, dest)
		default:
			return "declared output is missing: " + rel
		}
		if err != nil {
			return fmt.Sprintf("could not store output %s: %v", rel, err)
		}
	}
	sums, err := fileEvidence(destRoot, true)
	if err != nil {
		return "could not read declared outputs"
	}
	if err := writeJSON(sumsFile(step.Key), sums); err != nil {
		return err.Error()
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
	if kind, err := gitLine(repo, "cat-file", "-t", sha); !isDir(repo) || err != nil || kind != "commit" {
		return refuse("the commit is not in that repository")
	}
	if _, err := signingKey(); err != nil && (enrolled() || str(job, "nonce") != "") {
		return refuse("no-receipt-key: a signed receipt was asked for, or this machine is enrolled, and its key cannot be used: " + err.Error())
	}
	if !ownsTrees() {
		return refuse("no-process-ownership: this system gives the gate no Job Object, so nothing could end what a step starts")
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
	target := ws.folder(rkey)
	_ = os.MkdirAll(target, 0o755)
	// A new commit gives the build a new GATE_COMMIT and a new HEAD in the
	// copy's git folder: what reads either rebuilds, and the audit expects it.
	moved := strings.TrimSpace(readText(filepath.Join(src, ".git", "HEAD"))) != sha
	rewritten, known, err := syncCopy(repo, sha, src, filepath.Join(base, "index"), setupKeep(repo, sha, ws.Setup, filepath.Join(base, "setup", wsID), ws.Dir, cfg.setupID("workspace:"+wsID, ws.Dir)))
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
	held := &OsLock{path: target + ".lock"} // one job at a time in a target folder, which workspaces may share
	for !held.acquire() {
		time.Sleep(time.Second)
	}
	defer held.release()
	steps, err := workspacePlan(repo, sha, cfg, ws, to, true, true)
	if err != nil {
		return failNow("could not read the workspace's inputs: " + err.Error())
	}

	tokens := os.Getenv("GATE_TOKENS")
	budget := cargoBudget(tokens != "")
	jobs := strconv.Itoa(budget["jobs"].(int))
	env := stepEnv(cfg.Env).with(
		"CARGO_TARGET_DIR", target, "CARGO_BUILD_JOBS", jobs, "GATE_JOBS", jobs,
		"GATE_COMMIT", sha, "GATE_WORKSPACE", wsID, "GATE_TARGET_DIR", target,
		"GATE_HOME", home(), "CARGO_TERM_COLOR", "never")
	if tokens != "" {
		// Every compiler this job starts draws from the one pool all
		// running jobs share.
		env["CARGO_MAKEFLAGS"] = "--jobserver-auth=" + tokens
	}
	wrapper := standinPath()
	if wrapper != "" {
		env["RUSTC_WRAPPER"], env["RUSTDOC"] = wrapper, wrapper
	}
	report, failed := []M{}, false
	anyRun := false
	for _, step := range steps {
		anyRun = anyRun || step.Run
	}
	if anyRun {
		var ok bool
		report, ok = setupRun(repo, sha, ws.Setup, cwd, filepath.Join(base, "setup", wsID),
			env.with("GATE_LANE", "setup"), jobDir, ws.TimeoutS, cfg.setupID("workspace:"+wsID, ws.Dir), notePid)
		failed = !ok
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
	func() {
		defer endLease(lease)
		report = append(report, runSteps(job, built, failed, cwd, env, jobDir, ws, sha, target, base, src, notePid)...)
	}()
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
		if writeJSON(testingPath(id), marker) == nil {
			giveBack()
		}
		testEnv := env.with("GATE_LANE", "test")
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
	var known map[string]bool
	products := func() map[string]bool { // the commit's own Cargo targets, asked once
		if known == nil {
			known = cargoProducts(cwd, env)
		}
		return known
	}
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
			stored := readJSON(cachePath(step.Key)) // the job and the gate that passed it, kept across gate versions (test 4d)
			entry["status"], entry["passed_in"], entry["passed_by"] = "cached", str(stored, "job"), str(stored, "gate")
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
				marker := filepath.Join(target, ws.record())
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
			want, lease := expected(base, ws, step), env["GATE_LEASE"]
			if why := sealedSigner(step); why != "" {
				entry["status"], entry["reason"], entry["tail"] = "fail", "not-the-sealed-signer", why
				report = append(report, entry)
				failed = true
				continue
			}
			bound := setLease(lease, job, step, src, want)
			if bound != nil { // written with the step's root, before anything it starts may compile
				bound["target"] = target
			}
			var pre M // in a folder workspaces share, each records only what its own steps wrote
			if ws.Target != "" {
				pre, _ = fileEvidence(target, false)
			}
			began := time.Now()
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
			found, surprise := auditReview(base, src, ws, step, want, logPath, lease, ok, str(job, "id"))
			if found != nil {
				entry["cache"] = found
			}
			if surprise != "" {
				ok, problem = false, surprise
				entry["reason"] = "unexpected-rebuild"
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
				problem = copyOutputs(target, step, began, products)
				ok = problem == ""
			}
			if ok && step.Class != "test" {
				last := readJSON(filepath.Join(target, ws.record()))
				last = either(last == nil, M{}, last)
				last[step.Name] = step.Key
				files, err := fileEvidence(target, false)
				before, _ := last["files"].(M)
				owners, _ := last["owners"].(M)
				owners = either(owners == nil, M{}, owners)
				for rel, v := range files {
					switch {
					case pre != nil && reflect.DeepEqual(pre[rel], v) && before[rel] == nil: // there before the step: not this workspace's
						delete(files, rel)
					case !reflect.DeepEqual(before[rel], v): // what this step wrote is its own
						owners[rel] = step.Name
					}
				}
				for _, other := range steps { // a step whose output this one rewrote is no longer built here
					for _, out := range other.Outputs {
						for rel, v := range files {
							if other.Name != step.Name && (rel == out || strings.HasPrefix(rel, out+"/")) && !reflect.DeepEqual(before[rel], v) {
								delete(last, other.Name)
							}
						}
					}
				}
				if err == nil {
					last["files"], last["owners"] = files, owners
					err = writeJSON(filepath.Join(target, ws.record()), last)
				}
				if err != nil {
					ok, problem = false, "could not persist target pass: "+err.Error()
				}
			}
			if ok {
				cachePut(step.Key, step.Class, ws.ID, sha, str(job, "id"), seconds, step.Cmd, step.Inputs, step.Extra)
				entry["status"] = "pass"
			} else {
				failed = true
				entry["status"] = "fail"
				entry["exit"] = code
				entry["timed_out"] = timedOut
				entry["tail"] = either(problem != "", problem, logTail(logPath))
			}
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
				if strings.HasPrefix(str(step, "name"), "setup:") || str(step, "reason") == "unexpected-rebuild" {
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
	result["ended"] = now()
	if err := attest(job, result); err != nil {
		result["status"], result["outcome"], result["reason"] = "fail", "infrastructure", "the result could not be signed: "+err.Error()
	}
	written := writeJSON(p("jobs", id, "result.json"), result) == nil
	logLine("broker", fmt.Sprintf("end %s %s", id, str(result, "status")))
	return written
}

// A result is terminal only after the runner releases both locks.
func over(id string) bool {
	return isFile(p("jobs", id, "result.json")) && !lockHeld(runLock(id)) && !lockHeld(testsLock(id))
}

// jobFile reads a job's file. A missing or broken one is a job with only a name.
func jobFile(path, id string) M {
	job := readJSON(path)
	job = either(job == nil, M{}, job)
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

// testsRunning settles test runs whose runner died, and returns the
// workspaces whose tests are still running.
func testsRunning() map[string]bool {
	busy := map[string]bool{}
	for _, id := range namesIn(p("state", "testing"), ".json") {
		marker := readJSON(testingPath(id))
		if marker == nil {
			continue
		}
		if lockHeld(testsLock(id)) {
			busy[held(marker)] = true
			continue
		}
		if !isFile(p("jobs", id, "result.json")) {
			if pid := stepGroup(marker); pid > 0 {
				endGroup(pid)
			}
			if !finishJob(marker, M{"status": "interrupted", "steps": []M{}, "reason": "the runner stopped while this job's tests were running"}, marker["started"]) {
				busy[held(marker)] = true
				continue
			}
		}
		remove(testingPath(id))
	}
	return busy
}

// nextJob is the oldest queued job whose workspace is free. A job whose
// workspace is busy does not hold up the jobs behind it.
func nextJob(running []M) string {
	busy := testsRunning()
	for _, job := range running {
		busy[held(job)] = true
	}
	for _, id := range namesIn(p("queue"), ".json") {
		path := p("queue", id+".json")
		if job := readJSON(path); job != nil && str(job, "repo_key") != "" && busy[held(job)] {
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
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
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
}

// settle closes out what dead runners left behind, and returns the jobs
// still running.
func settle() []M {
	alive := []M{}
	for _, state := range runningJobs() {
		jobID := str(state, "id")
		started, _ := num(state, "started")
		if lockHeld(runLock(jobID)) || (!truthy(state["runner_started"]) && now()-started < 20) {
			alive = append(alive, state)
			continue
		}
		// Only durable markers prove handover, read once the lock is free: a
		// runner writes them before it lets go, so one ending now is not dead.
		if isFile(p("jobs", jobID, "result.json")) || exists(testingPath(jobID)) {
			remove(runningFile(jobID))
			continue
		}
		// Its runner never started: the broker that was starting it died first.
		// The job never ran, so it goes back to the queue, once.
		if state["runner_started"] == false && !truthy(state["requeued"]) && isFile(p("jobs", jobID, "job.json")) {
			job := jobFile(p("jobs", jobID, "job.json"), jobID)
			job["requeued"] = true
			if writeJSON(p("queue", jobID+".json"), job) == nil {
				remove(runningFile(jobID))
			}
			continue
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
	}
	return alive
}

// One dispatcher for resident and one-shot operation. No CI-only scheduling rules.
type scheduler struct {
	pool   *tokenPool
	tokens string
	used   bool
}

func newScheduler() *scheduler {
	s := &scheduler{pool: newTokenPool(), used: true}
	if len(settle()) > 0 {
		s.tokens = s.pool.adopt()
	}
	return s
}
func (s *scheduler) dispatch(running []M) bool {
	testsRunning() // settles a test runner that died, also when there is no room
	reclaimTokens()
	if len(running) == 0 && s.used {
		clearLeases()
		_ = os.RemoveAll(p("state", "held"))           // notes of the pool made anew below
		s.tokens = s.pool.fresh(max(budgetNow()-1, 1)) // a native tool needs one, also on a budget of one
		s.used = false
	}
	room := len(running) == 0
	if !room && s.tokens != "" {
		room, _ = roomForAnother(len(running))
	}
	if room {
		if q := nextJob(running); q != "" {
			dispatchJob(q, s.tokens)
			s.used = true
			return true
		}
	}
	return false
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
	if raw, err := json.Marshal(os.Environ()); err == nil { // the service keys with it; before it says it is up
		_ = os.WriteFile(p("state", "broker-env.json"), raw, 0o600) // it may hold secrets
	}
	startHeartbeat("broker")
	logLine("broker", fmt.Sprintf("up pid=%d budget=%d", os.Getpid(), budgetNow()))
	scheduler := newScheduler()
	for !stopping.Load() {
		if !scheduler.dispatch(settle()) {
			time.Sleep(300 * time.Millisecond)
		}
	}
	// Jobs in hand keep running in their runners and write their own results.
	logLine("broker", "down")
	return 0
}

// stepGroup is the process group a dead runner's step left, if it is still
// there and its own: recorded on this boot, and led, while its leader lives,
// by the process that started then. Numbers are reused, across and within boots.
func stepGroup(state M) int {
	pid, _ := num(state, "step_pid")
	ours := func() bool { at := leaderStart(int(pid)); return at == "" || at == str(state, "leader_start") }
	return either(pid > 0 && str(state, "boot") == bootID() && groupAlive(int(pid)) && ours(), int(pid), 0)
}

// leaderStart is when process pid started, as ps gives it; "" once it has exited.
func leaderStart(pid int) string {
	out, _ := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
	return strings.TrimSpace(string(out))
}
