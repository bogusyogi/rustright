// Gate pipeline admission and verified cache reuse.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// Keep the first failed predicate and never probe later files after a miss.
func reuseDecision(record string, setup, runner bool, current, kept, stored func() bool) string {
	switch {
	case record != "hit":
		return record
	case !setup:
		return "setup_invalid"
	case runner && !current():
		return "target_key_mismatch"
	case runner && !kept():
		return "test_executables_not_kept"
	case !stored():
		return "outputs_not_stored"
	}
	return "hit"
}

type planStep struct {
	cacheReason string // local observation only, excluded from JSON and cache keys
	Name        string
	Class       string
	Cmd         string
	Outputs     []string
	Key         string
	Inputs      [][2]string
	Extra       Extra
	Hit         bool
	Run         bool
}

// workspaceTagsDigest keys a workspace on the repository's tags only when it reads them.
func workspaceTagsDigest(repo, sha string, ws *Workspace) (string, error) {
	readsTags := func(text string) bool {
		return strings.Contains(text, "packed-refs") || strings.Contains(text, "refs/tags") ||
			strings.Contains(text, "git describe") || strings.Contains(text, "git tag") ||
			strings.Contains(text, `"git"`) && (strings.Contains(text, `"describe"`) || strings.Contains(text, `"tag"`))
	}
	readsCommand := func(st Step) bool { return readsTags(st.Cmd) }
	reads := slices.ContainsFunc([][]Step{ws.B, ws.Build, ws.Package, ws.Tests}, func(steps []Step) bool { return slices.ContainsFunc(steps, readsCommand) })
	entries, err := commitEntries(repo, sha)
	if err != nil {
		return "", err
	}
	files, err := indexedFiles(entries, either(len(ws.Reads) > 0, ws.Reads, []string{ws.Dir}), true, "build.rs")
	if err != nil {
		return "", err
	}
	reader := blobReader{repo: repo, blobs: make(map[string]string)}
	defer reader.close()
	for _, f := range files {
		if !reads {
			_, reader.blobs[f[0]], _ = strings.Cut(f[1], ":")
			reads = readsTags(reader.read(f[0]))
			if reader.err != nil {
				return "", fmt.Errorf("reading %s: %w", f[0], reader.err)
			}
		}
	}
	if !reads {
		return "", nil
	}
	tags, err := gitRun(repo, nil, "", "for-each-ref", "--format=%(objectname) %(refname)", "refs/tags")
	return sha256Hex([]byte("tags:" + tags)), err
}

