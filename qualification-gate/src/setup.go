// Cached preparation of gate-owned copies.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

// setupOutputs is the evidence of each declared setup output (row 11): a file by content and mode; a folder by the
// size, time and mode of all in it, nothing left out or opened. Missing, unwalkable or not files and links: none.
func setupOutputs(cwd string, outputs []string) M {
	found := M{}
	for _, rel := range outputs {
		root, files := filepath.Join(cwd, filepath.FromSlash(rel)), M{}
		err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			at, _ := filepath.Rel(root, path)
			switch link, linkErr := os.Readlink(path); {
			case info.Mode()&os.ModeSymlink != 0 && linkErr == nil:
				files[filepath.ToSlash(at)] = "link to " + link
			case info.Mode().IsRegular() && path == root:
				if files[at] = fileDigest(path) + ":" + info.Mode().String(); strings.HasPrefix(str(files, at), ":") {
					return fmt.Errorf("%s could not be read", rel)
				}
			case info.Mode().IsRegular():
				files[filepath.ToSlash(at)] = fmt.Sprintf("%d:%d:%d", info.Size(), info.ModTime().UnixNano(), info.Mode())
			case !info.IsDir():
				return fmt.Errorf("%s is not a file, a folder or a link", path)
			}
			return nil
		})
		if err == nil {
			found[rel] = digestOf(files)
		}
	}
	return found
}

// Check before another setup or compilation can consume a changed checkout.
func setupCopyProblem(repo, sha, src, index string) string {
	edited, known := copyDiffers(repo, sha, src, index, true)
	moved := copyIdentity(sha, src)
	if !known || len(edited) != 0 || moved != "" {
		return fmt.Sprintf("a setup step changed the commit's files, or its checkout cannot be verified: %v %s", edited, moved)
	}
	return ""
}

// setupKeep is what setup left in a copy that a move to sha keeps: what
// each step whose inputs sha leaves alone produced or declared, from the
// copy's root. The rest goes, and the steps that made it run again. A step
// that runs again for another reason (a declared variable, a toolchain) runs
// over what it left, as it does when the commit is the same: a file it does
// not rewrite keeps its time, and Cargo compiles nothing for it.
func setupKeep(repo, sha string, steps []Step, marksDir, dir, ownerID string) (out []string) {
	reads, err := setupKeys(repo, sha, steps, ownerID, Context{})
	for n, step := range steps {
		mark := readJSON(filepath.Join(marksDir, fmt.Sprintf("%d.json", n+1)))
		if err == nil && mark != nil && str(mark, "reads") == reads[n] {
			made, _ := stringList(mark["produced"])
			for _, rel := range append(made, step.Outputs...) {
				out = append(out, filepath.ToSlash(filepath.Join(dir, rel)))
			}
		}
	}
	return out
}

// untracked is the files and folders in a copy that its commit does not have.
func untracked(cwd string) map[string]bool {
	out, _ := gitRun(cwd, nil, "", "ls-files", "-o", "--directory", "-z")
	found := map[string]bool{}
	for _, name := range strings.Split(out, "\x00") {
		found[strings.TrimSuffix(name, "/")] = name != ""
	}
	return found
}

// setupIntact is true when every setup step passed for these inputs and
// every output it declared is still there and still what it left. A key
// that matches is not proof that the files are there.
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
		return len(now) == len(made) && reflect.DeepEqual(map[string]any(now), mark["made"])
	}
	now := setupOutputs(cwd, outputs)
	return len(now) == len(outputs) && reflect.DeepEqual(map[string]any(now), mark["outputs"])
}

// setupKeys is one key per setup step. They go into the keys of the steps
// that run in the copy, so a changed setup reruns what depends on it.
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
	capS func() float64, ownerID string, ctx Context, onStart func(int), verifyCopy func() string) ([]M, bool) {
	report := []M{}
	keys, err := setupKeys(repo, sha, steps, ownerID, ctx)
	reads, _ := setupKeys(repo, sha, steps, ownerID, Context{})
	if err != nil {
		return []M{{"name": "setup:1", "status": "fail", "exit": 1, "timed_out": false,
			"tail": err.Error()}}, false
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
		code, seconds, timedOut := runLogged(step.Cmd, false, cwd, env, logPath, limit, onStart)
		entry := M{"name": name, "cmd": step.Cmd, "seconds": round3(seconds), "log": logPath}
		problem := ""
		if code == 0 {
			if verifyCopy != nil {
				problem = verifyCopy()
			}
			outputs := setupOutputs(cwd, step.Outputs)
			if problem == "" && len(outputs) != len(step.Outputs) {
				problem = "setup did not produce every declared output, or an output could not be read"
			}
			if problem == "" {
				made := []string{}
				for name, ok := range untracked(cwd) {
					if ok && !before[name] {
						made = append(made, name)
					}
				}
				if err := writeJSON(mark, M{"key": keys[n], "reads": reads[n], "commit": sha, "outputs": outputs, "produced": made,
					"made": setupOutputs(cwd, made)}); err != nil {
					problem = "could not persist setup evidence: " + err.Error()
				} else {
					// A rerun with no declared outputs cannot prove that downstream
					// generated inputs stayed identical.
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
