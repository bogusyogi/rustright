// RightKit pin checks are fresh observations. They never enter a stored receipt.
package main

import (
	"context"
	"fmt"
	"gate/internal/discover"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

var (
	cratesIndex = "https://index.crates.io/"
	npmRegistry = "https://registry.npmjs.org/"
	swiftHost   = "https://github.com/"
	pinsWait    = 10 * time.Second // for all the registries together; what has not answered by then is not checked

	cargoLine = regexp.MustCompile(`^(name|version|source) = "([^"]*)"$`)
	cargoNeed = regexp.MustCompile(`^ "([^" ]+)(?: ([^" ]+))?`)
	swiftTag  = regexp.MustCompile(`refs/tags/v?(\d+\.\d+\.\d+[0-9A-Za-z.+-]*)[\n\x00]`)
	wholeVer  = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)
)

// Registry state is live admission evidence, outside the immutable build
// receipts. Each command must obtain its own result, even on a cache hit.
func observePins(repo, sha string) (doc M) {
	defer func() {
		if recover() != nil {
			doc = M{"status": "not-checked", "reason": "pin discovery did not complete", "pins": []M{}}
		}
	}()
	return inspectPins(repo, sha, true)
}

func (r *stageRun) admitPins() bool {
	if r.pins == nil {
		r.pins = observePins(r.repo, r.sha)
	}
	if lines := pinLines(r.pins); len(lines) != 0 {
		eprint(strings.Join(lines, "\n"))
	}
	if r.pins["status"] == "current" {
		return true
	}
	why := "Dependency inputs are stale or unverified. Resolve the reported conflict in a development checkout and commit corrected inputs before qualification."
	r.preflight = M{"repo": r.repo, "commit": r.sha, "tree": r.tree, "status": "fail", "error": why}
	return false
}

func checkPins(repo, sha string, staged ...map[string]string) M {
	return inspectPins(repo, sha, false, staged...)
}

