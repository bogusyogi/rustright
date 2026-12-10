// gate trim (RR-8): the gate's home only grows otherwise.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"
)

// cmdTrim removes what is older than N days (14 unless --days says): ended
// jobs, logs, stored outputs, Class A results and verdicts, and a workspace's
// copy and target not built in that time. Each is made again when it is next
// asked for. It is refused while any job is queued, running or testing.
func cmdTrim(args []string) int {
	days := 14
	if len(args) == 2 && args[0] == "--days" {
		n, err := strconv.Atoi(args[1])
		if err != nil || n < 1 {
			return exitUsage
		}
		days = n
	} else if len(args) != 0 {
		fmt.Fprintln(os.Stderr, "usage: gate trim [--days N]")
		return exitUsage
	}
	// Held while trimming. A request checks it after its file is written, and
	// trim counts request files after taking it, so one of the two always stops.
	lock := &OsLock{path: trimLock()}
	held := lock.acquire()
	defer lock.release()
	if !held || len(namesIn(p("queue"), ".json"))+len(runningJobs())+len(namesIn(p("state", "testing"), ".json"))+len(namesIn(p("requests"), ".req.json")) > 0 {
		fmt.Fprintln(os.Stderr, "gate: not trimmed: a job is queued, running or testing, or a request is being answered. Try again when the gate is idle.")
		return 1
	}
	cutoff, removed := time.Now().AddDate(0, 0, -days), 0
	older := func(path string) bool {
		info, err := os.Lstat(path)
		return err == nil && info.ModTime().Before(cutoff)
	}
	in := func(dir string) []string {
		entries, _ := os.ReadDir(dir)
		paths := []string{}
		for _, e := range entries {
			paths = append(paths, filepath.Join(dir, e.Name()))
		}
		return paths
	}
	for _, dir := range []string{p("jobs"), p("logs"), p("artifacts"), p("cache")} {
		for _, path := range in(dir) {
			if dir == p("cache") {
				for _, file := range in(path) {
					if older(file) && os.Remove(file) == nil {
						removed++
					}
				}
			} else if older(path) && os.RemoveAll(path) == nil {
				removed++
			}
		}
	}
	// A verdict a kept receipt names is kept with it, however old.
	named := map[string]bool{}
	for _, job := range in(p("jobs")) {
		gate, _ := readJSON(filepath.Join(job, "result.json"))["provenance"].(map[string]any)
		payload, _ := gate["payload"].(map[string]any)
		gate, _ = payload["gate"].(map[string]any)
		named[filepath.Clean(str(gate, "classA"))] = true
	}
	_ = filepath.Walk(p("verdicts"), func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && older(path) && !named[filepath.Clean(path)] && os.Remove(path) == nil {
			removed++
		}
		return nil
	})
	for _, repo := range in(p("builds")) {
		for _, ws := range in(filepath.Join(repo, "ws")) {
			target := filepath.Join(repo, "target", filepath.Base(ws))
			marker := filepath.Join(target, ".gate-last-built.json")
			if older(marker) || (!exists(marker) && older(ws)) {
				if os.RemoveAll(target) == nil && os.RemoveAll(ws) == nil {
					removed++
				}
			}
		}
		for _, folder := range in(filepath.Join(repo, "shared")) { // kept while any workspace that shares it builds there
			records, _ := filepath.Glob(filepath.Join(folder, ".gate-last-built.*.json"))
			if !slices.ContainsFunc(records, func(r string) bool { return !older(r) }) && older(folder) && os.RemoveAll(folder) == nil {
				removed++
			}
		}
	}
	fmt.Printf("gate: removed %d entries older than %d days\n", removed, days)
	return 0
}

func trimLock() string { return p("state", "trim.lock") }
