// Gate pipeline admission and verified cache reuse.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
)

type planStep struct {
	Name    string
	Class   string
	Cmd     string
	Outputs []string
	Signs   []string
	Key     string
	Inputs  [][2]string
	Extra   Extra
	Hit     bool
	Run     bool
	Why     string
}

// Plan only necessary steps; output content and target-local markers validate reuse.
func workspacePlan(repo, sha string, cfg *Config, ws *Workspace, to string, runner, content bool) ([]planStep, error) {
	// A step that declares its own reads is keyed on them, not the workspace's
	// (D11): a file only one step reads reruns only that step.
	readsOf := func(s Step) []string { return either(len(s.Reads) > 0, s.Reads, ws.Reads) }
	setup, err := setupKeys(repo, sha, ws.Setup, cfg.setupID("workspace:"+ws.ID, ws.Dir))
	if err != nil {
		return nil, err
	}
	extra := Extra{Dir: cleanOrDot(ws.Dir), Setup: setup, Context: cfg.context(ws.Dir)}
	if slices.ContainsFunc(cfg.Workspaces, func(o Workspace) bool { // one shared folder, one toolchain: two would rebuild each other's crates
		return ws.Target != "" && o.Target == ws.Target && !reflect.DeepEqual(cfg.context(o.Dir).Fingerprints, extra.Context.Fingerprints)
	}) {
		return nil, fmt.Errorf("workspace %s shares the build folder %s with a workspace whose toolchain differs", ws.ID, ws.Target)
	}
	last := stageIndex(to)
	lastBuilt := M{}
	setupOK := true
	if rkey, err := repoKey(repo); err == nil {
		base := p("builds", rkey, "ws", ws.ID)
		setupOK = setupIntact(repo, sha, ws.Setup, filepath.Join(base, "src", filepath.FromSlash(ws.Dir)), filepath.Join(base, "setup", ws.ID), cfg.setupID("workspace:"+ws.ID, ws.Dir))
		marker := filepath.Join(ws.folder(rkey), ws.record()) // in the target: removed with it
		lastBuilt = readJSON(marker)
		touch(marker) // planning on a target is a use of it (gate trim)
		// G3: a product changed or gone voids the step that made it, or the
		// whole record when nothing says which step that was.
		void, all, changed := targetVoids(filepath.Dir(marker), lastBuilt, content)
		records, _ := filepath.Glob(filepath.Join(filepath.Dir(marker), ".gate-last-built.*.json"))
		for _, record := range either(runner, records, nil) { // never link what a sharer built and is since changed
			if _, _, theirs := targetVoids(filepath.Dir(marker), readJSON(record), content); record != marker && len(theirs) > 0 {
				return nil, fmt.Errorf("%s changed after workspace %s built it; build %[2]s first", theirs[0], strings.TrimSuffix(strings.TrimPrefix(filepath.Base(record), ".gate-last-built."), ".json"))
			}
		}
		if runner && len(changed) > 0 { // the gate removes what changed, so the step's rebuild is expected
			for _, path := range changed {
				_ = os.Remove(path)
			}
			noteSync(base, changed, true)
		}
		if lastBuilt != nil && (all || len(void) > 0) {
			for _, name := range void {
				delete(lastBuilt, name)
			}
			if lastBuilt = either(all, M{}, lastBuilt); runner {
				if err := writeJSON(marker, lastBuilt); err != nil {
					return nil, err
				}
			}
		}
	}
	// Tests are keyed on what built what they test: the b and build steps'
	// commands and reads. A package step's command is not theirs.
	var steps []planStep
	var builds, built []string
	for _, class := range classes[:2] {
		for _, step := range ws.steps(class) {
			builds = append(builds, strings.Join(append([]string{step.Cmd}, step.Signs...), "\x00"))
			built = append(built, readsOf(step)...)
		}
	}
	ids := map[string][][2]string{} // asked of git once for each set of reads
	for _, class := range classes {
		if class == "test" {
			extra.Builds = digestOf(builds)
		}
		if class != "test" && stageIndex(class) > last {
			continue
		}
		for n, step := range ws.steps(class) {
			reads := readsOf(step)
			for _, path := range built {
				if class == "test" && !slices.Contains(reads, path) {
					reads = append(reads[:len(reads):len(reads)], path)
				}
			}
			if _, seen := ids[strings.Join(reads, "\x00")]; !seen {
				if ids[strings.Join(reads, "\x00")], err = objectIDs(repo, sha, reads); err != nil {
					return nil, err
				}
			}
			inputs := ids[strings.Join(reads, "\x00")]
			k := cacheKey(class, ws.ID, strings.Join(append([]string{step.Cmd}, step.Signs...), "\x00"), inputs, extra)
			passed := cacheGet(k)
			// Reuse only when the verified current target holds this step's build
			// for this key (whichever commit was built there since), and its
			// stored outputs are intact.
			hit := passed && setupOK // before any reuse is decided: what setup left must still be there
			if class != "test" {     // tests reuse their verdict after compiler capacity is released
				hit = hit && str(lastBuilt, fmt.Sprintf("%s:%d", class, n+1)) == k && (len(step.Outputs) == 0 || outputsStored(k, step.Outputs))
			}
			entry := planStep{Name: fmt.Sprintf("%s:%d", class, n+1), Class: class, Cmd: step.Cmd,
				Outputs: step.Outputs, Signs: step.Signs, Key: k, Inputs: inputs, Extra: extra, Hit: hit, Run: !hit}
			switch {
			case hit:
			case passed:
				entry.Why = either(setupOK, "its stored output is missing or no longer what was stored", "what a setup step left is missing or changed")
			default:
				entry.Why = whyMissed(class, ws.ID, step.Cmd, inputs, extra)
			}
			steps = append(steps, entry)
		}
	}
	return steps, nil
}