func inspectPins(repo, sha string, advisory bool, staged ...map[string]string) M {
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), pinsWait)
	defer cancel()
	deadline := now() + pinsWait.Seconds()
	var queries time.Time
	discovery := "incomplete"
	occurrence := started.UTC().Format("20060102T150405.000000000Z")
	defer func() {
		if queries.IsZero() {
			history.interval("pin_discovery", "pins", started, time.Now(), M{"occurrence": occurrence, "status": discovery, "timed_out": ctx.Err() == context.DeadlineExceeded})
		}
	}()
	unknown := func(code, why string) M {
		discovery = code
		return M{"status": "not-checked", "reason": why, "pins": []M{}}
	}
	files, blobs, err := commitFiles(repo, sha, deadline)
	if err != nil {
		return unknown("list_failed", "cannot list the commit's dependency files")
	}
	reader := &blobReader{repo: repo, blobs: blobs, deadline: deadline}
	read := func(file string) string {
		if len(staged) > 0 {
			if text, found := staged[0][file]; found {
				return text
			}
		}
		return reader.read(file)
	}
	var cfg string
	if blobs[".gate.toml"] != "" {
		cfg = read(".gate.toml")
	}
	include, err := discover.DependencyScope(cfg)
	if err != nil {
		reader.close()
		return unknown("scope_failed", "could not establish dependency discovery scope")
	}
	var pins []pin
	local := localCargo{map[string]map[string]any{}, map[string]string{}}
	external := map[string]string{}
	ageRules := map[string]string{}
	for file := range blobs {
		if !include(file) {
			continue
		}
		switch path.Base(file) {
		case "Cargo.toml", "package.json", "pnpm-workspace.yaml", "Package.swift", "project.pbxproj", "Cargo.lock", "pnpm-lock.yaml", "Package.resolved", "go.mod", ".gate.toml", "project.yml", "project.yaml":
			if ctx.Err() != nil || stopping.Load() || reader.err != nil {
				reader.close()
				return unknown("interrupted", "dependency discovery was interrupted")
			}
			text := read(file)
			if advisory && (path.Base(file) == "Cargo.lock" || path.Base(file) == "pnpm-lock.yaml") {
				external[file] = text
			}
			if path.Base(file) == "Cargo.toml" || path.Base(file) == "Cargo.lock" {
				local.add(file, text)
			}
			if path.Base(file) == "pnpm-workspace.yaml" && strings.Contains(text, "minimumReleaseAgeExclude") {
				ageRules[path.Join(path.Dir(file), "pnpm-lock.yaml")] = text
			}
			if strings.Contains(strings.ToLower(text), "rightkit") || strings.Contains(text, "\\u") {
				pins = append(pins, lockedPins(file, text)...)
			}
		}
	}
	if len(external) > 0 {
		defer externalWarnings(external)
	}
	drift := local.drift()
	var producers []M
	if len(pins) > 0 && files["Cargo.toml"] && files["pnpm-workspace.yaml"] && files["package.json"] {
		owned := producerPins(repo, files, read)
		pins = slices.DeleteFunc(pins, func(p pin) bool {
			why := owned(p)
			if why == "" {
				return false
			}
			producers = append(producers, M{"lock": p.lock, "name": p.name, "reason": why})
			return true
		})
	}
	reader.close()
	if reader.err != nil || ctx.Err() != nil || stopping.Load() {
		return unknown("read_incomplete", "could not finish reading dependency files")
	}
	// Producer-owned pins have been accounted for. There is nothing to ask
	// a registry when no consumer pins remain.
	if len(pins) == 0 && len(drift) == 0 {
		discovery = "no_consumer_pins"
		counts := M{}
		doc := M{"status": "current", "counts": counts, "pins": []M{}, "seconds": time.Since(started).Seconds(),
			"discovery_seconds": time.Since(started).Seconds(), "registry_seconds": map[string]float64{}}
		if len(producers) > 0 {
			counts["producer_locked"] = len(producers)
			doc["producer_locked"] = producers
		}
		return doc
	}
	slices.SortStableFunc(pins, func(a, b pin) int {
		return strings.Compare(a.lock+"\x00"+a.name+"\x00"+a.version, b.lock+"\x00"+b.name+"\x00"+b.version)
	})
	pins = slices.Compact(pins)
	key := func(one pin) string {
		if one.kind == "tool" && one.source == "" && fullRevision.MatchString(one.version) {
			return "tool\x00" + one.name + "\x00" + one.version
		}
		if one.registryKind() == "swift" {
			return "swift\x00" + one.source
		}
		return one.registryKind() + "\x00" + one.name + "\x00" + one.source
	}
	// Launch the public sources together. A large Cargo lock must not
	// consume the deadline before the Go proxy or Git tag query even starts.
	// Abbreviated npm metadata omits publication times. Only ask for the
	// full document if a workspace has a matching, incomplete exact selector.
	dates := map[string]bool{}
	for _, one := range pins {
		if rules := ageRules[one.lock]; rules != "" && one.kind == "npm" && refreshNPMAges(rules, map[string]string{one.name: one.version}) != rules {
			dates[one.name] = true
		}
	}
	answers := map[string]*pinRequest{}
	queues := map[string]chan pin{}
	for _, one := range pins {
		if one.retired() || one.version == "" || one.source != "" && one.registryKind() != "swift" || answers[key(one)] != nil {
			continue
		}
		source := one.registryKind()
		if source == "tool" {
			source = "go"
		}
		answers[key(one)] = &pinRequest{published: published{why: "not reached before the deadline"}, source: source}
		if queues[source] == nil {
			queues[source] = make(chan pin, len(pins))
		}
		queues[source] <- one
	}
	if len(answers) > 0 {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-time.After(100 * time.Millisecond):
					if stopping.Load() {
						cancel()
						return
					}
				}
			}
		}()
	}
	var all sync.WaitGroup
	queries = time.Now()
	for _, pending := range queues {
		close(pending)
		for range min(12, len(pending)) {
			all.Go(func() {
				for one := range pending {
					if ctx.Err() != nil {
						return
					}
					result := answers[key(one)]
					result.began = time.Now()
					result.published = askRegistry(ctx, one, dates[one.name])
					result.ended = time.Now()
					result.finished = result.ended.Sub(queries).Seconds()
				}
			})
		}
	}
	all.Wait()
	end := time.Now()
	if history != nil {
		stop := ctx.Err()
		limit, _ := ctx.Deadline()
		history.interval("pin_discovery", "pins", started, queries, M{"occurrence": occurrence, "status": "complete", "input_count": len(pins), "timed_out": !queries.Before(limit)})
		history.pinRegistry(occurrence, queries, end, answers, stop)
	}
	// Per-source wall times overlap. A timeout is never a valid answer.
	registrySeconds := map[string]float64{}
	for _, q := range answers {
		if q.finished > 0 {
			registrySeconds[q.source] = max(registrySeconds[q.source], q.finished)
		}
	}
	var ages []M
	rows, counts, status := drift, M{}, "current"
	if len(drift) > 0 {
		counts["local-drift"] = len(drift)
		status = "stale"
	}
	for _, one := range pins {
		says := published{}
		if known := answers[key(one)]; known != nil {
			says = known.published
		}
		row := judgePin(one, says)
		if rules := ageRules[one.lock]; rules != "" && one.kind == "npm" && row["status"] == "current" && dates[one.name] &&
			says.released.After(started.Add(-24*time.Hour)) && !says.released.After(started) &&
			refreshNPMAges(rules, map[string]string{one.name: one.version}) != rules {
			ages = append(ages, M{"file": path.Join(path.Dir(one.lock), "pnpm-workspace.yaml"), "name": one.name, "version": one.version})
		}
		rows = append(rows, row)
		name := str(row, "status")
		before, _ := counts[name].(int)
		counts[name] = before + 1
		if name == "not-checked" && status != "stale" {
			status = "not-checked"
		} else if name != "current" && name != "not-checked" {
			status = "stale"
		}
	}
	doc := M{"status": status, "counts": counts, "pins": rows, "seconds": time.Since(started).Seconds(), "discovery_seconds": queries.Sub(started).Seconds(), "registry_seconds": registrySeconds}
	if len(ages) > 0 {
		doc["age_updates"] = ages
	}
	if len(producers) > 0 {
		counts["producer_locked"] = len(producers)
		doc["producer_locked"] = producers
	}
	return doc
}

