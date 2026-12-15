// Gate pipeline admission and verified cache reuse.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
)

var (
	hostLibraryNames = []*regexp.Regexp{ // the first is unconditional; the second is a Unix pkg-config probe
		regexp.MustCompile("The system library `([^`]+)` required by crate"),
		regexp.MustCompile(`pkg_config::.*probe\("([^"]+)"\)`),
	}
	systemDepsHeader = regexp.MustCompile(`^\[package\.metadata\.system-deps\.(?:"([^"]+)"|'([^']+)'|([^\].\s"']+))[^\]]*\]`)
	optionalTrue     = regexp.MustCompile(`^optional\s*=\s*true\b`)
)

// systemDepsNames lists the libraries a manifest's system-deps tables require; an optional table is not required.
func systemDepsNames(manifest string) []string {
	var names []string
	name, optional := "", false
	flush := func() {
		if name != "" && !optional {
			names = append(names, name)
		}
		name, optional = "", false
	}
	for _, line := range strings.Split(manifest, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			flush()
			if m := systemDepsHeader.FindStringSubmatch(line); m != nil {
				name = m[1] + m[2] + m[3]
			}
		} else if optionalTrue.MatchString(line) {
			optional = true
		}
	}
	flush()
	return names
}

// vendoredByDefault is true when the crate's default features build the library itself.
func vendoredByDefault(manifest string) bool {
	in := false
	for _, line := range strings.Split(manifest, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			in = line == "[features]"
		} else if in && strings.HasPrefix(line, "default") && (strings.Contains(line, "vendored") || strings.Contains(line, "bundled")) {
			return true
		}
	}
	return false
}

// missingHostLibrary reads, without compiling, the committed files of every sys crate in the selected
// workspaces and answers the first system library they name that pkg-config cannot find on this machine.
func missingHostLibrary(repo, sha string, cfg *Config, wanted map[string]bool) (lib, crate string) {
	// Without pkg-config on Windows only the unconditional diagnostic names a library the build needs.
	_, noPkg := exec.LookPath("pkg-config")
	unconditionalOnly := runtime.GOOS == "windows" && noPkg != nil
	missing := func(l string) bool {
		return l != "" && !strings.HasPrefix(l, "-") && !strings.ContainsAny(l, " \t\r\n") &&
			exec.Command("pkg-config", "--exists", l).Run() != nil
	}
	for i := range cfg.Workspaces {
		ws := &cfg.Workspaces[i]
		if ws.Kind == "node" || ws.Kind == "go" || len(wanted) > 0 && !wanted[ws.ID] {
			continue
		}
		files, err := lsFiles(repo, sha, []string{ws.Dir})
		if err != nil {
			continue
		}
		for _, f := range files {
			if path.Base(f[0]) != "Cargo.toml" {
				continue
			}
			dir := path.Dir(f[0])
			manifest, _ := readCommitFile(repo, sha, f[0])
			name := path.Base(dir)
			if !strings.HasSuffix(name, "-sys") && !strings.HasSuffix(name, "_sys") && !strings.Contains(manifest, "[package.metadata.system-deps") {
				continue
			}
			if vendoredByDefault(manifest) {
				continue
			}
			script, _ := readCommitFile(repo, sha, path.Join(dir, "build.rs"))
			for _, text := range []string{manifest, script} {
				for n, re := range hostLibraryNames {
					if unconditionalOnly && n > 0 {
						continue
					}
					for _, m := range re.FindAllStringSubmatch(text, -1) {
						if missing(m[1]) {
							return m[1], name
						}
					}
				}
			}
			if !unconditionalOnly {
				for _, l := range systemDepsNames(manifest) {
					if missing(l) {
						return l, name
					}
				}
			}
		}
	}
	return "", ""
}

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