// Plan only necessary steps; a runner also needs the shared target and setup to hold the build, a reader (`gate stored`) only the commit's own record and outputs.
func workspacePlan(repo, sha string, cfg *Config, ws *Workspace, to string, runner bool) ([]planStep, error) {
	// A step that declares its own reads is keyed on them, not the workspace's (D11): a file only one step reads reruns only that step.
	// A narrower step override must retain the manifest inputs of the workspace
	// and its selected dependencies even when all named sources are unchanged.
	var manifests []string
	if (ws.Kind == "cargo" || ws.Kind == "") && slices.ContainsFunc(classes, func(class string) bool {
		return slices.ContainsFunc(ws.steps(class), func(s Step) bool { return len(s.Reads) > 0 })
	}) {
		for rel := range cfg.committed {
			if path.Base(rel) == "Cargo.toml" && slices.ContainsFunc(ws.Reads, func(read string) bool {
				read = cleanOrDot(read)
				return read == "." || read == rel || strings.HasPrefix(rel, read+"/") || strings.HasPrefix(read, path.Dir(rel)+"/")
			}) {
				manifests = append(manifests, rel)
			}
		}
		slices.Sort(manifests)
	}
	readsOf := func(s Step) []string {
		reads := either(len(s.Reads) > 0, s.Reads, ws.Reads)
		if ws.Kind == "cargo" || ws.Kind == "" {
			if len(s.Reads) > 0 {
				for _, rel := range manifests {
					if !slices.Contains(reads, rel) {
						reads = append(reads[:len(reads):len(reads)], rel)
					}
				}
			}
			if cargo, ok := parseCargoTest(s.Cmd); ok {
				for i := 0; i+1 < len(cargo.sel); i++ {
					flag, name := cargo.sel[i], cargo.sel[i+1]
					if flag == "--manifest-path" || flag == "--config" && !strings.Contains(name, "=") {
						rel := path.Join(ws.Dir, name)
						if !slices.Contains(reads, rel) {
							reads = append(reads[:len(reads):len(reads)], rel)
						}
					}
				}
			}
			// Step-specific reads cannot opt out of Cargo's implicit inputs.
			for dir := cleanOrDot(ws.Dir); ; dir = path.Dir(dir) {
				for _, name := range []string{"Cargo.toml", "Cargo.lock", ".cargo/config", ".cargo/config.toml", "rust-toolchain", "rust-toolchain.toml"} {
					if rel := path.Join(dir, name); cfg.committed[rel] && !slices.Contains(reads, rel) {
						reads = append(reads[:len(reads):len(reads)], rel)
					}
				}
				if dir == "." || dir == "/" {
					break
				}
			}
		}
		return reads
	}
	ctx := cfg.workspaceContext(ws)
	setup, err := setupKeys(repo, sha, ws.Setup, ws.setupOwner(), ctx)
	if err != nil {
		return nil, err
	}
	tags, err := workspaceTagsDigest(repo, sha, ws)
	if err != nil {
		return nil, err
	}
	extra := Extra{Dir: cleanOrDot(ws.Dir), Setup: setup, Context: ctx, Tags: tags}
	if len(ws.Inputs) > 0 {
		refs, err := inputRefs(repo, sha, cfg, ws)
		if err != nil {
			return nil, err
		}
		extra.Staged = digestOf(refs)
	}
	last := stageIndex(to)
	lastBuilt, setupOK, target := M{}, true, ""
	if runner {
		if rkey, err := repoKey(repo); err == nil {
			target = outputsDir(rkey, ws.ID)
			setupOK = setupIntact(ws.Setup, setup, filepath.Join(repo, filepath.FromSlash(ws.Dir)), setupMarks(rkey, repo, ws.setupOwner()))
			marker := filepath.Join(target, ".gate-last-built.json") // it disappears with the live target
			lastBuilt = readJSON(marker)
			used(marker, p("builds", rkey))
		}
	}
	// Tests are keyed on what built what they test: the b and build steps' commands and reads. A package step's command is not theirs.
	var steps []planStep
	var builds, built []string
	for _, class := range classes[:2] {
		for _, step := range ws.steps(class) {
			builds = append(builds, workspaceKeyedCmd(step.Cmd, ws.OnePass, cfg.Env, filepath.Join(repo, ws.Dir)))
			built = append(built, readsOf(step)...)
		}
	}
	ids := map[string][][2]string{} // asked of git once for each set of reads
	rootKey := sync.OnceValues(func() (string, error) {
		root, err := cfg.rootFor(repo, sha)
		return root.memberKey(ws), err
	})
	verdictTree := sync.OnceValue(func() string { tree, _ := treeOf(repo, sha); return tree })
	for _, class := range classes {
		if class == "test" {
			extra.Builds, extra.BuildProof = digestOf(builds), buildOutputProof(steps)
		}
		if class != "test" && stageIndex(class) > last {
			continue
		}
		for n, step := range ws.steps(class) {
			// A build may stamp a binary before packaging. The same tree can have several commits.
			extra.Revision = either(class == "package" || strings.Contains(strings.ToUpper(step.Cmd), "GATE_COMMIT"), sha, "")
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
			if (class == "b" || class == "build") && len(step.Reads) == 0 && jointName(ws) != "" && ownRecipe(ws, step.Cmd) && !strings.HasSuffix(step.Cmd, " --doc") {
				key, err := rootKey()
				if err != nil {
					return nil, err
				}
				inputs = scopedRoot(inputs, key)
			}
			k := cacheKey(class, ws.ID, workspaceKeyedCmd(step.Cmd, ws.OnePass, cfg.Env, filepath.Join(repo, ws.Dir)), inputs, extra)
			recordDecision := cacheRecordDecision(readJSON(cachePath(k)), k, func(record M) bool {
				from := str(record, "first_commit") // GATE_COMMIT is visible even to helpers; retain only the selected revision or its uncommitted tree verdict.
				return class != "test" || from != "" && (from == sha || from == verdictTree() && cfg.firstDirtyCommit(repo, sha, str(record, "dirty_anchor")))
			})
			// Reuse only when the verified current target holds this step's build for this key (whichever commit was built there since), and its stored outputs are intact.
			reason := reuseDecision(recordDecision, setupOK, class != "test" && runner,
				func() bool { return str(lastBuilt, stepName(class, n)) == k },
				func() bool { return testExesKept(target, step.Cmd, true) },
				func() bool { return len(step.Outputs) == 0 || outputsStored(k, step.Outputs) })
			hit := reason == "hit"
			entry := planStep{Name: fmt.Sprintf("%s:%d", class, n+1), Class: class, Cmd: step.Cmd,
				Outputs: step.Outputs, Key: k, Inputs: inputs, Extra: extra, Hit: hit, Run: !hit, cacheReason: reason}
			steps = append(steps, entry)
		}
	}
	return steps, nil
}

