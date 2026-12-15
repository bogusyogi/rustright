// Everything the gate asks git: which commit, is the tree clean, the ids of
// the files a step reads, and moving a gate-owned copy to a commit.
package main

import (
	"bytes"
	"crypto/sha1"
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

// Variables that would point git at some other repository. The gate's own
// git calls never inherit them.
var gitOwn = map[string]bool{"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_INDEX_FILE": true,
	"GIT_OBJECT_DIRECTORY": true, "GIT_COMMON_DIR": true, "GIT_NAMESPACE": true,
	"GIT_PREFIX": true}

func gitEnv(extra map[string]string) []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !gitOwn[strings.ToUpper(name)] {
			env = append(env, kv)
		}
	}
	for k, v := range extra {
		env = append(env, k+"="+v)
	}
	return env
}

// fixedAnswers holds, for this process, what git answered to questions whose answer cannot change: where a
// repository keeps its git files, and what a commit named by its full id holds. Each question was a process of
// its own, about 50 ms on Windows, and one request asked dozens of them.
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
	if known, ok := fixedAnswers.Load(key); ok {
		return known.(string), nil
	}
	if env["GIT_INDEX_FILE"] != "" {
		args = append([]string{"-c", "core.autocrlf=false", "-c", "core.sparseCheckout=false", "-c", "core.fsmonitor=false"}, args...)
	}
	c := exec.Command("git", append([]string{"-C", repo}, args...)...)
	c.Env = gitEnv(env)
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}
	var out, errOut bytes.Buffer
	c.Stdout, c.Stderr = &out, &errOut
	quiet(c)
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

func git(repo string, args ...string) (string, error) { return gitRun(repo, nil, "", args...) }

func gitLine(repo string, args ...string) (string, error) {
	out, err := git(repo, args...)
	return strings.TrimSpace(out), err
}