// workspaceTagsDigest keys a workspace on the repository's tags only when it reads them.
func workspaceTagsDigest(repo, sha string, ws *Workspace) string {
	mentions := func(text string) bool {
		return strings.Contains(text, "packed-refs") || strings.Contains(text, "refs/tags")
	}
	readsTags := func(text string) bool {
		return mentions(text) || strings.Contains(text, "git describe") || strings.Contains(text, "git tag") ||
			strings.Contains(text, `"git"`) && (strings.Contains(text, `"describe"`) || strings.Contains(text, `"tag"`))
	}
	reads := false
	for _, steps := range [][]Step{ws.B, ws.Build, ws.Package, ws.Tests} {
		for _, st := range steps {
			reads = reads || readsTags(st.Cmd)
		}
	}
	files, _ := lsFiles(repo, sha, either(len(ws.Reads) > 0, ws.Reads, []string{ws.Dir}))
	for _, f := range files {
		if reads || filepath.Base(f[0]) != "build.rs" {
			continue
		}
		text, _ := readCommitFile(repo, sha, f[0])
		reads = readsTags(text)
	}
	if !reads {
		return ""
	}
	tags, _ := gitRun(repo, nil, "", "for-each-ref", "--format=%(objectname) %(refname)", "refs/tags")
	return sha256Hex([]byte("tags:" + tags))
}

// Plan only necessary steps; output content and target-local markers validate reuse.
func workspacePlan(repo, sha string, cfg *Config, ws *Workspace, to string, runner bool) ([]planStep, error) {
	// A step that declares its own reads is keyed on them, not the workspace's
	// (D11): a file only one step reads reruns only that step.
	readsOf := func(s Step) []string { return either(len(s.Reads) > 0, s.Reads, ws.Reads) }
	ctx := cfg.workspaceContext(ws)
	setup, err := setupKeys(repo, sha, ws.Setup, "workspace:"+ws.ID, ctx)
	if err != nil {
		return nil, err
	}
	extra := Extra{Dir: cleanOrDot(ws.Dir), Setup: setup, Context: ctx, Tags: workspaceTagsDigest(repo, sha, ws)}
	last := stageIndex(to)
	lastBuilt := M{}
	setupOK := true
	rkey, keyErr := repoKey(repo)
	if keyErr == nil {
		base := p("builds", rkey)
		setupOK = setupIntact(repo, sha, ws.Setup, filepath.Join(base, "src", filepath.FromSlash(ws.Dir)), filepath.Join(base, "setup", ws.ID), "workspace:"+ws.ID, ctx)
		marker := lastBuiltFile(rkey, ws.ID)
		lastBuilt = readJSON(marker)
		used(marker, base)
		// G3: a product changed or gone voids the step that made it, or the
		// whole record when nothing says which step that was.
		if void, all := targetVoids(filepath.Dir(marker), lastBuilt); lastBuilt != nil && (all || len(void) > 0) {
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
			builds = append(builds, keyedCmd(step.Cmd, step.Signs, ws.OnePass))
			built = append(built, readsOf(step)...)
		}
	}
	ids := map[string][][2]string{} // asked of git once for each set of reads
	for _, class := range classes {
		if class == "test" {
			if ws.Kind == "go" {
				continue
			} // G20 keeps Go tests on the direct QA path.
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
			k := cacheKey(class, ws.ID, keyedCmd(step.Cmd, step.Signs, ws.OnePass), inputs, extra)
			passed := cacheGet(k)
			// Reuse only when the verified current target holds this step's build
			// for this key (whichever commit was built there since), and its
			// stored outputs are intact.
			hit := passed && setupOK // before any reuse is decided: what setup left must still be there
			if class != "test" {     // tests reuse their verdict after compiler capacity is released
				hit = hit && str(lastBuilt, stepName(class, n)) == k
			}
			// A step's declared outputs, a test step's too, must still be what was stored (Savant B1, 13 December:
			// a test's deleted or altered output was answered as stored).
			hit = hit && (len(step.Outputs) == 0 || outputsStored(k, step.Outputs))
			entry := planStep{Name: fmt.Sprintf("%s:%d", class, n+1), Class: class, Cmd: step.Cmd,
				Outputs: step.Outputs, Signs: step.Signs, Key: k, Inputs: inputs, Extra: extra, Hit: hit, Run: !hit}
			switch {
			case hit:
			case passed:
				entry.Why = either(setupOK, "its stored output is missing or no longer what was stored", "what a setup step left is missing or changed")
			default:
				entry.Why = whyMissed(class, stepIdent(rkey, ws.ID, entry.Name), keyedCmd(step.Cmd, step.Signs, ws.OnePass), inputs, extra)
			}
			steps = append(steps, entry)
		}
	}
	return steps, nil
}

