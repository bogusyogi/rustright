// Cached preparation of gate-owned copies.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

// setupOutputs is what a setup step declared it leaves, as it is now: a file
// by its content, a folder by the size, time and mode of every file in it.
func setupOutputs(cwd string, outputs []string) M {
	found := M{}
	for _, rel := range outputs {
		path := filepath.Join(cwd, filepath.FromSlash(rel))
		if files, err := fileEvidence(path, false); err == nil && isDir(path) {
			found[rel] = digestOf(files)
		} else if raw, err := os.ReadFile(path); err == nil {
			found[rel] = sha256Hex(raw)
		}
	}
	return found
}

// setupKeep is what setup left in a copy that a move to sha keeps: what
// each step whose inputs sha leaves alone produced or declared, from the
// copy's root. The rest goes, and the steps that made it run again.
func setupKeep(repo, sha string, steps []Step, marksDir, dir, ownerID string) (out []string) {
	keys, err := setupKeys(repo, sha, steps, ownerID)
	for n, step := range steps {
		mark := readJSON(filepath.Join(marksDir, fmt.Sprintf("%d.json", n+1)))
		if err == nil && mark != nil && str(mark, "key") == keys[n] {
			made, _ := stringList(mark["produced"])
			for _, rel := range append(made, step.Outputs...) {
				out = append(out, filepath.ToSlash(filepath.Join(dir, rel)))
			}
		}
	}
	return out
}

// untracked is the files and folders in a copy that its commit does not have,
// anywhere in it, named from cwd: a setup may write above it (../dist).
func untracked(cwd string) map[string]bool {
	out, _ := gitRun(cwd, nil, "", "ls-files", "-o", "--directory", "-z", "--", ":/")
	found := map[string]bool{}
	for _, name := range strings.Split(out, "\x00") {
		found[strings.TrimSuffix(name, "/")] = name != ""
	}
	return found
}

// setupIntact is true when every setup step passed for these inputs and
// every output it declared is still there and still what it left. A key
// that matches is not proof that the files are there.
func setupIntact(repo, sha string, steps []Step, cwd, marksDir, ownerID string) bool {
	keys, err := setupKeys(repo, sha, steps, ownerID)
	for n, step := range steps {
		if err != nil || !markValid(readJSON(filepath.Join(marksDir, fmt.Sprintf("%d.json", n+1))), keys[n], cwd, step.Outputs) {
			return false
		}
	}
	return true
}

func markValid(mark M, key, cwd string, outputs []string) bool {
	now := setupOutputs(cwd, outputs)
	return mark != nil && str(mark, "key") == key && len(now) == len(outputs) &&
		(len(now) == 0 || reflect.DeepEqual(map[string]any(now), mark["outputs"]))
}

// setupID names whose setup it is, and in what toolchain and environment,
// as every other key does.
func (c *Config) setupID(owner, dir string) string { return owner + "@" + digestOf(c.context(dir)) }

// setupKeys is one key per setup step. They go into the keys of the steps
// that run in the copy, so a changed setup reruns what depends on it.
func setupKeys(repo, sha string, steps []Step, ownerID string) ([]string, error) {
	keys := []string{}
	for _, step := range steps {
		ids, err := objectIDs(repo, sha, step.Reads)
		if err != nil {
			return nil, err
		}
		keys = append(keys, cacheKey("setup", ownerID, step.Cmd, ids, nil))
	}
	return keys, nil
}

// setupRun returns (report, ok). It stops at the first failing step.
func setupRun(repo, sha string, steps []Step, cwd, marksDir string, env Env, logDir string,
	timeoutS int, ownerID string, onStart func(int)) ([]M, bool) {
	report := []M{}
	keys, err := setupKeys(repo, sha, steps, ownerID)
	if err != nil {
		return []M{{"name": "setup:1", "status": "fail", "exit": 1, "timed_out": false,
			"tail": err.Error()}}, false
	}
	for n, step := range steps {
		name := fmt.Sprintf("setup:%d", n+1)
		mark := filepath.Join(marksDir, fmt.Sprintf("%d.json", n+1))
		if markValid(readJSON(mark), keys[n], cwd, step.Outputs) {
			report = append(report, M{"name": name, "cmd": step.Cmd, "status": "cached"})
			continue
		}
		remove(mark)
		logPath := filepath.Join(logDir, fmt.Sprintf("setup-%d.log", n+1))
		remove(logPath)
		before := untracked(cwd)
		code, seconds, timedOut := runLogged(step.Cmd, false, cwd, env, logPath, float64(timeoutS), onStart)
		entry := M{"name": name, "cmd": step.Cmd, "seconds": round3(seconds), "log": logPath}
		if code == 0 {
			made := []string{}
			for name, ok := range untracked(cwd) {
				if ok && !before[name] {
					made = append(made, name)
				}
			}
			_ = writeJSON(mark, M{"key": keys[n], "commit": sha, "outputs": setupOutputs(cwd, step.Outputs), "produced": made})
			entry["status"] = "pass"
			report = append(report, entry)
			continue
		}
		entry["status"] = "fail"
		entry["exit"] = code
		entry["timed_out"] = timedOut
		entry["tail"] = logTail(logPath)
		report = append(report, entry)
		return report, false
	}
	return report, true
}