func toplevel(path string) (string, error) {
	out, err := gitLine(path, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return filepath.Abs(filepath.FromSlash(out))
}

func headOf(repo string) (string, error) { return gitLine(repo, "rev-parse", "HEAD") }

// resolveRev is the full id of the commit a name points at, fixed at
// request time.
func resolveRev(repo, rev string) (string, error) {
	return gitLine(repo, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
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

// repoName is the folder name of the main checkout, used to find the
// owner's step list. A linked worktree gives the same name as its main
// repository.
func repoName(repo string) (string, error) {
	common, err := commonDir(repo)
	if err != nil {
		return "", err
	}
	return filepath.Base(filepath.Dir(common)), nil
}

func treeOf(repo, sha string) (string, error) { return gitLine(repo, "rev-parse", sha+"^{tree}") }

// dirty lists tracked files that differ from HEAD, and untracked files git
// does not ignore. The gate never reads them; this is only so it can say
// how many changes are not part of the run.
func dirty(repo string) ([]string, error) {
	out, err := git(repo, "status", "--porcelain")
	return strings.FieldsFunc(out, func(r rune) bool { return r == '\n' || r == '\r' }), err
}

// repoKey is sixteen hex characters naming this repository on this machine.
//
// Gate hashes the canonical common directory; Legion derives its own key
// independently under C05.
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

// objectIDs is git's id for each path at that commit: a blob id for a file,
// a tree id for a folder. A path that does not exist gets "absent", so
// adding the file later changes the answer.
func objectIDs(repo, sha string, paths []string) ([][2]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	entries, err := commitEntries(repo, sha)
	if err != nil {
		return nil, err
	} else if _, err := lsFiles(repo, sha, paths); err != nil {
		return nil, err
	}
	result := make([][2]string, len(paths))
	for i, path := range paths {
		name := cleanOrDot(path)
		result[i] = [2]string{name, "absent"}
		if name == "." {
			if id, err := gitLine(repo, "rev-parse", sha+"^{tree}"); err == nil {
				result[i][1] = id
			}
		} else if entry, ok := entries[name]; ok {
			result[i][1] = either(entry[0] == "blob", entry[2]+":"+entry[1], entry[1])
		}
	}
	return result, nil
}

// commitEntries is everything at that commit, folders included, by path: (type, id, mode). One git call for the commit.
func commitEntries(repo, sha string) (map[string][3]string, error) {
	text, err := git(repo, "ls-tree", "-r", "-t", "-z", sha)
	if err != nil {
		return nil, err
	}
	entries := map[string][3]string{}
	for _, item := range strings.Split(text, "\x00") {
		if meta, path, ok := strings.Cut(item, "\t"); ok {
			if parts := strings.Fields(meta); len(parts) == 3 {
				entries[path] = [3]string{parts[1], parts[2], parts[0]}
			}
		}
	}
	return entries, nil
}

// lsFiles is every file under those paths at that commit, as (path, blob id).
// A submodule under them is an error.
func lsFiles(repo, sha string, paths []string) ([][2]string, error) {
	entries, err := commitEntries(repo, sha)
	if err != nil {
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
	for path, entry := range entries {
		if !under(path) {
			continue
		} else if entry[0] == "commit" {
			return nil, fmt.Errorf("%s is a submodule: the gate copies only the commit's own files, so it cannot be read", path)
		} else if entry[0] == "blob" {
			out = append(out, [2]string{path, entry[2] + ":" + entry[1]})
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a][0] < out[b][0] })
	return out, nil
}

func readCommitFile(repo, sha, path string) (string, bool) {
	out, err := git(repo, "show", sha+":"+cleanPath(path))
	return out, err == nil // gitRun answers "" with an error
}

func commitExists(repo, sha string) bool {
	out, err := gitLine(repo, "cat-file", "-t", sha)
	return err == nil && out == "commit"
}

func copyEnv(repo, dest, indexFile string) (map[string]string, error) {
	gitDir, err := gitLine(repo, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	return map[string]string{"GIT_DIR": gitDir, "GIT_WORK_TREE": dest, "GIT_INDEX_FILE": indexFile}, nil
}

// copyDiffers lists the tracked files of a gate-owned copy that differ from
// the commit. known is false when there is no index to compare with yet.
// A file whose timestamp moved and whose content did not is left out: with refresh its content is compared
// here; right before a move git refreshes it first, so that the move does not rewrite it (a restored cache).
func copyDiffers(repo, sha, dest, indexFile string, refresh bool) (files []string, known bool) {
	if !exists(indexFile) {
		return nil, false
	}
	env, err := copyEnv(repo, dest, indexFile)
	if err != nil {
		return nil, false
	}
	if !refresh { // a copy restored from a hosted cache has new inodes and change times
		_, _ = gitRun(dest, env, "", "update-index", "-q", "--refresh")
	}
	out, err := gitRun(dest, env, "", "diff-index", "--name-only", "-z", sha)
	if err != nil {
		return nil, false
	}
	var entries map[string][3]string
	if refresh { // git names a file whose time moved as changed: its content and mode are compared here, in one process
		if entries, err = commitEntries(repo, sha); err != nil {
			return nil, false
		}
	}
	touched := false
	for _, name := range strings.Split(out, "\x00") {
		if name == "" {
			continue
		} else if !refresh || !sameAsCommitted(filepath.Join(dest, filepath.FromSlash(name)), entries[name]) {
			files = append(files, name)
		} else {
			touched = true
		}
	}
	if touched { // so that the next move to a commit does not rewrite it, and a build that reads it does not rerun
		_, _ = gitRun(dest, env, "", "update-index", "-q", "--refresh")
	}
	return files, true
}

// sameAsCommitted: the file holds what the commit has at that path, as git would name it (its blob id), with its mode.
func sameAsCommitted(path string, entry [3]string) bool {
	info, err := os.Lstat(path)
	if err != nil || entry[0] != "blob" {
		return false
	}
	var raw []byte
	if info.Mode()&os.ModeSymlink != 0 {
		link, err := os.Readlink(path)
		raw = []byte(filepath.ToSlash(link))
		if err != nil || entry[2] != "120000" {
			return false
		}
	} else if raw, err = os.ReadFile(path); err != nil || entry[2] == "120000" ||
		(runtime.GOOS != "windows" && (info.Mode()&0o111 != 0) != (entry[2] == "100755")) {
		return false
	}
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(raw))
	h.Write(raw)
	return hex.EncodeToString(h.Sum(nil)) == entry[1]
}

// syncCopy makes a gate-owned copy's files equal that commit. Used for the
// check copy (Class A) and the build copy (the broker).
//
// The files come straight from the repository's own objects, with a private
// index, so the working repository is not touched and nothing is cloned or
// fetched. Only files whose content differs are rewritten (read-tree would rewrite a file whose
// inode alone moved), which leaves every other file's time alone and keeps cargo's reuse working.
//
// A move to another commit also removes every file the commit does not have,
// ignored ones included, except keep: the outputs setup declared, which
// setup's own marks reuse or redo. Returns the files it rewrote; known is
// false when the copy was filled afresh.
func syncCopy(repo, sha, dest, indexFile string, keep []string) (rewritten []string, known bool, err error) {
	if err = os.MkdirAll(dest, 0o755); err != nil {
		return nil, false, err
	}
	env, err := copyEnv(repo, dest, indexFile)
	if err != nil {
		return nil, false, err
	}
	// What differs from the commit now is about to be rewritten: what changed between commits, or a tool changed.
	rewritten, known = copyDiffers(repo, sha, dest, indexFile, false)
	if _, err = gitRun(dest, env, "", "read-tree", "--reset", "-u", sha); err != nil {
		return nil, false, err
	}
	if strings.TrimSpace(readText(filepath.Join(dest, ".git", "HEAD"))) != sha {
		args := []string{"clean", "-ffdxq", "-e", "/.git"}
		for _, k := range keep {
			args = append(args, "-e", "/"+cleanPath(k))
		}
		if _, err = gitRun(dest, env, "", args...); err != nil {
			return nil, false, err
		}
	}
	linkGit(repo, sha, dest, indexFile)
	return rewritten, known, nil
}

// copyIdentity returns "" when a gate-owned copy still says it is the
// commit: its git folder is there and its HEAD is the commit. A step that
// moves HEAD, even to a commit with the same files, has left the commit.
func copyIdentity(sha, dest string) string {
	gitDir := filepath.Join(dest, ".git")
	if !isDir(gitDir) {
		return "the copy's git folder was changed or removed"
	}
	if got := strings.TrimSpace(readText(filepath.Join(gitDir, "HEAD"))); got != sha {
		return "the copy's HEAD was moved off the commit (it now reads " + got + ")"
	}
	return ""
}

// linkGit gives a gate-owned copy a small git folder of its own, so a build
// script or tool that asks git about the commit gets an answer: HEAD is the
// commit and nothing is changed. Objects are read from the developer's
// repository; nothing is ever written there. (Gemini's gate works on a real
// checkout for the same reason.)
func linkGit(repo, sha, dest, indexFile string) {
	common, err := commonDir(repo)
	if err != nil {
		return
	}
	gitDir := filepath.Join(dest, ".git") // a folder, as in a clone: build scripts name .git/HEAD
	_ = os.Remove(gitDir)                 // the link file an earlier gate wrote; a folder with files in it stays
	for _, dir := range []string{filepath.Join(gitDir, "objects", "info"), filepath.Join(gitDir, "refs")} {
		if os.MkdirAll(dir, 0o755) != nil {
			return
		}
	}
	write := func(path, text string) { // only when it changes: build scripts watch these files
		if readText(path) != text {
			_ = os.WriteFile(path, []byte(text), 0o644)
		}
	}
	write(filepath.Join(gitDir, "HEAD"), sha+"\n")
	tags, _ := gitRun(repo, nil, "", "for-each-ref", "--format=%(objectname) %(refname)", "refs/tags")
	write(filepath.Join(gitDir, "packed-refs"), tags)
	write(filepath.Join(gitDir, "config"), "[core]\n\trepositoryformatversion = 0\n\tbare = false\n\tautocrlf = false\n")
	write(filepath.Join(gitDir, "objects", "info", "alternates"), filepath.Join(realPath(common), "objects")+"\n")
	write(filepath.Join(gitDir, "index"), readText(indexFile))
}
