// gate trim (RR-8): the gate's home only grows otherwise.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

func workspaceRetentionLock() string { return p("state", "workspace-retention.lock") }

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
	if _, err := sharedCacheRoot(); err != nil {
		fmt.Fprintln(os.Stderr, "gate: not trimmed:", err)
		return 1
	}
	retention := &OsLock{path: workspaceRetentionLock()}
	if !acquireSoon(retention) {
		fmt.Fprintln(os.Stderr, "gate: not trimmed: workspace maintenance is busy.")
		return 1
	}
	defer retention.release()
	testing, err := scanLane("testing")
	if err != nil {
		fmt.Fprintln(os.Stderr, "gate: not trimmed: cannot read the testing lane:", err)
		return 1
	}
	queued, err := scanDir(p("queue"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "gate: not trimmed: cannot read the queue:", err)
		return 1
	}
	if len(queued)+len(runningJobs())+len(testing) > 0 {
		fmt.Fprintln(os.Stderr, "gate: not trimmed: a job is queued, running or testing. Try again when the gate is idle.")
		return 1
	}
	// A different gate home can be testing outside the compile lane while it
	// reads these same units. Prevent new users, then establish that every
	// existing usage pin is free before deleting anything shared.
	shared := &OsLock{path: sharedRetentionLock()}
	if !acquireSoon(shared) {
		fmt.Fprintln(os.Stderr, "gate: not trimmed: shared build maintenance is busy.")
		return 1
	}
	defer shared.release()
	if why := sharedBuildIdle(); why != "" {
		fmt.Fprintln(os.Stderr, "gate: not trimmed:", why)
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
	older := func(path string) bool {
		info, err := os.Lstat(path)
		return err == nil && info.ModTime().Before(cutoff)
	}
	in := func(dir string) (paths []string) {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			paths = append(paths, filepath.Join(dir, e.Name()))
		}
		return
	}
	for _, dir := range []string{p("jobs"), p("logs"), p("artifacts"), p("cache")} {
		for _, path := range in(dir) {
			if path == p("cache", "times") {
				continue // G16: keep the step and stage maxima even when the directory itself is old.
			}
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
	// The machine's build folder (Revision 3 §3): a package's units go only when Cargo is on record as neither
	// building nor reusing that package in N days (the account-wide unit-use records, written from each step's
	// Cargo log), with no active usage pin and the compile lane held. No record means keep: age alone takes nothing.
	if lane := laneLock(); acquireSoon(lane) {
		names, _ := filepath.Glob(filepath.Join(buildDir(), "*", "build", "*"))
		more, _ := filepath.Glob(filepath.Join(buildDir(), "*", "*", "build", "*"))
		gone := map[string]bool{}
		for _, dir := range append(names, more...) {
			if last, known := num(readJSON(unitUseFile(filepath.Base(dir))), "at"); known && last < float64(cutoff.Unix()) && erase(dir, os.RemoveAll) {
				gone[filepath.Base(dir)] = true
				removed++
			}
		}
		for name := range gone {
			remove(unitUseFile(name))
		}
		lane.release()
	}
	// Trim idle outputs independently. The broker and cache hits touch repo for the shared checkout:
	// nested edits leave src's directory time stale, and touching src could invalidate Cargo inputs.
	// Keep the pre-RR-02 ws and target folders for rollback.
	for _, repo := range in(p("builds")) {
		for _, out := range in(filepath.Join(repo, "out")) {
			marker := filepath.Join(out, ".gate-last-built.json")
			if (older(marker) || (!exists(marker) && older(out))) && erase(out, os.RemoveAll) {
				removed++
			}
		}
		if src := filepath.Join(repo, "src"); len(in(filepath.Join(repo, "out"))) == 0 && exists(src) && older(repo) && older(src) {
			for _, part := range []string{"src", "index", "setup", "audit", "sync.json"} {
				erase(filepath.Join(repo, part), os.RemoveAll)
			}
			removed++
		}
	}
	fmt.Printf("gate: removed %d entries older than %d days\n", removed, days)
	return either(failed, 1, 0)
}
