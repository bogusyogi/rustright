// The folder a run works in: the caller's own checkout, as it is on disk, committed or not. Nothing is copied. The run is named by
// the files it found. Nobody is kept from editing them. The folder is compared with those files after every step: an edit does not stop a
// build, which goes on to its end, names the files and stores no pass (Adrian, 22 December 2026, docs/adr/0001).
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
)

// folderKey names a checkout: worktrees of one repository share its key, and each keeps its own setup marks.
func folderKey(root string) string {
	sum := sha256.Sum256([]byte(realPath(root)))
	return hex.EncodeToString(sum[:])[:12]
}

// mainFolder is the repository's main checkout when root is a worktree beside it, else "". Adrian, 22 December 2026: worktrees
// are for swarms to edit and check in; the build happens in one place, on the branch they are merged to.
func mainFolder(root string) string {
	own, err := gitLine(root, "rev-parse", "--absolute-git-dir")
	common, commonErr := commonDir(root)
	if err != nil || commonErr != nil || realPath(filepath.FromSlash(own)) == common {
		return ""
	}
	list, _ := git(root, "worktree", "list", "--porcelain")
	first, _, _ := strings.Cut(strings.ReplaceAll(list, "\r\n", "\n"), "\n\n")
	if strings.HasSuffix(first, "\nbare") {
		return "" // a bare repository has no main checkout: any worktree may build
	}
	line, _, _ := strings.Cut(first, "\n")
	return filepath.FromSlash(strings.TrimPrefix(line, "worktree "))
}

// reposRoot is set in the tests' own programs as they are compiled: the folder their projects lie in, or "any". No variable, flag or setting names it.
var reposRoot string

// notBuiltHere is why nothing is built in this folder, or nil. A repository has one: the folder of its own name directly under the workspace, or the workspace
// itself (Adrian, 24 December 2026: "who authorized anyone to build from scratch or anywher other than the main repo's dir"). No clone, scratch
// folder or worktree. A machine without that folder, such as a runner (whose disk may be D: too), has no such limit.
func notBuiltHere(root string) error {
	if _, err := sharedRoot(); err != nil {
		return refusal{err.Error()}
	}
	if main := mainFolder(root); main != "" {
		return buildsInOnePlace(root, main)
	}
	home := either(reposRoot != "", reposRoot, map[string]string{"darwin": "/Volumes/D/claude", "windows": `D:\Claude`}[runtime.GOOS])
	workspace, err := os.Stat(home)
	if home == "any" || err != nil && reposRoot == "" {
		return nil
	}
	here := realPath(root)
	is := func(dir string) bool {
		at, statErr := os.Stat(dir)
		return err == nil && statErr == nil && os.SameFile(at, workspace)
	}
	if is(here) {
		return nil
	}
	origin, _ := gitLine(root, "remote", "get-url", "origin")
	name := strings.TrimSuffix(strings.TrimRight(strings.ReplaceAll(origin, "\\", "/"), "/"), ".git")
	name = name[strings.LastIndexAny(name, "/:")+1:]
	if name == "" {
		return refusal{fmt.Sprintf("not-the-main-folder: %s has no origin, so Gate cannot tell whose folder it is. A repository is built only in %s, in the folder of its own name", here, home)}
	}
	if is(filepath.Dir(here)) && strings.EqualFold(filepath.Base(here), name) {
		return nil
	}
	return refusal{fmt.Sprintf("not-the-main-folder: %s is another copy of %s, and a repository is built only in its own folder, %s. Bring the branch there and build it there. gate preflight runs here", here, name, filepath.Join(home, strings.ToLower(name)))}
}

func setupMarks(rkey, root, owner string) string {
	return p("builds", rkey, "folders", folderKey(root), "setup", owner)
}

// setupOwner is whose setup a workspace's is: every crate of its folder with the same steps. Made again for the second crate, the same
// web files had a new time, and the first one's tests found their crate stale (MailRight).
func (w *Workspace) setupOwner() string { return digestOf([]any{cleanOrDot(w.Dir), w.Setup}) }