// fileEvidence shares one fail-closed walk for target metadata and sealed outputs.
func fileEvidence(root string, content bool) (M, error) {
	files, todo := M{}, []string{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		// Not products: the gate's marker, and Cargo's scratch folder for tests
		// (CARGO_TARGET_TMPDIR), its --timings report and its note of the
		// compiler, all rewritten by the test step's own cargo command.
		if !content && info.IsDir() && (rel == "tmp" || rel == "cargo-timings") {
			return filepath.SkipDir
		}
		if info.IsDir() || (!content && (strings.HasPrefix(rel, ".gate-last-built") || rel == ".rustc_info.json")) {
			return nil
		}
		link, err := os.Readlink(path)
		value, hash := "link to "+link, false
		if err != nil && content {
			value, hash = ":"+info.Mode().String(), true
		} else if err != nil {
			value, hash = fileStamp(path, rel, info)
		}
		files[filepath.ToSlash(rel)] = value
		if hash {
			todo = append(todo, filepath.ToSlash(rel))
		}
		return nil
	})
	paths := make([]string, len(todo))
	for i, rel := range todo {
		paths[i] = filepath.Join(root, filepath.FromSlash(rel))
	}
	for i, sum := range digests(paths) {
		if sum == "" && err == nil {
			err = fmt.Errorf("%s could not be read", todo[i])
		}
		files[todo[i]] = either(content, sum+str(files, todo[i]), str(files, todo[i])+":"+sum)
	}
	return files, err
}

// fileStamp is a target file's size, time and mode, and whether its content
// is checked too. Every product a reused step relies on is, intermediates in
// deps, build and .fingerprint included. Cargo's incremental files are not
// what a reused step relies on. Its copies beside deps and in examples, which
// a later cargo command may write again (rustright#5), are checked when the
// plan reads them: each must be a file Cargo built (copyOf).
func fileStamp(path, rel string, info os.FileInfo) (string, bool) {
	if from := copyOf(path); from != nil {
		return either(len(from) > 0, "a copy Cargo makes", "Cargo's own"), false
	}
	stamp := fmt.Sprintf("%d:%d:%d", info.Size(), info.ModTime().UnixNano(), info.Mode())
	return stamp, !slices.Contains(strings.Split(filepath.ToSlash(rel), "/"), "incremental")
}

