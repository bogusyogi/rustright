// Batch generated, compile-free format checks. Keep individual verdicts on failure.
package main

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

func fmtBatchCommand(names []string) string {
	return "cargo fmt" + cargoSelection(names) + " -- --check"
}

func fmtBatchGroups(names []string, limit int) [][]string {
	return cohortChunks(names, limit+1, "cargo fmt", " -- --check")
}

func fmtPackage(item *planItem) string {
	c := item.check
	fields := strings.Fields(c.Cmd)
	if c.Workspace == "" || c.Named || !strings.HasPrefix(c.ID, "fmt-") || len(fields) != 6 {
		return ""
	}
	name := fields[3]
	if strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") != "" ||
		c.Cmd != fmtBatchCommand([]string{name}) {
		return ""
	}
	return name
}

// fmtBatches limits both the cargo command and the aggregate absolute Rust
// source paths rustfmt may receive on Windows. Unknown inputs run individually.
func fmtBatches(repo, sha string, items []*planItem) [][]int {
	if len(items) < 2 || !slices.ContainsFunc(items, func(item *planItem) bool { return fmtPackage(item) != "" }) {
		return nil
	}
	var sources []string
	if runtime.GOOS == "windows" {
		files, err := lsFiles(repo, sha, []string{"."})
		if err != nil {
			return nil
		}
		for _, f := range files {
			if strings.HasSuffix(f[0], ".rs") {
				sources = append(sources, f[0])
			}
		}
	}
	const maxLaunch = 24000 // below Windows' 32767 UTF-16 unit CreateProcess limit
	type bucket struct {
		dir     string
		timeout int
	}
	by := map[bucket][]int{}
	var order []bucket
	for i, item := range items {
		if fmtPackage(item) == "" {
			continue
		}
		key := bucket{item.check.Dir, item.check.TimeoutS}
		if _, ok := by[key]; !ok {
			order = append(order, key)
		}
		by[key] = append(by[key], i)
	}
	var out [][]int
	for _, key := range order {
		var group []int
		var names []string
		childSize := 2048 // executable, options and quoting
		flush := func() {
			if len(group) > 1 {
				out = append(out, group)
			}
			group, names, childSize = nil, nil, 2048
		}
		for _, i := range by[key] {
			item, cost := items[i], 0
			for _, f := range sources {
				if slices.ContainsFunc(item.check.Reads, func(read string) bool {
					read = cleanOrDot(read)
					return read == "." || f == read || strings.HasPrefix(f, read+"/")
				}) {
					// UTF-8 byte length is a conservative upper bound for UTF-16 units.
					cost += len(filepath.Join(repo, filepath.FromSlash(f))) + 3
				}
			}
			name := fmtPackage(item)
			if runtime.GOOS == "windows" && cost == 0 {
				flush()
				continue
			}
			if childSize+cost > maxLaunch || len(fmtBatchGroups(append(names, name), maxLaunch)) > 1 {
				flush()
			}
			if childSize+cost > maxLaunch {
				continue
			}
			group, names, childSize = append(group, i), append(names, name), childSize+cost
		}
		flush()
	}
	return out
}

func runFmtBatch(repo string, items []*planItem, group []int, logDir string, env Env, deadline float64) []outcome {
	names := make([]string, 0, len(group))
	for _, i := range group {
		names = append(names, fmtPackage(items[i]))
	}
	first := items[group[0]].check
	cmd := fmtBatchCommand(names)
	log := filepath.Join(logDir, first.ID+".batch.log")
	remove(log)
	limit := min(float64(either(first.TimeoutS > 0, first.TimeoutS, checkTimeoutS)), deadline-now())
	code, seconds, timedOut := runLogged(cmd, true, filepath.Join(repo, filepath.FromSlash(first.Dir)), env, log, limit, strings.Fields(cmd)...)
	out := make([]outcome, len(group))
	if code == 0 && !timedOut {
		for i := range out {
			out[i] = outcome{0, seconds, false, log}
		}
		return out
	}
	// A failed batch cannot identify which packages failed. Only an
	// individual successful check can admit its package after that failure.
	for i, index := range group {
		out[i] = runCheck(repo, items[index], logDir, env, deadline)
	}
	return out
}
