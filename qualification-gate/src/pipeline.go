// Gate pipeline admission and verified cache reuse.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

type planStep struct {
	Name    string
	Class   string
	Cmd     string
	Outputs []string
	Key     string
	Inputs  [][2]string
	Extra   Extra
	Hit     bool
	Run     bool
}

// workspaceTagsDigest keys a workspace on the repository's tags only when it reads them.
func workspaceTagsDigest(repo, sha string, ws *Workspace) (string, error) {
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
	// P005: an error while the files or a build script are read is the plan's error, not a plan without tags
	scope := either(len(ws.Reads) > 0, ws.Reads, []string{ws.Dir})
	if reads { // the tags are read already: no build script is looked for, only the refusal of a submodule under the scope
		tree, err := commitTreeOf(repo, sha)
		if err != nil {
			return "", err
		} else if err := submoduleUnder(tree, scope); err != nil {
			return "", err
		}
	} else {
		files, err := lsFiles(repo, sha, scope)
		if err != nil {
			return "", err
		}
		for _, f := range files {
			if filepath.Base(f[0]) != "build.rs" {
				continue
			}
			text, ok := readCommitFile(repo, sha, f[0])
			if !ok {
				return "", fmt.Errorf("%s could not be read at %s, so the tags it may read are unknown", f[0], sha)
			}
			reads = readsTags(text)
			if reads {
				break
			}
		}
	}
	if !reads {
		return "", nil
	}
	tags, err := gitRun(repo, nil, "", "for-each-ref", "--format=%(objectname) %(refname)", "refs/tags")
	if err != nil {
		return "", fmt.Errorf("the tags of %s could not be read: %v", repo, err)
	}
	return sha256Hex([]byte("tags:" + tags)), nil
}

// Plan only necessary steps; a runner also needs the shared target and setup to hold the build, a reader (`gate stored`) only the commit's own record and outputs.
func workspacePlan(repo, sha string, cfg *Config, ws *Workspace, to string, runner bool) ([]planStep, error) {
	// A step that declares its own reads is keyed on them, not the workspace's (D11): a file only one step reads reruns only that step.
	readsOf := func(s Step) []string { return either(len(s.Reads) > 0, s.Reads, ws.Reads) }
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
	lastBuilt := M{}
	setupOK := func() bool { return true } // asked only where a stored pass needs it: setupIntact hashes the setup's outputs
	rkey, keyErr := repoKey(repo)
	if keyErr == nil {
		base := p("builds", rkey)
		var checked, intact bool
		setupOK = func() bool {
			if !checked {
				intact, checked = setupIntact(repo, sha, ws.Setup, filepath.Join(repo, filepath.FromSlash(ws.Dir)), setupMarks(rkey, repo, ws.setupOwner()), ws.setupOwner(), ctx), true
			}
			return intact
		}
		marker := lastBuiltFile(rkey, ws.ID)
		lastBuilt = readJSON(marker)
		used(marker, base)
	}
	// Tests are keyed on what built what they test: the b and build steps' commands and reads. A package step's command is not theirs.
	var steps []planStep
	var builds, built []string
	for _, class := range classes[:2] {
		for _, step := range ws.steps(class) {
			builds = append(builds, keyedCmd(step.Cmd, ws.OnePass))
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
			k := cacheKey(class, ws.ID, keyedCmd(step.Cmd, ws.OnePass), inputs, extra)
			passed := cacheGet(k)
			// Reuse only when the verified current target holds this step's build for this key (whichever commit was built there since), and its stored outputs are intact.
			hit := passed && (!runner || setupOK()) // a build reuses only what setup left in the target; a stored answer needs only the record and the stored outputs
			if class != "test" && runner {          // tests reuse their verdict after compiler capacity is released
				hit = hit && str(lastBuilt, stepName(class, n)) == k && testExesKept(outputsDir(rkey, ws.ID), step.Cmd)
			}
			// A step's declared outputs, a test step's too, must still be what was stored (Savant B1, 13 December:
			// a test's deleted or altered output was answered as stored).
			hit = hit && (len(step.Outputs) == 0 || outputsStored(k, step.Outputs))
			// A stored pass counts only while the files its units read (inside the repository, ignored or not) still hold the sums it recorded:
			// else the step is planned to run, and readsStandA says which file changed (26 December 2026).
			if hit && listsReadsA(ws, step.Cmd) && !readsStandA(repo, k) {
				hit = false
			}
			if passed && !hit && runner { // P006: a stored pass for this key that cannot be used is named, with the part that differs
				part := either(!setupOK(), "the setup it was built on is not as it was", either(class != "test" && str(lastBuilt, stepName(class, n)) != k,
					"the target holds no result of this build", "a stored output is missing or changed"))
				eprint(fmt.Sprintf("miss: %s %s: a stored pass has this key, but %s, so it runs again", ws.ID, stepName(class, n), part))
			}
			entry := planStep{Name: fmt.Sprintf("%s:%d", class, n+1), Class: class, Cmd: step.Cmd,
				Outputs: step.Outputs, Key: k, Inputs: inputs, Extra: extra, Hit: hit, Run: !hit}
			steps = append(steps, entry)
		}
	}
	// A Rust step whose listed file changed runs, and so does every earlier step of this plan that is neither a test nor Rust (26 December 2026).
	for _, reason := range rerunChangedA(repo, steps) {
		eprint(fmt.Sprintf("gate: %s: %s", ws.ID, reason))
	}
	return steps, nil
}

