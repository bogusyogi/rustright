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
	"slices"
	"strings"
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
	if len(ws.Inputs) > 0 {
		refs, err := inputRefs(repo, sha, cfg, ws)
		if err != nil {
			return nil, err
		}
		extra.Staged = digestOf(refs)
	}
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
	}
	// Tests are keyed on what built what they test: the b and build steps'
	// commands and reads. A package step's command is not theirs.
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
				Outputs: step.Outputs, Key: k, Inputs: inputs, Extra: extra, Hit: hit, Run: !hit}
			switch {
			case hit:
			case passed:
				entry.Why = either(setupOK, "its stored output is missing or no longer what was stored", "what a setup step left is missing or changed")
			default:
				entry.Why = whyMissed(class, stepIdent(rkey, ws.ID, entry.Name), keyedCmd(step.Cmd, ws.OnePass), inputs, extra)
			}
			steps = append(steps, entry)
		}
	}
	return steps, nil
}

// keyedCmd is a step's command as its key and its diagnosis see it: the signing programs it names, and one pass
// (clippy as the compiler) when the workspace asks for it.
func keyedCmd(cmd string, onePass bool) string {
	return cmd + either(onePass, "\x00one-pass", "")
}

// outputsDir is a workspace's own CARGO_TARGET_DIR: its outputs, never another workspace's. (The gate before RR-02
// kept a workspace's intermediate files there too, in builds/<repo>/target/<workspace>; that folder is left alone.)
func outputsDir(rkey, wsID string) string { return p("builds", rkey, "out", wsID) }

// Target-local markers disappear when a target is removed.
func lastBuiltFile(rkey, wsID string) string {
	return filepath.Join(outputsDir(rkey, wsID), ".gate-last-built.json")
}

// fileEvidence is every file below root as a sealed output: its digest and mode, or the link it is. A file the gate
// cannot read is an error, not a gap.
func fileEvidence(root string) (M, error) {
	files := M{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		link, err := os.Readlink(path)
		value := "link to " + link
		if err != nil {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("%s is not a regular file", rel)
			}
			if value = fileDigest(path); value == "" {
				return fmt.Errorf("%s could not be read", rel)
			}
			value += ":" + info.Mode().String()
		}
		files[filepath.ToSlash(rel)] = value
		return nil
	})
	return files, err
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