// keyedCmd is a step's command as its key and its diagnosis see it: the signing programs it names, and one pass
// (clippy as the compiler) when the workspace asks for it.
func keyedCmd(cmd string, signs []string, onePass bool) string {
	return strings.Join(append([]string{cmd}, signs...), "\x00") + either(onePass, "\x00one-pass", "")
}

// outputsDir is a workspace's own CARGO_TARGET_DIR: its outputs, never another workspace's. (The gate before RR-02
// kept a workspace's intermediate files there too, in builds/<repo>/target/<workspace>; that folder is left alone.)
func outputsDir(rkey, wsID string) string { return p("builds", rkey, "out", wsID) }

// Target-local markers disappear when a target is removed.
func lastBuiltFile(rkey, wsID string) string {
	return filepath.Join(outputsDir(rkey, wsID), ".gate-last-built.json")
}

// fileEvidence shares one fail-closed walk for target metadata and sealed outputs.
func fileEvidence(root string, content bool) (M, error) {
	files := M{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		// Not products: the gate's marker, and Cargo's own: its working folders (deps, and build, incremental
		// and .fingerprint beside it), its scratch folder for tests, its --timings report, its note of the compiler.
		if name := info.Name(); !content && info.IsDir() && (rel == "tmp" || rel == "cargo-timings" || name == "deps" ||
			((name == "build" || name == "incremental" || name == ".fingerprint") && cargoFolder(filepath.Dir(path)))) {
			return filepath.SkipDir
		}
		if info.IsDir() || (!content && (rel == ".gate-last-built.json" || rel == ".rustc_info.json")) {
			return nil
		}
		link, err := os.Readlink(path)
		value := "link to " + link
		if err != nil && content {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("%s is not a regular file", rel)
			}
			if value = fileDigest(path); value == "" {
				return fmt.Errorf("%s could not be read", rel)
			}
			value += ":" + info.Mode().String()
		} else if err != nil {
			value = fileStamp(path, rel, info)
		}
		files[filepath.ToSlash(rel)] = value
		return nil
	})
	return files, err
}

// Ignore profile copies, use stamps for Cargo internals and hash other target files.
func fileStamp(path, rel string, info os.FileInfo) string {
	if dir := filepath.Dir(path); cargoFolder(dir) || (filepath.Base(dir) == "examples" && cargoFolder(filepath.Dir(dir))) {
		return "a copy Cargo makes"
	}
	stamp := fmt.Sprintf("%d:%d:%d", info.Size(), info.ModTime().UnixNano(), info.Mode())
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "deps" || part == "build" || part == "incremental" || part == ".fingerprint" {
			return stamp
		}
	}
	return stamp + ":" + fileDigest(path)
}

// cargoFolder says whether dir is a folder Cargo builds a profile in: it has deps (until Cargo 1.100), or Cargo's
// own lock for the folder (every version; 1.100 has no deps).
func cargoFolder(dir string) bool {
	return isDir(filepath.Join(dir, "deps")) || isFile(filepath.Join(dir, ".cargo-lock")) || isFile(filepath.Join(dir, ".cargo-build-lock"))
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
// them, or says all when a changed file has no step on record. Only what a
// step itself wrote is on record: any other file in the target voids nothing.
func targetVoids(root string, marker M) (void []string, all bool) {
	files, ok := marker["files"].(M)
	owners, _ := marker["owners"].(M)
	if !ok {
		return nil, true
	}
	for rel, stamp := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		info, err := os.Lstat(path)
		if err == nil && !info.IsDir() {
			if link, err := os.Readlink(path); err == nil { // as fileEvidence read it: Cargo links folders it makes
				if "link to "+link == stamp {
					continue
				}
			} else if fileStamp(path, rel, info) == stamp {
				continue
			}
		}
		if str(owners, rel) == "" {
			return nil, true
		}
		void = append(void, str(owners, rel))
	}
	return void, false
}
func stepName(class string, n int) string { return fmt.Sprintf("%s:%d", class, n+1) }
func outputSums(root string) M {
	files, err := fileEvidence(root, true)
	if err != nil {
		return nil
	}
	return files
}

