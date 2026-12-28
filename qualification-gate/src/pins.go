// The RightKit versions a commit locks, held against what is published now. Adrian, 28 December 2026: "at pre flight, all pins should be
// checked and any that are not latest should be warned or even stopped". It warns and stops nothing. The registries are asked again on
// every run: the answer is no part of the stored preflight, so a cached pass cannot hide an old pin.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	cratesIndex = "https://index.crates.io/"
	npmRegistry = "https://registry.npmjs.org/"
	swiftHost   = "https://github.com/"
	pinsWait    = 10 * time.Second // for all the registries together; what has not answered by then is not checked

	npmLocked = regexp.MustCompile(`^  '?(@rightkit/[A-Za-z0-9._-]+)@([^'(]+?)'?:$`)
	npmDirect = regexp.MustCompile(`^      '?(@rightkit/[A-Za-z0-9._-]+)'?:$`)
	npmResult = regexp.MustCompile(`^        version: '?([^\s'(]+)`)
	cargoLine = regexp.MustCompile(`^(name|version|source) = "([^"]*)"$`)
	cargoNeed = regexp.MustCompile(`^ "([^" ]+)(?: ([^" ]+))?`)
	swiftTag  = regexp.MustCompile(`refs/tags/v?(\d+\.\d+\.\d+[0-9A-Za-z.+-]*)[\n\x00]`)
	wholeVer  = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)
)

// pin is one RightKit package a lock file holds.
type pin struct {
	lock, kind, name, version string
	direct                    bool   // the app asks for it itself, so the app can raise it
	source                    string // where it comes from when that is not the public registry, or for Swift the repository
}

func rightKitCrate(name string) bool {
	return name == "rightkit" || strings.HasPrefix(name, "rightkit-")
}

// lockedPins reads the pins of one lock file.
func lockedPins(file, text string) (pins []pin) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	switch path.Base(file) {
	case "Cargo.lock":
		direct := map[string]bool{}
		for _, block := range strings.Split(text, "[[package]]\n")[1:] {
			field := map[string]string{}
			for line := range strings.SplitSeq(block, "\n") {
				if m := cargoLine.FindStringSubmatch(line); m != nil {
					field[m[1]] = m[2]
				} else if m := cargoNeed.FindStringSubmatch(line); m != nil && field["source"] == "" { // a package of this workspace
					direct[m[1]], direct[m[1]+" "+m[2]] = true, true
				}
			}
			if !rightKitCrate(field["name"]) || field["source"] == "" {
				continue
			}
			found := pin{lock: file, kind: "crate", name: field["name"], version: field["version"]}
			if field["source"] != "registry+https://github.com/rust-lang/crates.io-index" && field["source"] != "sparse+https://index.crates.io/" {
				found.source = field["source"]
			}
			pins = append(pins, found)
		}
		several := map[string]int{}
		for _, one := range pins {
			several[one.name]++
		}
		for i, one := range pins { // Cargo writes the version only where the lock holds several
			pins[i].direct = direct[one.name+" "+one.version] || several[one.name] == 1 && direct[one.name]
		}
	case "pnpm-lock.yaml":
		direct, section, name := map[string]bool{}, "", ""
		for line := range strings.SplitSeq(text, "\n") {
			if line != "" && line[0] != ' ' {
				section, name = line, ""
			} else if section == "importers:" {
				if m := npmDirect.FindStringSubmatch(line); m != nil {
					name = m[1]
				} else if m := npmResult.FindStringSubmatch(line); m != nil && name != "" {
					direct[name+"@"+m[1]], name = true, ""
				}
			} else if m := npmLocked.FindStringSubmatch(line); m != nil && section == "packages:" {
				found := pin{lock: file, kind: "npm", name: m[1], version: m[2], direct: direct[m[1]+"@"+m[2]]}
				if !wholeVer.MatchString(m[2]) { // a folder, an archive or a repository
					found.source = m[2]
				}
				pins = append(pins, found)
			}
		}
	case "Package.resolved":
		var doc struct {
			Pins []struct {
				Identity, Location string
				State              struct{ Version, Revision string }
			}
		}
		if json.Unmarshal([]byte(text), &doc) != nil {
			return []pin{{lock: file, kind: "swift", name: "rightkit", source: "unreadable"}}
		}
		for _, one := range doc.Pins {
			if one.Identity == "rightkit" {
				pins = append(pins, pin{lock: file, kind: "swift", name: "rightkit", version: one.State.Version, direct: true, source: one.Location})
			}
		}
	}
	return pins
}

// published is what a registry says of one package: every version it still offers, and the one it calls the latest.
type published struct {
	offered   []string
	withdrawn map[string]bool // yanked, or deprecated on npm
	latest    string          // npm's own; elsewhere it is the highest
	why       string          // it was not asked, or did not answer
}

