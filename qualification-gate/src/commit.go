// Everything the gate asks git: which commit, is the tree clean, the ids of the files a step reads.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
)

// Variables that would point git at some other repository. The gate's own git calls never inherit them.
var gitOwn = map[string]bool{"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_INDEX_FILE": true,
	"GIT_OBJECT_DIRECTORY": true, "GIT_COMMON_DIR": true, "GIT_NAMESPACE": true,
	"GIT_PREFIX": true, "GIT_ALTERNATE_OBJECT_DIRECTORIES": true} // P209: the alternates and every GIT_CONFIG_* setting are the caller's too

func gitEnv(extra map[string]string) []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !gitOwn[strings.ToUpper(name)] && !strings.HasPrefix(strings.ToUpper(name), "GIT_CONFIG_") {
			env = append(env, kv)
		}
	}
	for k, v := range extra {
		env = append(env, k+"="+v)
	}
	return env
}

// fixedAnswers holds, for this process, what git answered to questions whose answer cannot change: where a repository keeps its git files, and what a commit named by its
// full id holds. Each question was a process of its own, about 50 ms on Windows, and one request asked dozens of them.
var fixedAnswers sync.Map

func fixed(env map[string]string, stdin string, args []string) bool {
	named := func(text string) bool {
		_, err := hex.DecodeString(text[:min(len(text), 40)])
		return len(text) >= 40 && err == nil
	}
	switch {
	case len(env) > 0 || len(args) < 2:
		return false
	case args[0] == "rev-parse" && (args[1] == "--git-common-dir" || args[1] == "--absolute-git-dir"):
		return true
	case args[0] == "cat-file" && args[1] == "--batch-check":
		return stdin != "" && !slices.ContainsFunc(splitLines(stdin), func(q string) bool { return !named(q) })
	}
	return (args[0] == "ls-tree" || args[0] == "show" || args[0] == "rev-parse") && slices.ContainsFunc(args[1:], named)
}

func gitRun(repo string, env map[string]string, stdin string, args ...string) (string, error) {
	key := repo + "\x00" + strings.Join(args, "\x00") + "\x00" + stdin
	if known, ok := fixedAnswers.Load(key); ok && len(env) == 0 { // P209: an answer stored without the caller's env is not this call's
		return known.(string), nil
	}
	c := exec.Command(gitProgram(), append([]string{"-C", repo}, args...)...)
	c.Env = gitEnv(env)
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}
	var out, errOut bytes.Buffer
	c.Stdout, c.Stderr = &out, &errOut
	if quiet(c); !slices.Contains(args, "status") && !slices.Contains(args, "add") { // these may run a filter of the repository's, which would open a window
		noConsole(c)
	}
	err := c.Run()
	if err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			return "", fmt.Errorf("git could not be started: %v", err)
		}
		msg := strings.TrimSpace(errOut.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		if msg == "" {
			msg = "git " + strings.Join(args, " ") + " failed"
		}
		return "", fmt.Errorf("%s", msg)
	}
	if fixed(env, stdin, args) {
		fixedAnswers.Store(key, out.String())
	}
	return out.String(), nil
}

// gitProgram is git itself: what stands on PATH on Windows is a small program that starts it, and costs a third more.
var gitProgram = sync.OnceValue(func() string {
	found, err := exec.LookPath("git")
	if own := filepath.Join(filepath.Dir(filepath.Dir(found)), "mingw64", "bin", "git.exe"); err == nil && runtime.GOOS == "windows" && exists(own) {
		return own
	}
	return either(err == nil, found, "git")
})

func git(repo string, args ...string) (string, error) { return gitRun(repo, nil, "", args...) }

func gitLine(repo string, args ...string) (string, error) {
	out, err := git(repo, args...)
	return strings.TrimSpace(out), err
}