// folderDiffers is every file of the checkout that is not as the tree has it: changed, missing, hidden from git, or one git would add. The
// gate's own staged inputs are not counted, nor Legion's notes, which no step reads. only limits it to some paths.
func folderDiffers(root, tree string, only ...string) ([]string, error) {
	var hidden string
	var hiddenErr error
	listed := make(chan struct{})
	go func() { // beside the other question: a build asks this many times
		defer close(listed)
		// The answer is in git's index file, so it stands while that file does.
		own, _ := gitLine(root, "rev-parse", "--absolute-git-dir")
		index, err := os.Stat(filepath.Join(filepath.FromSlash(own), "index"))
		key := ""
		if err == nil {
			key = fmt.Sprint("hidden", root, only, index.ModTime().UnixNano(), index.Size())
			if known, ok := fixedAnswers.Load(key); ok {
				hidden = known.(string)
				return
			}
		}
		if hidden, hiddenErr = git(root, append([]string{"ls-files", "-v", "-z", "--"}, only...)...); hiddenErr == nil && key != "" {
			fixedAnswers.Store(key, hidden)
		}
	}()
	args := []string{"--no-optional-locks", "status", "--porcelain=v2", "--branch", "--no-ahead-behind", "-z", "--no-renames", "--untracked-files=all", "--"}
	out, err := git(root, append(append(args, only...), notCounted...)...)
	if <-listed; err != nil || hiddenErr != nil {
		return nil, either(err != nil, err, hiddenErr)
	}
	found, at := map[string]bool{}, "HEAD"
	for _, row := range strings.Split(out, "\x00") {
		if oid, ok := strings.CutPrefix(row, "# branch.oid "); ok {
			at = oid
		} else if before, ok := map[string]int{"1 ": 8, "u ": 10, "? ": 1}[row[:min(len(row), 2)]]; ok { // the path comes after so many fields
			found[strings.SplitN(row, " ", before+1)[before]] = true
		}
	}
	// git's status leaves out a file it was told to hide (a sparse checkout, assume-unchanged), though a build finds it missing or edited.
	for _, name := range hiddenIn(hidden) {
		found[name] = true
	}
	// The run may be of other files than HEAD's: ones not committed, or a commit made or amended since with the same files.
	if head, err := treeOf(root, at); err != nil || head != tree {
		if err != nil || len(found) > 0 {
			if head, err = diskTree(root); err != nil {
				return nil, err
			}
			clear(found)
		}
		out, err := git(root, append([]string{"diff-tree", "-r", "-z", "--name-only", "--no-renames", tree, head, "--"}, only...)...)
		if err != nil {
			return nil, err
		}
		for _, name := range strings.Split(out, "\x00") {
			found[name] = name != ""
		}
	}
	var files []string
	for name, differs := range found {
		if differs {
			files = append(files, name)
		}
	}
	sort.Strings(files)
	return files, nil
}

func someOf(files []string) string {
	return strings.Join(files[:min(len(files), 8)], ", ") + either(len(files) > 8, fmt.Sprintf(" and %d more", len(files)-8), "")
}

// folderProblem says why a run of the commit cannot work in the checkout now, or "".
func folderProblem(root, sha string) string {
	tree, err := treeOf(root, sha)
	if err != nil {
		return "could not read the commit: " + err.Error()
	}
	files, err := folderDiffers(root, tree)
	if err != nil {
		return "could not compare " + root + " with the commit: " + err.Error()
	} else if len(files) == 0 {
		return ""
	}
	if head, _ := headOf(root); head != sha && commitExists(root, sha) {
		return fmt.Sprintf("folder-moved: %s is at %s, not at %s: check that commit out, or run the gate again for the one that is there", root, short(head), short(sha))
	}
	return fmt.Sprintf("folder-changed: %s changed in %s after this run was asked for: run the gate again", someOf(files), root)
}

// folderHold is this run's claim on the checkout it works in: a lock that dies with the process, and beside it what runs.
type folderHold struct {
	lock     *OsLock
	rec      M
	on       bool
	compiled bool // the run has compiled in this folder: from then on it keeps it to the end
	known    bool // its id was there for others to read
}

// held is the claim of this process's run. A gate process runs one route on one checkout.
var held *folderHold

// holdFolder begins this run's claim on a checkout. Nothing is held yet: enter does that.
func holdFolder(route, root, sha string) *folderHold {
	id := either(detachedID != "", detachedID, newID())
	held = &folderHold{lock: &OsLock{path: p("running", id+".lock")},
		rec: M{"run_id": id, "route": route, "commit": sha, "folder": realPath(root), "pid": os.Getpid(), "pid_start": leaderStart(os.Getpid())}}
	stepsFile = stepsOf(id)
	_ = os.MkdirAll(filepath.Dir(stepsFile), 0o755)
	return held
}