func sumsFile(k string) string { return p("artifacts", k+".sums.json") }

// inputRef binds a producer step to its stored output digest, empty until verified.
type inputRef struct {
	Workspace string `json:"workspace"`
	Rel       string `json:"rel"`
	Key       string `json:"key"`
	Sha256    string `json:"sha256"`
}

// Resolve each input through its producer's plan for this commit.
func inputRefs(repo, sha string, cfg *Config, ws *Workspace) ([]inputRef, error) {
	var refs []inputRef
	plans := map[string][]planStep{} // one plan per producer, however many of its outputs are inputs
	for _, in := range ws.Inputs {
		from := cfg.workspace(in.Workspace)
		if from == nil {
			return nil, fmt.Errorf("input %s: there is no workspace %s", in.Output, in.Workspace)
		}
		if _, planned := plans[from.ID]; !planned {
			steps, err := workspacePlan(repo, sha, cfg, from, "package", false)
			if err != nil {
				return nil, err
			}
			plans[from.ID] = steps
		}
		ref := inputRef{Workspace: in.Workspace, Rel: in.Output}
		for _, step := range plans[from.ID] {
			if slices.Contains(step.Outputs, in.Output) {
				if ref.Key != "" { // two steps declare it: which one's file is the input is not said (reviewer O24)
					return nil, fmt.Errorf("input %s of %s is declared by more than one of its steps", in.Output, in.Workspace)
				}
				ref.Key = step.Key
				if cacheGet(step.Key) && outputsStored(step.Key, step.Outputs) { // passed, and stored intact
					sum := str(readJSON(sumsFile(step.Key)), in.Output)
					if sum == "" || strings.HasPrefix(sum, "link to ") { // a folder's sums are its files'; a link has none
						return nil, fmt.Errorf("input %s of %s is a folder or a link: an input is one file", in.Output, in.Workspace)
					}
					ref.Sha256, _, _ = strings.Cut(sum, ":")
				}
			}
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

// stored identifies every verified product and digest, or returns nil for a step without kept files.
func stored(step planStep) M {
	sums := readJSON(sumsFile(step.Key))
	if len(step.Outputs) == 0 || len(sums) == 0 {
		return nil
	}
	files := M{}
	for rel, v := range sums {
		value := fmt.Sprint(v)
		if !strings.HasPrefix(value, "link to ") {
			value, _, _ = strings.Cut(value, ":") // the digest, without the file's mode recorded beside it
		}
		files[rel] = value
	}
	return M{"step": step.Name, "class": step.Class, "folder": p("artifacts", step.Key), "sha256": files}
}

// Check all declared paths and the complete stored file digest map before allowing reuse.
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
	return len(want) > 0 && reflect.DeepEqual(want, outputSums(p("artifacts", k))) && used(p("artifacts", k), sumsFile(k))
}

// Follow job transitions in order. An unreadable marker is not a vacancy.
// The broker saves the original job before claiming its queue entry.
func holder(rkey, wsID, to, sha string) M {
	same := func(job M) bool {
		return job != nil && str(job, "repo_key") == rkey && str(job, "workspace") == wsID && str(job, "to") == to && str(job, "commit") == sha
	}
	for _, lane := range []struct{ state, folder string }{{"queued", p("queue")}, {"running", p("state", "running")}, {"testing", p("state", "testing")}} {
		ids, err := scanDir(lane.folder)
		if err != nil {
			return M{"state": lane.state, "workspace": wsID, "reason": err.Error()}
		}
		for _, id := range ids {
			valid := func(job M) bool {
				return id != "" && str(job, "id") == id && str(job, "repo_key") != "" && str(job, "workspace") != "" && str(job, "to") != "" && str(job, "commit") != ""
			}
			job := readJSON(filepath.Join(lane.folder, id+".json"))
			if !valid(job) {
				job = readJSON(p("jobs", id, "job.json"))
				if !valid(job) {
					return M{"workspace": wsID, "job": id, "state": lane.state, "reason": "cannot verify the active job identity"}
				}
			}
			if same(job) {
				return M{"workspace": wsID, "job": id, "state": lane.state, "commit": sha}
			}
		}
	}
	return nil
}

// Each enqueued job carries the digest of the step list it passed.
func enqueue(repo, rkey, sha, wsID, to, stepsDigest, verdict string, deadline, estimate float64, neverTimed bool) (string, error) {
	id := newID()
	err := writeJSON(p("queue", id+".json"), M{"repo": repo, "repo_key": rkey, "commit": sha, "workspace": wsID, "to": to,
		"steps_digest": stepsDigest, "id": id, "created": now(), "class_a_sha256": verdict, "deadline": deadline,
		"estimate": estimate, "never_timed": neverTimed})
	return either(err == nil, id, ""), err
}

// G16 uses each step's longest observed time, falling back to its stage locally and then machine-wide.
// Unknown steps are bounded only by the request deadline.
func estimate(rkey string, cfg *Config, plans map[string][]planStep) (float64, []string) {
	total, unknown := 0.0, []string{}
	guess := func(class, wsID, name string) {
		if s, ok := stepSeconds(class, stepIdent(rkey, wsID, name)); ok {
			total += s
			return
		}
		like, found := 0.0, false
		for i := range cfg.Workspaces {
			for n := range cfg.Workspaces[i].steps(class) {
				if s, ok := stepSeconds(class, stepIdent(rkey, cfg.Workspaces[i].ID, stepName(class, n))); ok {
					like, found = max(like, s), true
				}
			}
		}
		if !found {
			like, found = stepSeconds(class, "")
		}
		if total += like; !found {
			unknown = append(unknown, wsID+" "+name)
		}
	}
	for wsID, steps := range plans {
		for i := range cfg.Workspaces {
			if cfg.Workspaces[i].ID == wsID {
				for n := range cfg.Workspaces[i].Setup {
					guess("setup", wsID, stepName("setup", n))
				}
			}
		}
		for _, step := range steps {
			if step.Run {
				guess(step.Class, wsID, step.Name)
			}
		}
	}
	sort.Strings(unknown)
	return total, unknown
}

// G16 counts queued and running work. Untimed jobs reserve their full remaining deadlines.
func queuedSeconds() (total float64, jobs, untimed int) {
	count := func(job M) {
		s, _ := num(job, "estimate")
		if d, ok := num(job, "deadline"); ok && truthy(job["never_timed"]) {
			s, untimed = max(d-now(), 0), untimed+1
		}
		total, jobs = total+s, jobs+1
	}
	for _, id := range namesIn(p("queue"), ".json") {
		count(readJSON(p("queue", id+".json")))
	}
	for _, id := range namesIn(p("state", "running"), ".json") {
		count(readJSON(p("jobs", id, "job.json")))
	}
	return total, jobs, untimed
}

// standardPins checks the local floor on every request, including cache hits.
func standardPins(cfg *Config) (*Check, string) {
	std := cfg.standardCheck()
	if std == nil || len(std.Pins) == 0 {
		return nil, "not-admitted: the step list carries no standard check pinned by this machine's floor"
	}
	for i := 0; i+1 < len(std.Pins); i += 2 {
		raw, err := os.ReadFile(std.Pins[i])
		if got := sha256Hex(raw); err != nil || got != std.Pins[i+1] {
			return nil, fmt.Sprintf("not-admitted: %s is not the program the floor pins (sha256 %s, %v)", std.Pins[i], got, err)
		}
	}
	return std, ""
}

func standardAdmission(repo, sha string, cfg *Config, rkey, logDir string, deadline float64) (string, M, error) {
	std, why := standardPins(cfg)
	if why != "" {
		return why, nil, nil
	}
	only := &Config{Checks: []Check{*std}, repo: cfg.repo, sha: cfg.sha, copyOf: "standard"}
	adm, err := classARun(repo, sha, only, rkey, logDir, deadline)
	if err != nil {
		return "", nil, err
	}
	if adm["status"] != "pass" {
		return "not-admitted: the standard check did not pass on this commit; nothing the app supplies was run", adm, nil
	}
	return "", adm, nil
}

// Keep the Class A verdict in Legion R0 format and by digest for as long as any receipt names it.
func writeVerdict(rkey, sha, tree, policy string, classA M) (string, error) {
	scans := make([]VerdictScan, 0)
	for _, c := range classA["checks"].([]M) {
		scans = append(scans, VerdictScan{ID: str(c, "id"), Status: either(c["status"] == "pass" || c["status"] == "cached", "pass", "fail")})
	}
	elapsed, _ := num(classA, "seconds")
	slowest, _ := classA["slowest"].([]SlowCheck)
	ruleIDs, _ := classA["rule_ids"].([]string)
	counts, _ := classA["counts"].(ClassACounts)
	v := ClassAVerdict{
		Schema: "rightkit.class-a-verdict/1", ScanCount: len(scans), PolicyDigest: policy, StepListSHA256: policy,
		Producer: "simple-gate", Commit: sha, Tree: tree, RepoKey: rkey, Workspace: ".",
		Status: either(classA["status"] == "pass", "pass", "fail"), Seconds: elapsed, BudgetS: 180.0,
		WithinBudget: elapsed <= 180.0, Counts: counts, RuleIDs: ruleIDs, Slowest: slowest, Scans: scans, WrittenAt: now(),
	}
	raw, _ := json.MarshalIndent(v, "", " ")
	digest, kept := sha256Hex(raw), p("verdicts", rkey, sha, sha256Hex(raw)+".json")
	if !exists(kept) {
		if err := writeBytes(kept, raw); err != nil {
			return "", err
		}
	}
	return digest, writeBytes(p("verdicts", rkey, sha+".json"), raw)
}

func planRequest(path, to string, only []string, rev string, qa *pendingQA, dispatch bool) M {
	started := now() // the request's 60 minutes (G16) run from here, Class A included
	if stageIndex(to) < 0 {
		return M{"status": "error", "error": fmt.Sprintf("unknown stage %q", to)}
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
	cfg.probeOnly = to == "check"
	cfg.deadline = started + stepTimeoutS
	out["steps_from"] = source
	wanted := setOf(only)
	if len(wanted) != len(only) {
		out["status"], out["error"] = "error", "duplicate workspace selector"
		return out
	}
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
	if stageIndex(to) >= stageIndex("build") { // only the stages that run tests need one for this system
		for i := range cfg.Workspaces {
			ws := &cfg.Workspaces[i]
			if (len(wanted) == 0 || wanted[ws.ID]) && ws.DeclaredTests > 0 && len(ws.Tests) == 0 {
				out["status"] = "error"
				out["error"] = fmt.Sprintf("workspace %q has no tests for %s", ws.ID, strings.Replace(runtime.GOOS, "darwin", "macos", 1))
				out["jobs"] = []M{}
				return out
			}
		}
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
	if err := ensureCompilerGuards(); err != nil {
		out["status"], out["error"] = "refused", "cannot provision this gate's prebuilt compiler guards: "+err.Error()+"; run gate standin install in this GATE_HOME"
		return out
	}
	// Admission (mandate §6, IF-1): the machine's pinned standard check, on the exact commit, before any command the
	// app supplies (its fingerprints, setup, other checks or steps). A repository without it is refused.
	if why, adm, err := standardAdmission(repo, sha, cfg, rkey, logDir, started+stepTimeoutS); err != nil {
		return stop("could not run the standard check", err)
	} else if why != "" {
		out["status"], out["error"], out["admission"] = "refused", why, adm
		return out
	}
	// A check that runs go itself (this repository's own: go run ./selfcheck) runs only with Go's door in place
	// (reviewer 7662564854). Go QA after Class A needs none (G20).
	runsGo := []string{}
	for _, check := range cfg.Checks {
		if _, runs := checkGoPolicy(check.Cmd); runs {
			runsGo = append(runsGo, "check "+check.ID)
		}
	}
	if why := gotoolUsable(); len(runsGo) > 0 && why != "" {
		out["status"], out["error"] = "refused", strings.Join(runsGo, ", ")+" run Go, and "+why+": no Class A ran"
		return out
	}
	if err := cfg.checkContext(to, only); err != nil {
		return stop("could not fingerprint the machine", err)
	}
	// Run compile-free Class A checks even when a later compile/package step lacks a program on this machine (L105),
	// so static check failures and missing step programs are named together in one answer while zero build steps run.
	var missingErr string
	if missing := cfg.missingPrograms(to, only); len(missing) > 0 {
		missingErr = "nothing ran: programs the steps need are not on this machine: " + strings.Join(missing, "; ")
	}
	classA, err := classARun(repo, sha, cfg, rkey, logDir, started+stepTimeoutS)
	if err != nil {
		return stop("could not move the check copy to the commit", err)
	}
	out["class_a"] = classA
	if missingErr != "" {
		out["status"] = "error"
		out["error"] = missingErr
		return out
	}
	tree, err := treeOf(repo, sha)
	if err != nil {
		return stop("could not bind Class A to the tree", err)
	}
	out["tree"] = tree
	verdict, err := writeVerdict(rkey, sha, tree, cfg.digest(), classA)
	if err != nil {
		return stop("could not persist Class A verdict", err)
	}
	if classA["status"] != "pass" {
		out["status"] = "class-a-failed"
		return out
	}
	if stageIndex(to) >= 1 {
		if lib, crate := missingHostLibrary(repo, sha, cfg, wanted); lib != "" {
			out["status"], out["outcome"], out["jobs"] = "error", "infrastructure", []M{}
			out["error"] = fmt.Sprintf("missing host system library %q required by %s", lib, crate)
			return out
		}
	}
	if dispatch && to != "check" {
		if _, why := remoteSource(repo, sha); why != "" {
			out["status"], out["error"] = "refused", why
			out["dispatch"] = M{"status": "refused", "workflow": cfg.CI.Workflow, "reason": why}
			return out
		}
	}
	jobs, cached, busy, kept := []M{}, []string{}, []M{}, M{}
	type planned struct {
		ws    string
		toRun []string
	}
	var todo []planned
	var goWanted []*Workspace // run directly after Class A, never queued (goQA, G20)
	plans := map[string][]planStep{}
	if to != "check" {
		for i := range cfg.Workspaces {
			ws := &cfg.Workspaces[i]
			if len(wanted) > 0 && !wanted[ws.ID] {
				continue
			} else if ws.Kind == "go" {
				goWanted = append(goWanted, ws)
				if len(ws.Build) == 0 || stageIndex(to) < stageIndex("build") {
					continue
				}
			}
			steps, err := workspacePlan(repo, sha, cfg, ws, to, false)
			if err != nil {
				return stop("could not read the workspace's inputs", err)
			}
			toRun := []string{}
			for _, step := range steps {
				if step.Run {
					toRun = append(toRun, step.Name)
				}
			}
			if held := holder(rkey, ws.ID, to, sha); held != nil {
				busy = append(busy, held)
				continue
			}
			if len(toRun) == 0 {
				cached = append(cached, ws.ID)
				var outputs []M // where what it made is kept, and its digests: a cached workspace has no job to say so
				for _, step := range steps {
					if s := stored(step); s != nil {
						outputs = append(outputs, s)
					}
				}
				if len(outputs) > 0 {
					kept[ws.ID] = outputs
				}
				continue
			}
			todo = append(todo, planned{ws.ID, toRun})
			plans[ws.ID] = steps
		}
	}
	out["cached"] = cached
	if len(kept) > 0 {
		out["stored"] = kept
	}
	if len(busy) > 0 {
		// Nothing of this request is queued.
		out["status"], out["busy"] = "busy", busy
		return out
	}
	deadline := started + stepTimeoutS
	out["deadline"] = deadline // the one deadline, carried to CI's run (G16)
	release := func() {}       // the admission lock, given back once this request's jobs are queued, never held through Go QA
	defer func() { release() }()
	if len(todo) > 0 {
		// What is queued is read and this request queued under one lock of the machine's, so two requests cannot
		// both be admitted on the same reading (G16: either arrival order).
		admission := &OsLock{path: p("state", "admission.lock")}
		for !admission.acquire() {
			if now() >= deadline {
				return stop("could not be admitted", fmt.Errorf("the request's deadline passed while another was being admitted"))
			}
			time.Sleep(20 * time.Millisecond)
		}
		release = sync.OnceFunc(admission.release)
		for _, item := range todo {
			if held := holder(rkey, item.ws, to, sha); held != nil {
				out["status"], out["busy"] = "busy", []M{held}
				return out
			}
		}
		seconds, unknown := estimate(rkey, cfg, plans)
		waiting, ahead, untimedAhead := queuedSeconds()
		out["estimate"] = M{"seconds": round3(seconds), "queued_ahead": round3(waiting), "spent": round3(now() - started),
			"never_timed": unknown, "deadline": deadline}
		// Work never timed on this machine (an empty home's first build) has no estimate to be weighed by, so it is
		// admitted only alone, and once queued it counts at all its request's time (queuedSeconds): either order, it
		// never runs beside other work. The request's one deadline still bounds it, queued or running (G16).
		if len(unknown) > 0 && ahead > 0 {
			out["status"] = "refused"
			out["error"] = fmt.Sprintf("never-timed: %s %s never been timed on this machine, so it runs only alone, and %d job(s) are queued or running; nothing was queued",
				strings.Join(unknown, ", "), either(len(unknown) == 1, "has", "have"), ahead)
			return out
		}
		if untimedAhead > 0 { // however long it has been queued or running, and however cheap this request (reviewer 7659011894)
			out["status"] = "refused"
			out["error"] = fmt.Sprintf("never-timed: %d job(s) of work never timed on this machine are queued or running, and such work runs only alone; nothing was queued", untimedAhead)
			return out
		}
		if now()-started+waiting+seconds > stepTimeoutS {
			out["status"] = "refused"
			out["error"] = fmt.Sprintf("over-60m: this request is estimated at %.0f s, behind %.0f s of queued work, after %.0f s already spent, over the %d s any request may take (G16); nothing was queued",
				seconds, waiting, now()-started, stepTimeoutS)
			return out
		}
	}
	for _, item := range todo {
		part, unknown := estimate(rkey, cfg, map[string][]planStep{item.ws: plans[item.ws]})
		id, err := enqueue(repo, rkey, sha, item.ws, to, cfg.digest(), verdict, deadline, part, len(unknown) > 0)
		if err != nil {
			return stop("could not queue the job", err)
		}
		jobs = append(jobs, M{"job": id, "workspace": item.ws, "steps": item.toRun, "new": true})
	}
	out["jobs"] = jobs
	out["status"] = either(len(jobs) > 0, "queued", "pass")
	release()
	if len(goWanted) > 0 && stageIndex(to) > stageIndex("check") {
		producers := make(map[string]string, len(jobs))
		for _, job := range jobs {
			producers[str(job, "workspace")] = str(job, "job")
		}
		*qa = func(until float64) []M {
			return goQA(repo, sha, cfg, rkey, goWanted, min(deadline, until), producers)
		}
	}
	return out
}
