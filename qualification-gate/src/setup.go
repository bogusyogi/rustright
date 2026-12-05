// Cached preparation of gate-owned copies.
package main

import (
	"fmt"
	"path/filepath"
)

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
		if known := readJSON(mark); known != nil && str(known, "key") == keys[n] {
			report = append(report, M{"name": name, "cmd": step.Cmd, "status": "cached"})
			continue
		}
		remove(mark)
		logPath := filepath.Join(logDir, fmt.Sprintf("setup-%d.log", n+1))
		remove(logPath)
		code, seconds, timedOut := runLogged(step.Cmd, cwd, env, logPath, float64(timeoutS), onStart)
		entry := M{"name": name, "cmd": step.Cmd, "seconds": round3(seconds), "log": logPath}
		if code == 0 {
			_ = writeJSON(mark, M{"key": keys[n], "commit": sha})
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