// Match the immediately newer local commit after the unique observed reflog entry.
func (c *Config) firstDirtyCommit(repo, sha, anchor string) bool {
	if anchor == "" {
		return false
	}
	c.reflogOnce.Do(func() { c.reflog = checkoutLog(repo) })
	if anchor == "unborn" && len(c.reflog) > 0 {
		root := strings.SplitN(c.reflog[len(c.reflog)-1], "\t", 4)
		return len(root) == 4 && root[0] == sha && root[1] == "" && strings.HasPrefix(root[3], "commit (initial): ")
	}
	match := func(line string) bool { return sha256Hex([]byte(line)) == anchor }
	at := slices.IndexFunc(c.reflog, match)
	if at < 1 || slices.ContainsFunc(c.reflog[at+1:], match) {
		return false
	}
	base, _, _ := strings.Cut(c.reflog[at], "\t")
	next := strings.SplitN(c.reflog[at-1], "\t", 4)
	return len(next) == 4 && next[0] == sha && (next[1] == base || strings.HasPrefix(next[1], base+" ")) &&
		(strings.HasPrefix(next[3], "commit: ") || strings.HasPrefix(next[3], "commit (merge): "))
}

// buildOutputProof binds downstream tests and packages to the sealed bytes their declared producers made.
func buildOutputProof(steps []planStep) string {
	var sums [][2]string
	for _, s := range steps {
		if (s.Class == "b" || s.Class == "build") && len(s.Outputs) > 0 {
			sums = append(sums, [2]string{s.Key, fileDigest(sumsFile(s.Key))})
		}
	}
	return either(len(sums) == 0, "", digestOf(sums))
}

// Explicit compiler selection needs evidence newer than the legacy default-compiler proof.
func workspaceKeyedCmd(cmd string, onePass bool, env []string, cwd string) string {
	key := keyedCmd(cmd, onePass)
	c, ok := parseCargoTest(cmd)
	if !ok || !c.noRun {
		return key
	}
	// Old default producers could have retained zero programs without checking
	// doctest-only members. Their matching downstream verdicts must also miss.
	if len(c.kinds) == 0 && !c.doc && c.format != "\x00" {
		key += "\x00workspace-doctest-selection-v2"
	}
	explicit := slices.ContainsFunc(env, func(name string) bool { return strings.EqualFold(name, "RUSTC") })
	for i := 0; i+1 < len(c.vars); i += 2 {
		explicit = explicit || strings.EqualFold(c.vars[i], "RUSTC")
	}
	if !explicit {
		return key
	}
	effective := stepEnv(env).overlay(true, c.vars...)
	selected := selectedCompiler(effective, cwd)
	return key + "\x00retained-selected-rustc:" + fileDigest(selected)
}

// Resolve the compiler in the command's environment, including inline PATH.
func selectedCompiler(env Env, cwd string) string {
	name := env["RUSTC"]
	if name == "" {
		return ""
	}
	dirs := filepath.SplitList(env["PATH"])
	if strings.ContainsAny(name, "/\\") || filepath.IsAbs(name) {
		dirs = []string{cwd}
	}
	extensions := []string{""}
	if runtime.GOOS == "windows" && filepath.Ext(name) == "" {
		extensions = filepath.SplitList(env["PATHEXT"])
		if len(extensions) == 0 {
			extensions = []string{".com", ".exe", ".bat", ".cmd"}
		}
		extensions = append(extensions, "")
	}
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(cwd, dir)
		}
		bin := name
		if !filepath.IsAbs(bin) {
			bin = filepath.Join(dir, bin)
		}
		for _, ext := range extensions {
			path := bin + ext
			if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() && (runtime.GOOS == "windows" || st.Mode()&0111 != 0 || strings.ContainsAny(name, "/\\")) {
				return path
			}
		}
	}
	return ""
}

// keyedCmd is a step's command as its key and its diagnosis see it: the signing programs it names, and one pass
// (clippy as the compiler) when the workspace asks for it. The build of a library's own tests runs its doctests with --locked since 0.6.37: a pass from before is none of that.
func keyedCmd(cmd string, onePass bool) string {
	c, cargo := parseCargoTest(cmd)
	keeps := cargo && c.noRun && !c.doc && c.format != "\x00"
	hostLibdir := keeps && (c.target == "host-tuple" || c.target == "" && len(c.vars) != 0 && (Env{}).overlay(true, c.vars...)["CARGO_BUILD_TARGET"] == "host-tuple")
	nativeEnvProof := runtime.GOOS == "windows" && cargo && len(c.vars) > 0 && (keeps || !c.noRun && !c.doc && c.format != "\x00")
	return cmd + either(hostLibdir, "\x00retained-host-libdir", "") + either(nativeEnvProof, "\x00retained-native-env", "") + either(cargo && (c.doc || !c.noRun || keeps), either(c.noRun, "\x00retained-test-scope", "\x00current-retained-test-scope"), "") + either(cargo && c.offline && (keeps || c.doc), "\x00doctests-offline", "") + either(onePass, "\x00one-pass", "") + either(keeps && (len(c.kinds) == 0 || slices.Contains(c.name, "")), "\x00doctests --locked", "")
}

