// gate trim (RR-8): the gate's home only grows otherwise.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// cmdTrim removes entries last used more than N days ago (default 14); refused while busy.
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
	for _, dir := range []string{p("queue"), p("state", "testing")} {
		if _, err := os.ReadDir(dir); err != nil && !os.IsNotExist(err) {
			fmt.Fprintln(os.Stderr, "gate: not trimmed: cannot read", dir+":", err)
			return 1
		}
	}
	if len(namesIn(p("queue"), ".json"))+len(runningJobs())+len(namesIn(p("state", "testing"), ".json")) > 0 {
		fmt.Fprintln(os.Stderr, "gate: not trimmed: a job is queued, running or testing. Try again when the gate is idle.")
		return 1
	}
	cutoff, removed, failed := time.Now().AddDate(0, 0, -days), 0, false
	erase := func(path string, fn func(string) error) bool {
		err := settled(func() error { return fn(path) })
		if err != nil && !os.IsNotExist(err) {
			eprint(fmt.Sprintf("gate: could not trim %s: %v", path, err))
			failed = true
		}
		return err == nil
	}
	older := func(path string) bool { info, err := os.Lstat(path); return err == nil && info.ModTime().Before(cutoff) }
	in := func(dir string) (paths []string) {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			paths = append(paths, filepath.Join(dir, e.Name()))
		}
		return
	}
	for _, dir := range []string{p("jobs"), p("logs"), p("artifacts"), p("cache")} {
		for _, path := range in(dir) {
			if dir == p("cache") {
				for _, file := range in(path) {
					if older(file) && erase(file, os.Remove) {
						removed++
					}
				}
			} else if older(path) && erase(path, os.RemoveAll) {
				removed++
			}
		}
	}
	named := map[string]bool{}
	for _, job := range in(p("jobs")) {
		if vp := str(readJSON(filepath.Join(job, "result.json")), "class_a_verdict"); vp != "" {
			named[filepath.Clean(vp)] = true
		}
	}
	_ = filepath.Walk(p("verdicts"), func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && older(path) && !named[filepath.Clean(path)] && erase(path, os.Remove) {
			removed++
		}
		return nil
	})
	for _, repo := range in(p("builds")) {
		for _, ws := range in(filepath.Join(repo, "ws")) {
			target := filepath.Join(repo, "target", filepath.Base(ws))
			marker := filepath.Join(target, ".gate-last-built.json")
			if (older(marker) || (!exists(marker) && older(ws))) && erase(target, os.RemoveAll) && erase(ws, os.RemoveAll) {
				removed++
			}
		}
	}
	fmt.Printf("gate: removed %d entries older than %d days\n", removed, days)
	return either(failed, 1, 0)
}