func askRegistry(ctx context.Context, one pin) (says published) {
	says.withdrawn = map[string]bool{}
	address, accept := npmRegistry+strings.Replace(one.name, "/", "%2f", 1), "application/vnd.npm.install-v1+json"
	switch one.kind {
	case "crate": // every crate asked for here has a name longer than three letters, so its folder is its first four
		address, accept = cratesIndex+one.name[:2]+"/"+one.name[2:4]+"/"+one.name, "*/*"
	case "swift":
		if !strings.HasPrefix(one.source, swiftHost) {
			says.why = "its repository is not on " + swiftHost
			return says
		}
		address, accept = strings.TrimSuffix(strings.TrimSuffix(one.source, "/"), ".git")+".git/info/refs?service=git-upload-pack", "*/*"
	}
	request, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		says.why = err.Error()
		return says
	}
	request.Header.Set("Accept", accept)
	request.Header.Set("User-Agent", "gate")
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		says.why = "no answer: " + err.Error()
		return says
	}
	defer answer.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(answer.Body, 32<<20))
	if err != nil || answer.StatusCode != http.StatusOK {
		says.why = either(err != nil, fmt.Sprint("the answer broke off: ", err), "it answered "+answer.Status)
		return says
	}
	switch one.kind {
	case "crate":
		for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
			var row struct {
				Vers   string
				Yanked bool
			}
			if json.Unmarshal([]byte(line), &row) != nil || row.Vers == "" {
				says.why = "its answer cannot be read"
				return says
			}
			says.offered, says.withdrawn[row.Vers] = append(says.offered, row.Vers), row.Yanked
		}
	case "npm":
		var doc struct {
			Tags     map[string]string `json:"dist-tags"`
			Versions map[string]struct{ Deprecated any }
		}
		if json.Unmarshal(raw, &doc) != nil {
			says.why = "its answer cannot be read"
			return says
		}
		for version, row := range doc.Versions {
			gone := row.Deprecated != nil && row.Deprecated != false && row.Deprecated != ""
			says.offered, says.withdrawn[version] = append(says.offered, version), gone
		}
		says.latest = doc.Tags["latest"]
	case "swift":
		for _, m := range swiftTag.FindAllStringSubmatch(string(raw), -1) {
			says.offered = append(says.offered, m[1])
		}
	}
	if len(says.offered) == 0 {
		says.why = "it names no version"
	}
	return says
}

// verOrder compares two versions as semver does; a version it cannot read is the lowest.
func verOrder(a, b string) int {
	x, y := wholeVer.FindStringSubmatch(a), wholeVer.FindStringSubmatch(b)
	if x == nil || y == nil {
		return either(x != nil, 1, either(y != nil, -1, 0))
	}
	number := func(p, q string) int {
		n, _ := strconv.ParseUint(p, 10, 64)
		m, _ := strconv.ParseUint(q, 10, 64)
		return either(n < m, -1, either(n > m, 1, 0))
	}
	for i := 1; i <= 3; i++ {
		if c := number(x[i], y[i]); c != 0 {
			return c
		}
	}
	if x[4] == "" || y[4] == "" { // a pre-release is before its release
		return either(x[4] == y[4], 0, either(x[4] == "", 1, -1))
	}
	p, q := strings.Split(x[4], "."), strings.Split(y[4], ".")
	digits := func(s string) bool { return strings.Trim(s, "0123456789") == "" }
	for i := range min(len(p), len(q)) {
		c := strings.Compare(p[i], q[i])
		if digits(p[i]) && digits(q[i]) {
			c = number(p[i], q[i])
		} else if digits(p[i]) != digits(q[i]) {
			c = either(digits(p[i]), -1, 1)
		}
		if c != 0 {
			return c
		}
	}
	return len(p) - len(q)
}

// sameLine says that Cargo and npm take b for a without a changed requirement: the leftmost number that is not 0 stays.
func sameLine(a, b string) bool {
	x, y := wholeVer.FindStringSubmatch(a), wholeVer.FindStringSubmatch(b)
	if x == nil || y == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		if x[i] != y[i] {
			return false
		} else if x[i] != "0" {
			return true
		}
	}
	return true
}