// enter says that this run works in the folder, for `gate status --folder` and `gate cancel`. It gives the problem when it cannot.
func (h *folderHold) enter() string {
	if h.on {
		return ""
	}
	liveRuns("asked") // what a dead run left is ended before this one works in the folder
	liveRuns("running")
	if h.on = acquireSoon(h.lock); !h.on {
		return "could not hold the folder"
	}
	h.known = true
	h.rec["started_at"] = time.Now().UTC().Format(time.RFC3339)
	if err := writeJSON(p("running", str(h.rec, "run_id")+".json"), h.rec); err != nil {
		h.leave()
		return "could not record the run: " + err.Error()
	}
	return ""
}

func (h *folderHold) leave() {
	if h.on {
		h.on = false
		remove(p("running", str(h.rec, "run_id")+".json"))
		h.lock.release()
		remove(h.lock.path)
		remove(stepsOf(str(h.rec, "run_id")))
	}
}

// claimBuild refuses a run, before it waits for anything, when another run of the same command has one of its workspaces
// of this repository queued or running, in any folder and of any commit (of remote: the same commit): the owner cancels that one or waits for it.
func (h *folderHold) claimBuild(rkey string, selected []*Workspace) (release func(), err error) {
	liveRuns("asked")                               // what dead runs left is ended first: it can take longer than others wait for the lock below
	one := &OsLock{path: p("asked", "asking.lock")} // two that ask at the same moment are looked at one after the other
	if !lockFor(one, 30*time.Second) {              // longer than what is done under it: the cleanup of dead runs may take seconds (six2, 5)
		return nil, fmt.Errorf("could not look at the builds already asked for")
	}
	defer one.release()
	ids := []any{}
	for _, ws := range selected {
		ids = append(ids, ws.ID)
	}
	for _, rec := range liveRuns("asked") {
		theirs, _ := rec["workspaces"].([]any)
		same := slices.ContainsFunc(theirs, func(id any) bool { return slices.Contains(ids, id) })
		if str(h.rec, "route") == "remote" { // it compiles nothing here, so only the same commit is the same run
			same = str(rec, "commit") == str(h.rec, "commit")
		}
		if str(rec, "repo_key") != rkey || str(rec, "route") != str(h.rec, "route") || !same {
			continue
		}
		id := str(rec, "run_id")
		return nil, refusal{fmt.Sprintf("same-build: gate %s of %v at %s was asked for at %s in %s and has not ended (run %s). Wait for it: gate wait %s. Or stop it and run this again: gate cancel %s",
			str(rec, "route"), theirs, short(rec["commit"]), str(rec, "started_at"), str(rec, "folder"), id, id, id)}
	}
	id := str(h.rec, "run_id")
	mine, file := &OsLock{path: p("asked", id+".lock")}, p("asked", id+".json")
	if !acquireSoon(mine) {
		return nil, fmt.Errorf("could not record the build")
	}
	rec := M{"repo_key": rkey, "workspaces": ids, "started_at": time.Now().UTC().Format(time.RFC3339)}
	for _, k := range []string{"run_id", "route", "commit", "folder", "pid", "pid_start"} {
		rec[k] = h.rec[k]
	}
	release = func() { remove(file); mine.release(); remove(mine.path) }
	if err := writeJSON(file, rec); err != nil {
		release()
		return nil, err
	}
	h.known = true
	return release, nil
}