// keyedCmd is a step's command as its key and its diagnosis see it: the signing programs it names, and one pass
// (clippy as the compiler) when the workspace asks for it. The build of a library's own tests runs its doctests with --locked since 0.6.37: a pass from before is none of that.
func keyedCmd(cmd string, onePass bool) string {
	_, c, keeps := noRunCommand(cmd)
	return cmd + either(onePass, "\x00one-pass", "") + either(keeps && (len(c.kinds) == 0 || slices.Contains(c.name, "")), "\x00doctests --locked", "")
}

// outputsDir is a workspace's own CARGO_TARGET_DIR: its outputs, never another workspace's.
func outputsDir(rkey, wsID string) string { return p("builds", rkey, "out", wsID) }

// Target-local markers disappear when a target is removed.
func lastBuiltFile(rkey, wsID string) string {
	return filepath.Join(outputsDir(rkey, wsID), ".gate-last-built.json")
}

// fileEvidence is every file below root as a sealed output: its digest and mode, or the link it is. A file the gate
// cannot read is an error, not a gap.
func fileEvidence(root string) (M, error) {
	type file struct {
		rel, path, value string
		mode             os.FileMode
	}
	var found []*file
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || info.IsDir() {
			return err
		}
		one := &file{rel: rel, path: path, mode: info.Mode()}
		if !one.mode.IsRegular() {
			link, err := os.Readlink(path)
			if err != nil {
				return fmt.Errorf("%s is not a regular file", rel)
			}
			one.value = "link to " + link
		}
		found = append(found, one)
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Read side by side: one by one an app's node_modules took 35 seconds on the Dell, before and after its lint (23 December 2026).
	var next atomic.Int64
	var readers sync.WaitGroup
	for range runtime.NumCPU() {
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
		files[filepath.ToSlash(one.rel)] = one.value + either(one.mode.IsRegular(), ":"+one.mode.String(), "")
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
func outputSums(root string) M {
	files, err := fileEvidence(root)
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
				sum, folder := producerSumA(step, in.Output) // the producer's plan decides: a producer that runs has no sum yet (26 December 2026)
				if folder {
					return nil, fmt.Errorf("input %s of %s is a folder or a link: an input is one file", in.Output, in.Workspace)
				}
				ref.Sha256 = sum
			}
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

// producerSumA is the stored sum of one output of a producer step, for a consumer's input. A producer that is not a hit for this commit (it runs,
// because its key, its stored outputs or its list of read files say so) gives "": what it stored is an old output, so the input is not made yet.
// folder is true when a hit producer has no sum for the output: a folder or a link, which an input is not (26 December 2026).
func producerSumA(step planStep, rel string) (sum string, folder bool) {
	if !step.Hit {
		return "", false
	}
	value := str(readJSON(sumsFile(step.Key)), rel)
	if value == "" || strings.HasPrefix(value, "link to ") {
		return "", true
	}
	sha, _, _ := strings.Cut(value, ":")
	return sha, false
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
