// Everything the gate asks git: which commit, is the tree clean, the ids of the files a step reads.
package main

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// Variables that would point git at some other repository. The gate's own git calls never inherit them.
var gitOwn = map[string]bool{"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_INDEX_FILE": true,
	"GIT_OBJECT_DIRECTORY": true, "GIT_COMMON_DIR": true, "GIT_NAMESPACE": true,
	"GIT_PREFIX": true, "GIT_NO_REPLACE_OBJECTS": true, "GIT_REPLACE_REF_BASE": true}

func gitEnv(extra map[string]string) []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return gitOwn[strings.ToUpper(name)]
	})
	for k, v := range extra {
		env = append(env, k+"="+v)
	}
	return append(env, "GIT_NO_REPLACE_OBJECTS=1")
}

// fixedAnswers holds, for this process, what git answered to questions whose answer cannot change: where a repository keeps its git files, and what a commit named by its
// full id holds. Each question was a process of its own, about 50 ms on Windows, and one request asked dozens of them.
var fixedAnswers sync.Map

func fixed(env map[string]string, stdin string, args []string) bool {
	if len(env) > 0 || len(args) < 2 || stdin != "" {
		return false
	}
	if args[0] == "ls-tree" {
		if sep := slices.Index(args, "--"); sep >= 2 {
			args = args[:sep]
		}
	}
	last := args[len(args)-1]
	switch args[0] {
	case "rev-parse":
		if len(args) == 2 && (last == "--git-common-dir" || last == "--absolute-git-dir") {
			return true
		}
		if strings.HasSuffix(last, "^{tree}") {
			last = strings.TrimSuffix(last, "^{tree}")
		} else {
			last = strings.TrimSuffix(last, "^{commit}")
		}
	case "show":
		last, _, _ = strings.Cut(last, ":")
	case "ls-tree":
	default:
		return false
	}
	for _, flag := range args[1 : len(args)-1] {
		if !slices.Contains([]string{"-r", "-t", "-z", "--verify", "--quiet", "--full-tree", "--name-only"}, flag) {
			return false
		}
	}
	_, err := hex.DecodeString(last)
	return (len(last) == 40 || len(last) == 64) && err == nil
}

func isFixedObjectID(repo, id string) bool {
	width, ok := fixedAnswers.Load(repo + "\x00object-width")
	_, err := hex.DecodeString(id)
	return ok && err == nil && len(id) == width.(int)
}

func gitRun(repo string, env map[string]string, stdin string, args ...string) (string, error) {
	return gitRunUntil(repo, env, stdin, 0, args...)
}

