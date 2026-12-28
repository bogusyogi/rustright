// RightKit pin warnings are fresh observations. They never enter a stored receipt.
package main

import (
	"context"
	"fmt"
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

// startPins asks the registries while the checks run. Call what it returns for the rows, in the order of the lock files.
func startPins(repo, sha string) func() M {
	done := make(chan M, 1)
	go func() {
		// Show completed warnings immediately, even when a build is still running.
		// The final JSON reply consumes the same result after releasing its locks.
		var result M
		defer func() {
			if recover() != nil {
				result = M{"status": "not-checked", "reason": "pin discovery did not complete", "pins": []M{}}
			}
			if lines := pinLines(result); len(lines) != 0 {
				eprint(strings.Join(lines, "\n"))
			}
			done <- result
		}()
		result = checkPins(repo, sha)
	}()
	return sync.OnceValue(func() M { return <-done })
}

func checkPins(repo, sha string) M {
	ctx, cancel := context.WithTimeout(context.Background(), pinsWait)
	defer cancel()
	deadline := now() + pinsWait.Seconds()
	unknown := func(why string) M {
		return M{"status": "not-checked", "reason": why, "pins": []M{}}
	}
	_, blobs, err := commitFiles(repo, sha, deadline)
	if err != nil {
		return unknown("cannot list the commit's dependency files")
	}
	reader := &blobReader{repo: repo, blobs: blobs, deadline: deadline}
	var pins []pin
	for file := range blobs {
		switch path.Base(file) {
		case "Cargo.lock", "pnpm-lock.yaml", "Package.resolved", "go.mod", ".gate.toml", "project.yml", "project.yaml":
			if ctx.Err() != nil || stopping.Load() || reader.err != nil {
				reader.close()
				return unknown("dependency discovery was interrupted")
			}
			pins = append(pins, lockedPins(file, reader.read(file))...)
		}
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
			return "tool"
		}
		return one.registryKind() + "\x00" + one.name + "\x00" + one.source
	}
	answers := map[string]*published{}
	pending := make(chan pin, len(pins))
	for _, one := range pins {
		if one.version == "" || one.source != "" && one.kind != "swift" || answers[key(one)] != nil {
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
		if name == "not-checked" && status != "warning" {
			status = "not-checked"
		} else if name != "current" && name != "not-checked" {
			status = "warning"
		}
	}
	return M{"status": status, "counts": counts, "pins": rows}
}

// pinLines says it to a person: what is old, what could not be checked, and nothing at all in a repository with no RightKit package.
func pinLines(doc M) (lines []string) {
	if why := str(doc, "reason"); why != "" {
		return []string{"RightKit versions NOT checked: " + why}
	}
	rows := objs(doc["pins"])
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
			case "other-source":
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
		lines = append([]string{fmt.Sprintf("WARNING: %d of %d RightKit pins need review", len(lines), len(rows))}, lines...)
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