// copyOf names where Cargo built the file a copy of: beside deps, its deps;
// in examples, the file of that name with Cargo's hash in it (not on Windows
// or macOS). nil: not a copy. Empty: Cargo's own lock and dep-info files there.
func copyOf(path string) (from []string) {
	dir, base := filepath.Dir(path), filepath.Base(path)
	stem, _, _ := strings.Cut(base, ".")
	deps := isDir(filepath.Join(dir, "deps"))
	if !deps && (filepath.Base(dir) != "examples" || !isDir(filepath.Join(dir, "..", "deps")) || hashedName(stem)) {
		return nil
	} else if stem == "" || strings.HasSuffix(base, ".d") {
		return []string{}
	}
	for _, name := range namesIn(either(deps, filepath.Join(dir, "deps"), dir), "") {
		if n, _, _ := strings.Cut(name, "."); deps || (hashedName(n) && n[:len(n)-17]+name[len(n):] == base) {
			from = append(from, filepath.Join(either(deps, filepath.Join(dir, "deps"), dir), name))
		}
	}
	return either(deps || len(from) > 0, append(from, ""), nil) // beside deps, a copy even of nothing
}

func hashedName(stem string) bool {
	i := strings.LastIndex(stem, "-")
	_, err := hex.DecodeString(stem[i+1:])
	return i >= 0 && len(stem)-i == 17 && err == nil
}

// digests hashes files in parallel, each once per request (G3): a file's
// sum is kept while its size, time and mode stay as they were.
var sums sync.Map

func digests(paths []string) []string {
	out, next, wg := make([]string, len(paths)), make(chan int), sync.WaitGroup{}
	for n := 0; n < runtime.NumCPU(); n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				info, err := os.Stat(paths[i])
				if err != nil {
					continue
				}
				key := fmt.Sprint(paths[i], info.Size(), info.ModTime().UnixNano(), info.Mode())
				if sum, ok := sums.Load(key); ok {
					out[i] = sum.(string)
				} else if out[i] = fileDigest(paths[i]); out[i] != "" {
					sums.Store(key, out[i])
				}
			}
		}()
	}
	for i := range paths {
		next <- i
	}
	close(next)
	wg.Wait()
	return out
}

func fileDigest(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// targetVoids names the steps whose products are no longer as they left
// them, or says all when a changed file has no step on record, and what
// changed. The runner, which holds the target, removes that: Cargo, which
// trusts a file's time, would otherwise keep an intermediate edited in place.
func targetVoids(root string, marker M, content bool) (void []string, all bool, changed []string) {
	files, ok := marker["files"].(M)
	owners, _ := marker["owners"].(M)
	if !ok {
		return nil, true, nil
	}
	var paths []string
	for rel := range files {
		paths = append(paths, filepath.Join(root, filepath.FromSlash(rel)))
	}
	if content {
		digests(paths) // all at once, in parallel: the checks below find them kept
	}
	for rel, stamp := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		info, err := os.Lstat(path)
		if err == nil && !info.IsDir() {
			if link, err := os.Readlink(path); err == nil { // as fileEvidence read it: Cargo links folders it makes
				if "link to "+link == stamp {
					continue
				}
			} else if now, hash := fileStamp(path, rel, info); !content || (!hash && (now != "a copy Cargo makes" || slices.Contains(digests(copyOf(path)), digests([]string{path})[0]))) {
				if now == stamp || (!content && strings.HasPrefix(stamp.(string), now+":")) {
					continue
				}
			} else if now+":"+digests([]string{path})[0] == stamp {
				continue
			}
		}
		all, changed = all || str(owners, rel) == "", append(changed, path)
		void = append(void, str(owners, rel))
	}
	return either(all, nil, void), all, changed
}

// folder and record: a workspace's Cargo target folder, its own or one it shares, and its record there.
func (w *Workspace) folder(rkey string) string {
	return either(w.Target == "", p("builds", rkey, "target", w.ID), p("builds", rkey, "shared", w.Target))
}
func (w *Workspace) record() string {
	return ".gate-last-built" + either(w.Target == "", "", "."+w.ID) + ".json"
}
func sumsFile(k string) string { return p("artifacts", k+".sums.json") }