// toplevel also asks where the repository keeps its git files: every run wants to know, and one process answers all three.
func toplevel(path string) (string, error) {
	out, err := gitLine(path, "rev-parse", "--show-toplevel", "--absolute-git-dir", "--git-common-dir")
	said := splitLines(out)
	if err != nil || len(said) != 3 {
		return "", either(err != nil, err, fmt.Errorf("git answered %q for its folders", out))
	}
	top, err := filepath.Abs(filepath.FromSlash(said[0]))
	common := filepath.FromSlash(said[2])
	if !filepath.IsAbs(common) {
		common = filepath.Join(path, common)
	}
	if common, absErr := filepath.Abs(common); err == nil && absErr == nil {
		fixedAnswers.Store(top+"\x00rev-parse\x00--absolute-git-dir\x00", said[1])
		fixedAnswers.Store(top+"\x00rev-parse\x00--git-common-dir\x00", common)
	}
	return top, err
}

func headOf(repo string) (string, error) {
	sha, err := gitLine(repo, "rev-parse", "HEAD")
	if err == nil {
		fixedAnswers.Store(repo+"\x00cat-file\x00-t\x00"+sha+"\x00", "commit")
	}
	return sha, err
}

// diskID names the files a run works on, as they are on disk: HEAD when the folder is as HEAD has it, and else the id git gives those files.
// Adrian, 22 December 2026: "go back to just building ... on the ... disk"; a commit "means nothing. It lives only in git". Nothing has to be committed.
func diskID(repo string) (string, error) {
	head, err := headOf(repo)
	if err != nil { // no commit yet
		return diskTree(repo)
	}
	tree, err := treeOf(repo, head)
	if err != nil {
		return "", err
	}
	files, err := folderDiffers(repo, tree)
	if err != nil || len(files) == 0 {
		return head, err
	}
	return diskTree(repo)
}

// filesAsked is the id of what a request is about: the revision it names, or the files on disk.
func filesAsked(repo, rev string) (string, error) {
	if rev != "" {
		return resolveRev(repo, rev)
	}
	return diskID(repo)
}

// diskTree is git's id for the files on disk, less the ignored ones. git reads them through an index of the gate's own: the caller's is not touched.
func diskTree(repo string) (string, error) {
	own, err := gitLine(repo, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "gate-index-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	index := filepath.Join(dir, "index")
	theirs := filepath.Join(filepath.FromSlash(own), "index")
	if made, err := os.Stat(theirs); err == nil { // with it git reads again only what changed
		known, err := os.ReadFile(theirs)
		if err == nil {
			err = os.WriteFile(index, known, 0o644)
		}
		if err == nil { // and by its age which files it has to read whatever their size and time: one edited in the second it was staged
			err = os.Chtimes(index, made.ModTime(), made.ModTime())
		}
		if err != nil {
			return "", err
		}
	}
	env := map[string]string{"GIT_INDEX_FILE": index}
	listed, err := gitRun(repo, env, "", "ls-files", "-v", "-z")
	if err != nil {
		return "", err
	}
	if hidden := hiddenIn(listed); len(hidden) > 0 { // git was told not to look at these; a build does
		names := strings.Join(hidden, "\x00") + "\x00"
		for _, flag := range []string{"--no-assume-unchanged", "--no-skip-worktree"} {
			if _, err := gitRun(repo, env, names, "update-index", flag, "-z", "--stdin"); err != nil {
				return "", err
			}
		}
	}
	if _, err := gitRun(repo, env, "", append([]string{"-c", "advice.addEmbeddedRepo=false", "-c", "core.safecrlf=false", "add", "--all", "--", "."}, notCounted...)...); err != nil {
		return "", fmt.Errorf("could not read the files on disk: %w", err)
	}
	tree, err := gitRun(repo, env, "", "write-tree")
	return strings.TrimSpace(tree), err
}

// hiddenIn is the files a listing of git's index marks as ones it does not look at (a sparse checkout, assume-unchanged).
func hiddenIn(listing string) (files []string) {
	for _, row := range strings.Split(listing, "\x00") {
		if len(row) > 2 && (row[0] == 'S' || row[0] >= 'a') {
			files = append(files, row[2:])
		}
	}
	return files
}

// notCounted is what no step reads and no run answers for: the gate's own staged inputs and Legion's notes.
var notCounted = []string{":(exclude,glob)**/.gate-inputs/**", ":(exclude,glob)**/.legion/**"}

// resolveRev is the commit a caller names, or the files of one that diskID named to a run in the background.
func resolveRev(repo, rev string) (string, error) {
	sha, err := gitLine(repo, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if raw, hexErr := hex.DecodeString(rev); err != nil && hexErr == nil && len(raw) >= 20 {
		return gitLine(repo, "rev-parse", "--verify", "--quiet", rev+"^{tree}")
	}
	return sha, err
}

func commonDir(repo string) (string, error) {
	common, err := gitLine(repo, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", err
	}
	common = filepath.FromSlash(common)
	if !filepath.IsAbs(common) {
		common = filepath.Join(repo, common)
	}
	return filepath.Abs(realPath(common))
}

func treeOf(repo, sha string) (string, error) { return gitLine(repo, "rev-parse", sha+"^{tree}") }

// Report tracked and unignored local changes without including them in the run.
func dirty(repo string) ([]string, error) {
	out, err := git(repo, "status", "--porcelain")
	return strings.FieldsFunc(out, func(r rune) bool { return r == '\n' || r == '\r' }), err
}

// Hash this machine’s canonical git common directory. Legion derives its own key (C05).
func repoKey(repo string) (string, error) {
	common, err := commonDir(repo)
	if err != nil {
		return "", err
	}
	path := strings.TrimRight(strings.ReplaceAll(common, "\\", "/"), "/")
	if len(path) > 1 && path[1] == ':' {
		path = strings.ToLower(path[:1]) + path[1:]
	}
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:])[:16], nil
}