// runOf is the run a job belongs to, or the id itself: the logs name jobs.
func runOf(id string) string {
	return either(!strings.ContainsAny(id, `/\`) && isFile(p("jobs", id, "run")), strings.TrimSpace(readText(p("jobs", id, "run"))), id)
}

// holdsIn is whether a run of this home holds its lock in that folder of it. The lock's file is not made by asking.
func holdsIn(dir, id string) bool { at := p(dir, id+".lock"); return exists(at) && lockHeld(at) }

// liveRuns is the records of a folder of the home whose run is going. One whose lock nobody holds is of a run that died: it is removed,
// and what it had started is ended: a compiler outlived its killed build and wrote the same build folder as the next one (23 December 2026).
func liveRuns(dir string) (runs []M) {
	files, _ := filepath.Glob(p(dir, "*.json"))
	for _, file := range files {
		rec := readJSON(file)
		if lock := strings.TrimSuffix(file, ".json") + ".lock"; !lockHeld(lock) {
			if !exists(file) { // it ended between the two looks: a run takes its record away before it gives up its lock
				continue
			}
			// Its process is asked for too, and its other lock: a run gives its folder back while it waits, and takes it again under the same id.
			id := strings.TrimSuffix(filepath.Base(file), ".json")
			if pid, _ := num(rec, "pid"); pid > 1 && !holdsIn("asked", id) && !holdsIn("running", id) {
				now := leaderStart(int(pid))
				// Where no start can be read (Windows), the lock being free is the proof that the run is over: it is ended as before.
				if !identityReadableB() || processGoneB(int(pid)) || now != "" && str(rec, "pid_start") != "" && now != str(rec, "pid_start") { // gone, or the pid may be another's by now
					endOrphans(id)
					remove(stepsOf(id))
					if !isFile(detachFile(id)) { // a foreground run that was not asked to stop ended unknown, as a detached one does (six3, 1)
						if stopAsked(id) {
							recordEnd(rec, "cancelled", exitUsage, "cancelled by name")
						} else {
							recordEnd(rec, "unknown", exitUsage, "the run's process ended without a result")
						}
					}
				} else if now == "" { // ps gave no answer, and the system says the process is there: nothing is ended, and its record stays (attack 23)
					continue
				} else if left := stepsLeft(id); left != "" { // not proven dead, so nothing is ended: it is named, and its record stays
					eprint(fmt.Sprintf("left running: %s of run %s in %s, whose process %d gave up its lock but still exists", left, id, str(rec, "folder"), int(pid)))
					continue
				}
			}
			remove(file)
			remove(lock)
		} else if rec != nil {
			runs = append(runs, rec)
		}
	}
	return runs
}

// runsIn is what works in the checkout a path is in, and what waits in line to.
func runsIn(path string) (runs, waiting []M) {
	runs, waiting = []M{}, []M{}
	live, asked := liveRuns("running"), liveRuns("asked")
	if len(live)+len(asked) == 0 {
		return runs, waiting
	}
	at, _ := filepath.Abs(path)
	for !isDir(at) && filepath.Dir(at) != at { // a file, or one about to be made
		at = filepath.Dir(at)
	}
	root, err := toplevel(at)
	if err != nil {
		return runs, waiting
	}
	elsewhere := func(rec M) bool { return str(rec, "folder") != realPath(root) }
	runs = append(runs, slices.DeleteFunc(live, elsewhere)...)
	return runs, append(waiting, slices.DeleteFunc(asked, func(rec M) bool { // a build that works keeps its record of having asked
		return elsewhere(rec) || slices.ContainsFunc(runs, func(run M) bool { return run["run_id"] == rec["run_id"] })
	})...)
}

// stopWait is how long a run may take to end after its stop request, and killWait after the kill: a run that holds its folder longer is not ended (26 December 2026).
var stopWait, killWait = 20 * time.Second, 5 * time.Second

// cancelHeld stops a run by its id, a foreground one and one that waits in line too: it is asked to stop, and killed after 20 seconds.
// It says whether the run was found, and whether it ended: one that still holds its folder after the kill has not (2026-12-26).
func cancelHeld(id string) (found, ended bool) {
	found, ended, _ = cancelHeldB(id)
	return found, ended
}

// goneB is whether a process has ended already. Windows lists no start for a process, so every process there counts as there (attack 21, 3).
func goneB(pid int) bool { return runtime.GOOS != "windows" && processGoneB(pid) }

// cancelHeldB is cancelHeld, and also whether the run had ended by itself: before the stop, or with a pass during the wait. Then nothing was cancelled (attack 21, 3).
func cancelHeldB(id string) (found, ended, byItself bool) {
	id = runOf(id)
	live := append(liveRuns("asked"), liveRuns("running")...)
	at := slices.IndexFunc(live, func(rec M) bool { return str(rec, "run_id") == id })
	if at < 0 {
		return false, false, false
	}
	pid, _ := num(live[at], "pid")
	byItself = goneB(int(pid))
	if !byItself {
		noteCancel(id, "the request's owner") // a foreground stop is on record too, so its end reads cancelled, not unknown (six3, 1)
	}
	ends := func(within time.Duration) bool { // a build holds both: one while it is in line and at work, one while it works in the folder
		for end := time.Now().Add(within); holdsIn("asked", id) || holdsIn("running", id); time.Sleep(100 * time.Millisecond) {
			if time.Now().After(end) {
				return false
			}
		}
		return true
	}
	ended = stopRun(int(pid)) == nil && ends(stopWait) // a stop that could not be written is not waited for (P050, 26 December 2026)
	if !ended {
		killRun(int(pid))
		ended = ends(killWait)
	}
	liveRuns("asked") // what a killed one left is ended, and its end recorded, before anyone is told
	liveRuns("running")
	if rec := readJSON(detachFile(id)); rec["state"] == "pass" { // it passed by itself during the wait
		byItself = true
	}
	return true, ended, byItself
}