// pinLines says it to a person: what is old, what could not be checked, and nothing at all in a repository with no RightKit package.
func pinLines(doc M) (lines []string) {
	if why := str(doc, "reason"); why != "" {
		return []string{"RightKit versions NOT checked: " + why}
	}
	rows := objs(doc["pins"])
	if n := len(objs(doc["producer_locked"])); n > 0 {
		defer func() {
			lines = append(lines, fmt.Sprintf("%d verified RightKit workspace or bootstrap dependencies are managed in the producer", n))
		}()
	}
	if len(rows) == 0 {
		return nil
	}
	var unasked []string
	for _, direct := range []bool{true, false} { // first what the app can raise itself
		for _, row := range rows {
			if row["direct"] != direct {
				continue
			}
			line := "  " + str(row, "lock") + ": " + str(row, "name") + " " + str(row, "locked")
			switch str(row, "status") {
			case "current":
				continue
			case "not-checked":
				unasked = append(unasked, line+" — "+str(row, "reason"))
				continue
			case "retired", "other-source":
				line += " — " + str(row, "reason")
			case "local-drift":
				line += " differs from its local manifest"
			case "withdrawn":
				line += " was WITHDRAWN"
			case "different":
				line += " — " + str(row, "reason")
			}
			if latest := str(row, "latest"); latest != "" {
				if row["basis"] != nil {
					line += ", " + str(row, "basis") + " is " + latest
				} else {
					line += ", newest is " + latest
				}
			}
			if row["different_series"] == true {
				line += " (different release series)"
			}
			lines = append(lines, line+either(direct, "", " (another package asks for it)"))
		}
	}
	if len(lines) > 0 {
		lines = append([]string{fmt.Sprintf("Blocked: %d of %d dependency pins need updates", len(lines), len(rows))}, lines...)
	}
	if len(unasked) > 0 {
		lines = append(lines, fmt.Sprintf("NOT checked: %d of %d RightKit packages", len(unasked), len(rows)))
		lines = append(lines, unasked...)
	}
	if len(lines) == 0 {
		lines = []string{fmt.Sprintf("All %d RightKit pins match their sources", len(rows))}
	}
	return lines
}

type pinRequest struct {
	published
	source       string
	began, ended time.Time
	finished     float64
}

// Each source shares the same query start and deadline. Count unique lookups,
// including never-started work, separately from rows in the lockfiles.
func (h *historyWriter) pinRegistry(occurrence string, start, end time.Time, answers map[string]*pinRequest, stop error) {
	type stats struct {
		completed, failed, unrun int
		last                     time.Time
	}
	counts := map[string]*stats{}
	for _, q := range answers {
		role := q.source
		switch role {
		case "crate", "npm", "swift", "go":
		default:
			role = "other"
		}
		if counts[role] == nil {
			counts[role] = &stats{}
		}
		n := counts[role]
		if q.began.IsZero() {
			n.unrun++
			continue
		}
		if q.ended.After(n.last) {
			n.last = q.ended
		}
		if q.why != "" {
			n.failed++
		} else {
			n.completed++
		}
	}
	if len(counts) == 0 {
		h.interval("pin_registry", "none", start, end, M{"occurrence": occurrence, "input_count": 0, "status": "skipped"})
		return
	}
	for source, n := range counts {
		until := n.last
		if n.unrun > 0 {
			until = end
		}
		data := M{"occurrence": occurrence, "input_count": n.completed + n.failed + n.unrun, "completed": n.completed, "failed": n.failed, "unrun": n.unrun}
		if n.unrun+n.failed > 0 && stop == context.DeadlineExceeded {
			data["reason"] = "shared_deadline"
		} else if n.unrun+n.failed > 0 && stop == context.Canceled {
			data["reason"] = "shared_cancelled"
		}
		h.interval("pin_registry", source, start, until, data)
	}
}
