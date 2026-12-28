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
	return checkPins(repo, sha)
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
	why := "RightKit pins are stale or unverified. Run gate lock --rightkit in the consumer, resolve any reported conflicts & retry."
	r.preflight = M{"repo": r.repo, "commit": r.sha, "tree": r.tree, "status": "fail", "error": why}
	return false
}

func checkPins(repo, sha string, staged ...map[string]string) M {
	ctx, cancel := context.WithTimeout(context.Background(), pinsWait)
	defer cancel()
	deadline := now() + pinsWait.Seconds()
	unknown := func(why string) M {
		return M{"status": "not-checked", "reason": why, "pins": []M{}}
	}
	files, blobs, err := commitFiles(repo, sha, deadline)
	if err != nil {
		return unknown("cannot list the commit's dependency files")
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
		return unknown("could not establish dependency discovery scope")
	}
	var pins []pin
	for file := range blobs {
		if !include(file) {
			continue
		}
		switch path.Base(file) {
		case "Cargo.toml", "package.json", "pnpm-workspace.yaml", "Package.swift", "project.pbxproj", "Cargo.lock", "pnpm-lock.yaml", "Package.resolved", "go.mod", ".gate.toml", "project.yml", "project.yaml":
			if ctx.Err() != nil || stopping.Load() || reader.err != nil {
				reader.close()
				return unknown("dependency discovery was interrupted")
			}
			text := read(file)
			if strings.Contains(strings.ToLower(text), "rightkit") || strings.Contains(text, "\\u") {
				pins = append(pins, lockedPins(file, text)...)
			}
		}
	}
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
		return unknown("could not finish reading dependency files")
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
	answers := map[string]*published{}
	pending := make(chan pin, len(pins))
	for _, one := range pins {
		if one.retired() || one.version == "" || one.source != "" && one.registryKind() != "swift" || answers[key(one)] != nil {
			continue
		}
		answers[key(one)] = &published{why: "not reached before the deadline"}
		pending <- one
	}
	close(pending)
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
	for range min(12, len(answers)) {
		all.Go(func() {
			for one := range pending {
				if ctx.Err() != nil {
					return
				}
				*answers[key(one)] = askRegistry(ctx, one)
			}
		})
	}
	all.Wait()
	rows, counts, status := []M{}, M{}, "current"
	for _, one := range pins {
		says := published{}
		if known := answers[key(one)]; known != nil {
			says = *known
		}
		row := judgePin(one, says)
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
	doc := M{"status": status, "counts": counts, "pins": rows}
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
		lines = append([]string{fmt.Sprintf("Blocked: %d of %d RightKit pins need updates", len(lines), len(rows))}, lines...)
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
