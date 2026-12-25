// Cached preparation of the checkout a run works in.
package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"
)

// setupOutputs is the evidence of each declared setup output (row 11): a file by content and mode; a folder by the
// content and mode of all files in it, including same-size and same-time edits. Missing, unwalkable or not files and links: none.
func setupOutputs(cwd string, outputs []string) M {
	found := M{}
	for _, rel := range outputs {
		files, err := fileEvidence(filepath.Join(cwd, filepath.FromSlash(rel)))
		if err == nil {
			delete(files, ".pnpm-workspace-state-v1.json") // the time of pnpm's last install: workspaces sharing one node_modules undid each other's setup with it
			found[rel] = digestOf(files)
		}
	}
	return found
}

// keptTimes notes the declared outputs before a setup step, and its answer gives what the step made again the same its old time: Cargo goes by
// the time, so web files built twice made a crate compiled between the two stale. A folder is the same with the same names in it.
func keptTimes(cwd string, outputs []string) func() {
	each := func(do func(path, digest string, at time.Time)) {
		for _, rel := range outputs {
			if filepath.Base(rel) == "node_modules" { // pnpm leaves what is there, and it is large
				continue
			}
			_ = filepath.WalkDir(filepath.Join(cwd, filepath.FromSlash(rel)), func(path string, d fs.DirEntry, err error) error {
				if err != nil || !d.IsDir() && !d.Type().IsRegular() {
					return nil
				}
				if info, err := d.Info(); err == nil && d.IsDir() {
					names, _ := os.ReadDir(path) // sorted by name: each entry's name and type, not the addresses fmt would print (P206)
					listing := make([]string, 0, len(names))
					for _, entry := range names {
						listing = append(listing, entry.Name()+" "+entry.Type().String())
					}
					do(path, sha256Hex([]byte(strings.Join(listing, "\n"))), info.ModTime())
				} else if err == nil {
					do(path, fileDigest(path), info.ModTime())
				}
				return nil
			})
		}
	}
	was, times := map[string]string{}, map[string]time.Time{}
	each(func(path, digest string, at time.Time) { was[path], times[path] = digest, at })
	return func() {
		each(func(path, digest string, at time.Time) {
			if digest != "" && was[path] == digest && !at.Equal(times[path]) {
				_ = os.Chtimes(path, times[path], times[path])
			}
		})
	}
}

// untracked is the files and folders in the checkout that its commit does not have.
func untracked(cwd string) map[string]bool {
	out, _ := gitRun(cwd, nil, "", "ls-files", "-o", "--directory", "-z")
	found := map[string]bool{}
	for _, name := range strings.Split(out, "\x00") {
		found[strings.TrimSuffix(name, "/")] = name != ""
	}
	return found
}

// Reusing setup requires passed input keys and all declared outputs still intact.
func setupIntact(repo, sha string, steps []Step, cwd, marksDir, ownerID string, ctx Context) bool {
	keys, err := setupKeys(repo, sha, steps, ownerID, ctx)
	for n, step := range steps {
		if err != nil || !markValid(readJSON(filepath.Join(marksDir, fmt.Sprintf("%d.json", n+1))), keys[n], cwd, step.Outputs) {
			return false
		}
	}
	return true
}

func markValid(mark M, key, cwd string, outputs []string) bool {
	if mark == nil || str(mark, "key") != key {
		return false
	}
	if len(outputs) == 0 {
		// A step that declares no outputs is held to what it made (G10, 11 December): with nothing declared, the
		// mark alone was taken as proof, and a made file removed or changed since was not seen.
		made, _ := stringList(mark["produced"])
		now := setupOutputs(cwd, made)
		return len(made) > 0 && len(now) == len(made) && // a step that made nothing new in this folder shows nothing to check
			reflect.DeepEqual(map[string]any(now), mark["made"])
	}
	now := setupOutputs(cwd, outputs)
	return len(now) == len(outputs) && reflect.DeepEqual(map[string]any(now), mark["outputs"])
}

// setupKeys is one key per setup step. They go into the keys of the steps that run in the copy, so a changed setup reruns what depends on it.
func setupKeys(repo, sha string, steps []Step, ownerID string, ctx Context) ([]string, error) {
	keys := []string{}
	for _, step := range steps {
		ids, err := objectIDs(repo, sha, step.Reads)
		if err != nil {
			return nil, err
		}
		// Setup is ordered: later commands may consume generated outputs of earlier ones.
		keys = append(keys, cacheKey("setup", ownerID, step.Cmd, ids, M{"context": ctx, "prior": keys, "outputs": step.Outputs}))
	}
	return keys, nil
}