func cleanPath(path string) string {
	path = strings.TrimSpace(strings.ReplaceAll(path, "\\", "/"))
	for strings.HasPrefix(path, "./") {
		path = path[2:]
	}
	return strings.Trim(path, "/")
}

func cleanOrDot(path string) string {
	if c := cleanPath(path); c != "" && c != "." {
		return c
	}
	return "."
}

// objectIDs is git's id for each path at that commit: a blob id for a file, a tree id for a folder. A path that does not exist gets "absent", so adding the file later
// changes the answer.
func objectIDs(repo, sha string, paths []string) ([][2]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	tree, err := commitTreeOf(repo, sha)
	if err != nil {
		return nil, err
	} else if err := submoduleUnder(tree, paths); err != nil {
		return nil, err
	}
	result := make([][2]string, len(paths))
	for i, path := range paths {
		name := cleanOrDot(path)
		result[i] = [2]string{name, "absent"}
		if name == "." {
			if tree.root != "" {
				result[i][1] = tree.root
			}
		} else if entry, ok := tree.entries[name]; ok {
			result[i][1] = either(entry[0] == "blob", entry[2]+":"+entry[1], entry[1])
		}
	}
	return result, nil
}

// commitTree is one commit's listing: its entries by path (type, id, mode), its root tree id ("" if git cannot say), and the submodules in it.
type commitTree struct {
	entries map[string][3]string
	root    string
	subs    []string
}

// commitLoad is one commit's listing being read: the goroutines that ask for the same commit wait for one read.
type commitLoad struct {
	once sync.Once
	tree *commitTree
	err  error
}

// commitTrees holds each full commit's listing for the process. A commit's id names its tree, so its listing never changes; a name
// that can move (a branch) is read every time. A failed read is not kept.
var commitTrees = struct {
	sync.Mutex
	byKey map[string]*commitLoad
}{byKey: map[string]*commitLoad{}}

// commitTreeOf is the listing of a commit, read once for each repository and commit in a process: every caller reads it, none changes it.
func commitTreeOf(repo, sha string) (*commitTree, error) {
	if !fullID(sha) {
		return loadCommit(repo, sha)
	}
	key := repo + "\x00" + sha
	commitTrees.Lock()
	ld, ok := commitTrees.byKey[key]
	if !ok {
		ld = &commitLoad{}
		commitTrees.byKey[key] = ld
	}
	commitTrees.Unlock()
	ld.once.Do(func() { ld.tree, ld.err = loadCommit(repo, sha) })
	if ld.err != nil {
		commitTrees.Lock()
		if commitTrees.byKey[key] == ld {
			delete(commitTrees.byKey, key)
		}
		commitTrees.Unlock()
	}
	return ld.tree, ld.err
}