// judgePin is the pin beside what is published. Its status is current, behind, withdrawn, other-source or not-checked.
func judgePin(one pin, says published) M {
	row := M{"lock": one.lock, "kind": one.kind, "name": one.name, "locked": one.version, "direct": one.direct}
	switch {
	case one.source != "" && one.kind != "swift":
		row["status"], row["reason"] = "other-source", one.source
		return row
	case one.version == "":
		row["status"], row["reason"] = "other-source", either(one.source == "unreadable", "the lock file cannot be read", "a branch or a commit, and no version")
		return row
	case says.why != "":
		row["status"], row["reason"] = "not-checked", says.why
		return row
	}
	early := strings.Contains(strings.SplitN(one.version, "+", 2)[0], "-") // on a pre-release already, so newer pre-releases count
	latest, near := "", ""
	for _, version := range says.offered {
		if says.withdrawn[version] || !early && strings.Contains(strings.SplitN(version, "+", 2)[0], "-") {
			continue
		}
		if !early && says.latest != "" && verOrder(version, says.latest) > 0 { // published, and not yet called the latest
			continue
		}
		if verOrder(version, latest) > 0 {
			latest = version
		}
		if sameLine(one.version, version) && verOrder(version, near) > 0 {
			near = version
		}
	}
	gone := says.withdrawn[one.version] || !slices.Contains(says.offered, one.version)
	row["latest"], row["latest_compatible"] = latest, near
	switch {
	case gone:
		row["status"] = "withdrawn"
	case verOrder(one.version, latest) < 0:
		row["status"], row["breaking"] = "behind", !sameLine(one.version, latest)
	default:
		row["status"] = "current"
	}
	return row
}

// startPins asks the registries while the checks run. Call what it returns for the rows, in the order of the lock files.
func startPins(repo, sha string) func() M {
	done := make(chan M, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- M{"status": "not-checked", "reason": fmt.Sprintf("the gate stopped on an error: %v", r), "pins": []M{}}
			}
		}()
		done <- checkPins(repo, sha)
	}()
	return sync.OnceValue(func() M { return <-done })
}

func checkPins(repo, sha string) M {
	entries, err := commitEntries(repo, sha)
	if err != nil {
		return M{"status": "not-checked", "reason": "the commit's lock files cannot be listed: " + err.Error(), "pins": []M{}}
	}
	var pins []pin
	for file, entry := range entries {
		if entry[0] != "blob" || !slices.Contains([]string{"Cargo.lock", "pnpm-lock.yaml", "Package.resolved"}, path.Base(file)) {
			continue
		}
		text, err := git(repo, "cat-file", "blob", entry[1])
		if err != nil {
			return M{"status": "not-checked", "reason": file + " cannot be read: " + err.Error(), "pins": []M{}}
		}
		pins = append(pins, lockedPins(file, text)...)
	}
	slices.SortStableFunc(pins, func(a, b pin) int {
		return strings.Compare(a.lock+"\x00"+a.name+"\x00"+a.version, b.lock+"\x00"+b.name+"\x00"+b.version)
	})
	ctx, cancel := context.WithTimeout(context.Background(), pinsWait)
	defer cancel()
	key := func(one pin) string {
		return one.kind + "\x00" + one.name + either(one.kind == "swift", "\x00"+one.source, "")
	}
	answers, places := map[string]*published{}, make(chan struct{}, 16)
	var all sync.WaitGroup
	for _, one := range pins {
		if one.version == "" || one.source != "" && one.kind != "swift" || answers[key(one)] != nil {
			continue
		}
		says := &published{}
		answers[key(one)] = says
		all.Go(func() {
			places <- struct{}{}
			defer func() { <-places }()
			*says = askRegistry(ctx, one)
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
	unasked, whys, current := 0, []string{}, 0
	for _, direct := range []bool{true, false} { // first what the app can raise itself
		for _, row := range rows {
			if row["direct"] != direct {
				continue
			}
			line := "  " + str(row, "lock") + ": " + str(row, "name") + " " + str(row, "locked")
			newer := func() {
				if latest := str(row, "latest"); latest != "" {
					line += ", newest is " + latest
				}
				if row["breaking"] == true {
					line += " (breaking)"
				}
				if near := str(row, "latest_compatible"); near != "" && near != str(row, "latest") && verOrder(near, str(row, "locked")) > 0 {
					line += ", newest compatible is " + near
				}
				line += either(direct, "", " (another package asks for it)")
			}
			switch str(row, "status") {
			case "current":
				current++
				continue
			case "not-checked":
				unasked++
				if why := str(row, "kind") + ": " + str(row, "reason"); !slices.Contains(whys, why) && len(whys) < 3 {
					whys = append(whys, why)
				}
				continue
			case "behind":
				newer()
			case "withdrawn":
				line += " was WITHDRAWN"
				newer()
			case "other-source":
				line += " is not a published version: " + str(row, "reason")
			}
			lines = append(lines, line)
		}
	}
	if len(lines) > 0 {
		lines = append([]string{fmt.Sprintf("WARNING: %d of %d RightKit packages are not on the newest published version", len(lines), len(rows))}, lines...)
	}
	if unasked > 0 {
		lines = append(lines, fmt.Sprintf("NOT checked: %d of %d RightKit packages, so nothing is known of them (%s)", unasked, len(rows), strings.Join(whys, "; ")))
	}
	if len(lines) == 0 {
		lines = []string{fmt.Sprintf("all %d RightKit packages are on the newest published version", current)}
	}
	return lines
}