func gitRunUntil(repo string, env map[string]string, stdin string, deadline float64, args ...string) (string, error) {
	if deadline != 0 && now() >= deadline {
		return "", fmt.Errorf("Git deadline reached")
	}
	key := repo + "\x00" + strings.Join(args, "\x00") + "\x00" + stdin
	if known, ok := fixedAnswers.Load(key); len(env) == 0 && ok {
		return known.(string), nil
	}
	c := exec.Command(gitProgram(), append([]string{"-C", repo}, args...)...)
	c.Env = gitEnv(env)
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}
	var out, errOut bytes.Buffer
	c.Stdout, c.Stderr = &out, &errOut
	quiet(c)
	var err error
	if deadline != 0 {
		code, text, finished := capture(c, time.Duration((deadline-now())*float64(time.Second)))
		if !finished {
			return "", fmt.Errorf("Git did not finish %s", args[0])
		}
		out.WriteString(text)
		if code != 0 {
			err = &exec.ExitError{ProcessState: c.ProcessState}
		}
	} else {
		if !slices.Contains(args, "status") && !slices.Contains(args, "add") { // these may run a filter of the repository's, which would open a window
			noConsole(c)
		}
		err = c.Run()
	}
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
	// A full id for one object format can be a moving ref in another.
	if len(env) == 0 && len(args) > 1 && args[0] == "rev-parse" && (args[1] == "HEAD" || strings.HasSuffix(args[len(args)-1], "^{commit}") || strings.HasSuffix(args[len(args)-1], "^{tree}")) {
		id := strings.TrimSpace(out.String())
		if _, err := hex.DecodeString(id); err == nil && (len(id) == 40 || len(id) == 64) {
			fixedAnswers.Store(repo+"\x00object-width", len(id))
		}
	}
	if fixed(env, stdin, args) {
		if args[1] != "--git-common-dir" && args[1] != "--absolute-git-dir" {
			width, _ := fixedAnswers.Load(repo + "\x00object-width")
			end := len(args)
			if sep := slices.Index(args, "--"); sep >= 2 {
				end = sep
			}
			id, _, _ := strings.Cut(args[end-1], ":")
			id, _, _ = strings.Cut(id, "^")
			if width != len(id) {
				return out.String(), nil
			}
		}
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
func toplevel(path string, deadline float64) (string, error) {
	out, err := gitRunUntil(path, nil, "", deadline, "rev-parse", "--show-toplevel", "--absolute-git-dir", "--git-common-dir")
	said := splitLines(strings.TrimSpace(out))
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

func headOf(repo string, deadline float64) (string, error) {
	sha, err := gitRunUntil(repo, nil, "", deadline, "rev-parse", "HEAD")
	sha = strings.TrimSpace(sha)
	if err == nil {
		fixedAnswers.Store(repo+"\x00cat-file\x00-t\x00"+sha+"\x00", "commit")
	}
	return sha, err
}

// diskID names the files a run works on, as they are on disk: HEAD when the folder is as HEAD has it, and else the id git gives those files.
// Adrian, 22 December 2026: "go back to just building ... on the ... disk"; a commit "means nothing. It lives only in git". Nothing has to be committed.
func diskID(repo string, deadline float64) (string, error) {
	head, err := headOf(repo, deadline)
	if err != nil { // no commit yet
		return diskTree(repo, deadline)
	}
	tree, err := gitRunUntil(repo, nil, "", deadline, "rev-parse", head+"^{tree}")
	if err != nil {
		return "", err
	}
	files, err := folderDiffers(repo, strings.TrimSpace(tree), deadline)
	if err != nil || len(files) == 0 {
		return head, err
	}
	return diskTree(repo, deadline)
}

// filesAsked is the id of what a request is about: the revision it names, or the files on disk.
func filesAsked(repo, rev string, deadline float64) (string, error) {
	if rev == "" {
		return diskID(repo, deadline)
	}
	sha, err := gitRunUntil(repo, nil, "", deadline, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err == nil {
		fixedAnswers.Store(repo+"\x00cat-file\x00-t\x00"+strings.TrimSpace(sha)+"\x00", "commit")
	} else if raw, hexErr := hex.DecodeString(rev); hexErr == nil && len(raw) >= 20 {
		sha, err = gitRunUntil(repo, nil, "", deadline, "rev-parse", "--verify", "--quiet", rev+"^{tree}")
	}
	return strings.TrimSpace(sha), err
}

// diskTree is git's id for the files on disk, less the ignored ones. git reads them through an index of the gate's own: the caller's is not touched.
func diskTree(repo string, deadline float64) (string, error) {
	run := func(env map[string]string, stdin string, args ...string) (string, error) {
		return gitRunUntil(repo, env, stdin, deadline, args...)
	}
	own, err := run(nil, "", "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "gate-index-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	index := filepath.Join(dir, "index")
	theirs := filepath.Join(filepath.FromSlash(strings.TrimSpace(own)), "index")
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
	listed, err := run(env, "", "ls-files", "-v", "-z")
	if err != nil {
		return "", err
	}
	if hidden := hiddenIn(listed); len(hidden) > 0 { // git was told not to look at these; a build does
		names := strings.Join(hidden, "\x00") + "\x00"
		for _, flag := range []string{"--no-assume-unchanged", "--no-skip-worktree"} {
			if _, err := run(env, names, "update-index", flag, "-z", "--stdin"); err != nil {
				return "", err
			}
		}
	}
	if _, err := run(env, "", append([]string{"-c", "advice.addEmbeddedRepo=false", "-c", "core.safecrlf=false", "add", "--all", "--", "."}, notCounted...)...); err != nil {
		return "", fmt.Errorf("could not read the files on disk: %w", err)
	}
	tree, err := run(env, "", "write-tree")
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
func dirty(repo string, deadline float64) ([]string, error) {
	out, err := gitRunUntil(repo, nil, "", deadline, "--no-optional-locks", "status", "--porcelain")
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
	return sha256Hex([]byte(path))[:16], nil
}

func cleanPath(path string) string {
	path = strings.TrimSpace(strings.ReplaceAll(path, "\\", "/"))
	for strings.HasPrefix(path, "./") {
		path = path[2:]
	}
	return strings.Trim(path, "/")
}

func cleanOrDot(path string) string {
	c := cleanPath(path)
	return either(c == "", ".", c)
}

// objectIDs returns the immutable cache identity for each path, or "absent".
func objectIDs(repo, sha string, paths []string) ([][2]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	entries, err := commitEntries(repo, sha)
	if err != nil {
		return nil, err
	} else if _, err := indexedFiles(entries, paths, false); err != nil {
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

// Share the parsed index of immutable Git replies. Callers only read this map.
// Always consult gitRunUntil first for its deadline and object-format checks.
var treeIndexes sync.Map

func commitEntries(repo, sha string, budget ...float64) (map[string][3]string, error) {
	text, err := gitRunUntil(repo, nil, "", deadlineOf(budget), "ls-tree", "-r", "-t", "-z", sha)
	if err != nil {
		return nil, err
	}
	if isFixedObjectID(repo, sha) {
		index, _ := treeIndexes.LoadOrStore(text, sync.OnceValue(func() map[string][3]string { return parseEntries(text) }))
		return index.(func() map[string][3]string)(), nil
	}
	return parseEntries(text), nil
}

func parseEntries(text string) map[string][3]string {
	entries := map[string][3]string{} // path: (type, id, mode), including folders
	for item := range strings.SplitSeq(text, "\x00") {
		meta, path, ok := strings.Cut(item, "\t")
		if parts := strings.Fields(meta); ok && len(parts) == 3 {
			entries[path] = [3]string{parts[1], parts[2], parts[0]}
		}
	}
	return entries
}

func lsFiles(repo, sha string, paths []string) ([][2]string, error) {
	entries, err := commitEntries(repo, sha)
	if err != nil {
		return nil, err
	}
	return indexedFiles(entries, paths, true)
}

func indexedFiles(entries map[string][3]string, paths []string, collect bool, basename ...string) ([][2]string, error) {
	names := make(map[string]bool, len(paths))
	for _, name := range paths {
		names[cleanOrDot(name)] = true
	}
	under := func(name string) bool {
		for !names["."] && !names[name] {
			i := strings.LastIndexByte(name, '/')
			if i < 0 {
				return false
			}
			name = name[:i]
		}
		return true
	}
	var out [][2]string
	for path, entry := range entries {
		if entry[0] != "commit" && (!collect || entry[0] != "blob" || len(basename) > 0 && filepath.Base(path) != basename[0]) || !under(path) {
			continue
		} else if entry[0] == "commit" {
			return nil, fmt.Errorf("%s is a submodule: the gate reads only the commit's own files", path)
		} else if entry[0] == "blob" {
			out = append(out, [2]string{path, entry[2] + ":" + entry[1]})
		}
	}
	slices.SortFunc(out, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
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