// outputsStored is true only when every declared output is there and every
// stored file still has the content it was stored with. A stored output
// that was changed, cut short or half removed is never served: the step
// runs again.
func outputsStored(k string, outputs []string) bool {
	if len(outputs) == 0 {
		return false
	}
	for _, rel := range outputs {
		if !exists(p("artifacts", k, rel)) {
			return false
		}
	}
	want := readJSON(sumsFile(k))
	got, err := fileEvidence(p("artifacts", k), true)
	return len(want) > 0 && err == nil && reflect.DeepEqual(want, got)
}

// holder is the same request, same commit, already waiting or running. Another
// commit is not held: it queues behind the first (DECISIONS.md G12).
func holder(rkey, wsID, to, sha string) M {
	same := func(job M) bool {
		return job != nil && str(job, "repo_key") == rkey && str(job, "workspace") == wsID && str(job, "to") == to && str(job, "commit") == sha
	}
	for _, running := range runningJobs() {
		if same(running) {
			return M{"workspace": wsID, "job": str(running, "id"), "state": "running", "commit": running["commit"]}
		}
	}
	for _, lane := range []struct{ state, folder string }{{"testing", p("state", "testing")}, {"queued", p("queue")}} {
		for _, id := range namesIn(lane.folder, ".json") {
			if job := readJSON(filepath.Join(lane.folder, id+".json")); same(job) {
				return M{"workspace": wsID, "job": id, "state": lane.state, "commit": job["commit"]}
			}
		}
	}
	return nil
}

// enqueue hands one workspace to the broker. The job carries the id of the
// step list it was checked under.
func enqueue(repo, rkey, sha, wsID, to, stepsDigest, nonce, verdict string) (string, error) {
	id := newID()
	err := writeJSON(p("queue", id+".json"), M{"repo": repo, "repo_key": rkey, "commit": sha, "workspace": wsID, "to": to,
		"steps_digest": stepsDigest, "id": id, "created": now(), "nonce": nonce, "class_a_sha256": verdict})
	return either(err == nil, id, ""), err
}

// writeVerdict stores the Class A result for a commit, in the shape Legion
// reads as R0, and a copy at a path keyed by its digest: written once, never
// rewritten, and kept by gate trim while a receipt names it. Returns the
// digest, which the jobs admitted on it carry to their receipts.
func writeVerdict(rkey, sha, tree, policy string, classA M) (string, error) {
	scans := []M{}
	for _, check := range classA["checks"].([]M) {
		scans = append(scans, M{"id": check["id"], "status": either(check["status"] == "pass" || check["status"] == "cached", "pass", "fail")})
	}
	status := either(classA["status"] == "pass", "pass", "fail")
	raw, _ := json.MarshalIndent(M{
		"schema": "rightkit.class-a-verdict/1", "scanCount": len(scans), "policyDigest": policy, "producer": "simple-gate", "commit": sha, "tree": tree, "repoKey": rkey,
		"workspace": ".", "status": status, "scans": scans, "written_at": now()}, "", " ")
	digest, kept := sha256Hex(raw), p("verdicts", rkey, sha, sha256Hex(raw)+".json")
	if !exists(kept) {
		if err := writeBytes(kept, raw); err != nil {
			return "", err
		}
	}
	return digest, writeBytes(p("verdicts", rkey, sha+".json"), raw)
}