// setupRun returns (report, ok). It stops at the first failing step.
func setupRun(repo, sha string, steps []Step, cwd, marksDir string, env Env, logDir string,
	capS func() float64, ownerID string, ctx Context) ([]M, bool) {
	report := []M{}
	keys, err := setupKeys(repo, sha, steps, ownerID, ctx)
	if err != nil {
		return []M{{"name": "setup:1", "status": "fail", "exit": 1, "timed_out": false,
			"tail": err.Error()}}, false
	}
	if len(steps) > 0 { // a preflight and a build of one checkout prepare the same folder: one at a time
		lock := &OsLock{path: filepath.Join(filepath.Dir(marksDir), "setup.lock")}
		for !lock.acquire() {
			if stopping.Load() || capS() < 1 {
				return []M{{"name": "setup:1", "status": "fail", "exit": 1, "timed_out": false, "tail": "another setup of this folder did not end"}}, false
			}
			time.Sleep(100 * time.Millisecond)
		}
		defer lock.release()
	}
	upstreamChanged := false
	for n, step := range steps {
		name := fmt.Sprintf("setup:%d", n+1)
		mark := filepath.Join(marksDir, fmt.Sprintf("%d.json", n+1))
		previous := readJSON(mark)
		if !upstreamChanged && markValid(previous, keys[n], cwd, step.Outputs) {
			report = append(report, M{"name": name, "cmd": step.Cmd, "status": "cached"})
			continue
		}
		remove(mark)
		limit := capS()
		if limit < 1 { // the cap is read before each step, so setup ends at the request's deadline (G16, RR-04)
			return append(report, M{"name": name, "cmd": step.Cmd, "status": "fail", "reason": "over-deadline",
				"tail": "the request's time (G16) ran out before this setup step started"}), false
		}
		logPath := filepath.Join(logDir, fmt.Sprintf("setup-%d.log", n+1))
		remove(logPath)
		before := untracked(cwd)
		keep := keptTimes(cwd, step.Outputs)
		code, seconds, timedOut := runLogged(step.Cmd, false, cwd, env, logPath, limit)
		code = refusedExit(code, logPath) // P120: a compile refused inside the setup is red whatever its shell returned (26 December 2026)
		keep()
		entry := M{"name": name, "cmd": step.Cmd, "seconds": round3(seconds), "log": logPath}
		problem := ""
		if code == 0 {
			tree, _ := treeOf(repo, sha)
			if edited, err := folderDiffers(repo, tree); err != nil {
				problem = "the gate could not compare the folder with the files of this run: " + err.Error()
			} else if len(edited) > 0 { // by the step or by somebody meanwhile: what it made is of other files, so it is made again next time
				entry["status"], entry["reason"], entry["edited"] = "changed", "files-changed", edited
				report, upstreamChanged = append(report, entry), true
				continue
			}
			outputs := setupOutputs(cwd, step.Outputs)
			if problem == "" && len(outputs) != len(step.Outputs) {
				missing := []string{}
				for _, rel := range step.Outputs {
					if _, ok := outputs[rel]; !ok {
						missing = append(missing, rel)
					}
				}
				problem = "setup did not produce every declared output, or an output could not be read: " + strings.Join(missing, ", ")
			}
			if problem == "" {
				made := []string{}
				for name, ok := range untracked(cwd) {
					if ok && !before[name] {
						made = append(made, name)
					}
				}
				if err := writeJSON(mark, M{"key": keys[n], "commit": sha, "outputs": outputs, "produced": made,
					"made": setupOutputs(cwd, made)}); err != nil {
					problem = "could not persist setup evidence: " + err.Error()
				} else {
					// A rerun with no declared outputs cannot prove that downstream generated inputs stayed identical.
					upstreamChanged = upstreamChanged || len(outputs) == 0 ||
						!reflect.DeepEqual(map[string]any(outputs), previous["outputs"])
					entry["status"] = "pass"
					report = append(report, entry)
					continue
				}
			}
			code = 1
		}
		entry["status"] = "fail"
		entry["exit"] = code
		entry["timed_out"] = timedOut
		entry["tail"] = either(problem != "", problem, logTail(logPath))
		report = append(report, entry)
		return report, false
	}
	return report, true
}