// fullID is a full object id: 40 hex digits, or 64 for a repository that uses SHA-256.
func fullID(text string) bool {
	raw, err := hex.DecodeString(text)
	return err == nil && (len(text) == 40 || len(text) == 64) && len(raw)*2 == len(text)
}

// loadCommit reads a commit's listing: one git call for the entries and one for the root tree id.
func loadCommit(repo, sha string) (*commitTree, error) {
	text, err := git(repo, "ls-tree", "-r", "-t", "-z", sha)
	if err != nil {
		return nil, err
	}
	tree := &commitTree{entries: map[string][3]string{}}
	for _, item := range strings.Split(text, "\x00") {
		if meta, path, ok := strings.Cut(item, "\t"); ok {
			if parts := strings.Fields(meta); len(parts) == 3 {
				tree.entries[path] = [3]string{parts[1], parts[2], parts[0]}
				if parts[1] == "commit" {
					tree.subs = append(tree.subs, path)
				}
			}
		}
	}
	slices.Sort(tree.subs)
	if root, err := gitLine(repo, "rev-parse", sha+"^{tree}"); err == nil {
		tree.root = root
	}
	return tree, nil
}

// commitEntries is everything at that commit, folders included, by path: (type, id, mode). Read once for each commit; a caller only reads it.
func commitEntries(repo, sha string) (map[string][3]string, error) {
	tree, err := commitTreeOf(repo, sha)
	if err != nil {
		return nil, err
	}
	return tree.entries, nil
}

// submoduleUnder is the refusal for a submodule at or under one of those paths: the gate reads only the commit's own files.
func submoduleUnder(tree *commitTree, paths []string) error {
	var names []string
	for _, path := range paths {
		names = append(names, cleanOrDot(path))
	}
	for _, sub := range tree.subs {
		if slices.ContainsFunc(names, func(n string) bool {
			return n == "." || sub == n || strings.HasPrefix(sub, n+"/") || strings.HasPrefix(n, sub+"/")
		}) {
			return fmt.Errorf("%s is a submodule: the gate reads only the commit's own files", sub)
		}
	}
	return nil
}

// lsFiles is every file under those paths at that commit, as (path, blob id). A submodule under them is an error.
func lsFiles(repo, sha string, paths []string) ([][2]string, error) {
	tree, err := commitTreeOf(repo, sha)
	if err != nil {
		return nil, err
	} else if err := submoduleUnder(tree, paths); err != nil {
		return nil, err
	}
	var names []string
	for _, path := range paths {
		names = append(names, cleanOrDot(path))
	}
	under := func(path string) bool {
		return slices.ContainsFunc(names, func(n string) bool { return n == "." || path == n || strings.HasPrefix(path, n+"/") })
	}
	var out [][2]string
	for path, entry := range tree.entries {
		if entry[0] == "blob" && under(path) {
			out = append(out, [2]string{path, entry[2] + ":" + entry[1]})
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a][0] < out[b][0] })
	return out, nil
}

func readCommitFile(repo, sha, path string) (string, bool) {
	entries, err := commitEntries(repo, sha)
	if err != nil || entries[cleanPath(path)][0] == "" {
		return "", false
	} else if known, ok := blobTexts.Load(entries[cleanPath(path)][1]); ok {
		return known.(string), true
	}
	out, err := git(repo, "show", sha+":"+cleanPath(path))
	return out, err == nil // gitRun answers "" with an error
}

func commitExists(repo, sha string) bool {
	out, err := gitLine(repo, "cat-file", "-t", sha)
	return err == nil && out == "commit"
}

// needsCommit is why files not committed cannot be released or sent to CI: both name a commit to others. "" when they are committed.
func needsCommit(repo, sha, what string) string {
	return either(commitExists(repo, sha), "", what+" is of a commit, and these files are not committed: commit them first")
}