// outputsDir is a workspace's own CARGO_TARGET_DIR: its outputs, never another workspace's.
func outputsDir(rkey, wsID string) string { return p("builds", rkey, "out", wsID) }

// fileEvidence is every file below root as a sealed output: its digest and mode, or the link it is. A file the gate
// cannot read is an error, not a gap.
func fileEvidence(root string, artifactRoots []string, outputs ...string) (M, error) {
	type file struct {
		rel, path, value string
		mode             os.FileMode
	}
	var found []*file
	visit := func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if err != nil || info.IsDir() && !slices.ContainsFunc(artifactRoots, func(output string) bool {
			output = filepath.ToSlash(filepath.Clean(filepath.FromSlash(output)))
			return output == "." || rel == output || strings.HasPrefix(rel, output+"/")
		}) {
			return err
		}
		one := &file{rel: rel, path: path, mode: info.Mode()}
		switch {
		case one.mode.IsDir():
			one.value = artifactDirectory
		case !one.mode.IsRegular():
			link, err := os.Readlink(path)
			if err != nil {
				return fmt.Errorf("%s is not a regular file", rel)
			}
			one.value = "link to " + link
		}
		found = append(found, one)
		return nil
	}
	if len(outputs) == 0 {
		outputs = []string{"."}
	}
	for _, rel := range outputs {
		if err := filepath.Walk(filepath.Join(root, filepath.FromSlash(rel)), visit); err != nil {
			return nil, err
		}
	}
	// Read side by side: one by one an app's node_modules took 35 seconds on the Dell, before and after its lint (23 December 2026).
	var next atomic.Int64
	var readers sync.WaitGroup
	for range min(runtime.NumCPU(), len(found)) {
		readers.Go(func() {
			for n := next.Add(1) - 1; n < int64(len(found)); n = next.Add(1) - 1 {
				if one := found[n]; one.value == "" {
					one.value = fileDigest(one.path)
				}
			}
		})
	}
	readers.Wait()
	files := M{}
	for _, one := range found {
		if one.value == "" {
			return nil, fmt.Errorf("%s could not be read", one.rel)
		}
		files[one.rel] = one.value + either(one.mode.IsRegular(), ":"+one.mode.String(), "")
	}
	return files, nil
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

func stepName(class string, n int) string { return fmt.Sprintf("%s:%d", class, n+1) }

const artifactDirectory = "directory" // internal topology, not a digest or a mode

func sumsFile(k string) string { return p("artifacts", k+".sums.json") }

func sealedOutputs(k, part string) M {
	seal := readJSON(sumsFile(k))
	live, _ := seal["live"].(M)
	stored, _ := seal["stored"].(M)
	return either(len(live) != len(stored), nil, either(part == "live", live, stored))
}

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
	for i, in := range ws.Inputs {
		if slices.Contains(ws.Inputs[:i], in) {
			continue // the same selected output occupies one staging path
		}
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
				if step.Hit { // the producer plan verified the verdict and the stored files
					sum := str(sealedOutputs(step.Key, "stored"), in.Output)
					if sum == "" || sum == artifactDirectory || strings.HasPrefix(sum, "link to ") { // a folder's sums are its files'; a link has none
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
	sums := sealedOutputs(step.Key, "stored")
	if len(step.Outputs) == 0 || len(sums) == 0 {
		return nil
	}
	maps.DeleteFunc(sums, func(_ string, value any) bool { return value == artifactDirectory }) // Each decode gives this call its own map.
	for rel, v := range sums {
		value, _ := v.(string)
		digest, _, _ := strings.Cut(value, ":") // public hashes omit the recorded mode
		sums[rel] = either(strings.HasPrefix(value, "link to "), value, digest)
	}
	return M{"step": step.Name, "class": step.Class, "folder": p("artifacts", step.Key), "sha256": sums}
}

// Check all declared paths and the complete stored file digest map before allowing reuse.
func outputsStored(k string, outputs []string) bool {
	if len(outputs) == 0 || slices.ContainsFunc(outputs, func(rel string) bool { return !exists(p("artifacts", k, rel)) }) {
		return false
	}
	want := sealedOutputs(k, "stored")
	if len(want) == 0 {
		return false
	}
	got, err := fileEvidence(p("artifacts", k), outputs)
	return err == nil && reflect.DeepEqual(want, got) && used(p("artifacts", k), sumsFile(k))
}