// pipelineRun is one request: check the commit, then queue what still has
// to compile.
//
// The run is of a commit: HEAD of the repository, or the one named. The
// working tree is never read, so uncommitted changes are simply not part
// of it.
func pipelineRun(path, to string, only []string, rev, nonce string) M {
	if stageIndex(to) < 0 {
		return M{"status": "error", "error": fmt.Sprintf("unknown stage %q", to)}
	} else if lockHeld(trimLock()) {
		return M{"status": "error", "error": "gate trim is running; ask again when it has finished"}
	}
	fail := func(err error) M {
		return M{"status": "error",
			"error": fmt.Sprintf("no such commit or not a git repository: %v", err)}
	}
	repo, err := toplevel(path)
	if err != nil {
		return fail(err)
	}
	tip, err := headOf(repo)
	if err != nil {
		return fail(err)
	}
	sha := tip
	if rev != "" {
		if sha, err = resolveRev(repo, rev); err != nil {
			return fail(err)
		}
	}
	out := M{"repo": repo, "commit": sha, "to": to, "jobs": []M{}, "cached": []string{}}
	if sha == tip {
		changes, _ := dirty(repo)
		out["uncommitted"] = len(changes)
	}
	cfg, source, err := resolveConfig(repo, sha)
	if err != nil {
		if bad, ok := err.(*ConfigError); ok {
			out["status"] = "bad-config"
			out["problems"] = bad.Problems
		} else {
			out["status"] = "no-config"
			out["error"] = err.Error()
		}
		return out
	}
	out["steps_from"] = source
	wanted := setOf(only)
	var unknown []string
	for id := range wanted {
		if cfg.workspace(id) == nil {
			unknown = append(unknown, id)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		out["status"] = "error"
		out["error"] = "unknown workspace: " + strings.Join(unknown, ", ")
		return out
	}
	stop := func(what string, err error) M {
		out["status"] = "error"
		out["error"] = fmt.Sprintf("%s: %v", what, err)
		return out
	}
	rkey, err := repoKey(repo)
	if err != nil {
		return stop("could not name the repository", err)
	}
	logDir := p("logs", "checks", rkey, sha[:12])
	classA, err := classARun(repo, sha, cfg, rkey, logDir)
	if err != nil {
		return stop("could not move the check copy to the commit", err)
	}
	out["class_a"] = classA
	tree, err := treeOf(repo, sha)
	if err != nil {
		return stop("could not bind Class A to the tree", err)
	}
	verdict, err := writeVerdict(rkey, sha, tree, cfg.digest(), classA)
	if err != nil {
		return stop("could not persist Class A verdict", err)
	}
	if classA["status"] != "pass" {
		out["status"] = "class-a-failed"
		return out
	}
	jobs, cached, busy := []M{}, []string{}, []M{}
	type planned struct {
		ws    string
		toRun []string
	}
	var todo []planned
	if to != "check" {
		for i := range cfg.Workspaces {
			ws := &cfg.Workspaces[i]
			if len(wanted) > 0 && !wanted[ws.ID] {
				continue
			}
			// By stamp; by content only before answering from reuse (G3): a job
			// that runs checks content once, in its runner.
			toRun := []string{}
			for content := false; ; content = true {
				steps, err := workspacePlan(repo, sha, cfg, ws, to, false, content)
				if err != nil {
					return stop("could not read the workspace's inputs", err)
				}
				for _, step := range steps {
					if step.Run {
						toRun = append(toRun, step.Name)
					}
				}
				if content || len(toRun) > 0 || nonce != "" {
					break
				}
			}
			if held := holder(rkey, ws.ID, to, sha); held != nil {
				busy = append(busy, held)
				continue
			}
			if len(toRun) == 0 && nonce == "" { // a receipt is asked for: the job runs, reusing every step
				cached = append(cached, ws.ID)
				continue
			}
			todo = append(todo, planned{ws.ID, toRun})
		}
	}
	out["cached"] = cached
	if len(busy) > 0 {
		// Nothing of this request is queued.
		out["status"], out["busy"] = "busy", busy
		return out
	}
	for _, item := range todo {
		id, err := enqueue(repo, rkey, sha, item.ws, to, cfg.digest(), nonce, verdict)
		if err != nil {
			return stop("could not queue the job", err)
		}
		jobs = append(jobs, M{"job": id, "workspace": item.ws, "steps": item.toRun, "new": true})
	}
	out["jobs"] = jobs
	out["status"] = either(len(jobs) > 0, "queued", "pass")
	return out
}
