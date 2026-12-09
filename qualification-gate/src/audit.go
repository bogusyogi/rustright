// Cargo rebuild audit: compare actual compiler work with changes since a step passed.
// Unexplained rebuilds fail qualification; a refusal permits controlled recovery.
package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var cargoLine = regexp.MustCompile(`^\s+(Fresh|Dirty|Compiling|Checking) (\S+) v(\S+?)(?: \(([^)]*)\))?(?:: (.*))?$`)

const (
	journalKeep = 300  // journal entries kept
	journalMany = 5000 // more rewritten files than this counts as "everything"
	noReason    = "cargo gave no reason: its output was missing, or this step had never built it"
)

// journalEntry is one move of the build copy. All is set when what was
// rewritten is unknown, or everything.
type journalEntry struct {
	Seq   int      `json:"seq"`
	Files []string `json:"files,omitempty"`
	All   bool     `json:"all,omitempty"`
}

type journal struct {
	Seq int            `json:"seq"`
	Log []journalEntry `json:"log"`
}

func readJournal(base string) journal {
	var j journal
	readJSONInto(filepath.Join(base, "sync.json"), &j)
	return j
}

// noteSync records the files the build copy's move to a commit just
// rewrote. known is false when that is unknown or everything.
func noteSync(base string, rewritten []string, known bool) int {
	j := readJournal(base)
	if known && len(rewritten) == 0 {
		return j.Seq
	}
	if known && len(rewritten) > journalMany {
		known = false
	}
	j.Seq++
	entry := journalEntry{Seq: j.Seq, All: !known}
	if known {
		entry.Files = rewritten
	}
	j.Log = append(j.Log, entry)
	if len(j.Log) > journalKeep {
		j.Log = j.Log[len(j.Log)-journalKeep:]
	}
	_ = writeJSON(filepath.Join(base, "sync.json"), j)
	return j.Seq
}

// touchedSince is the files rewritten after journal position seq. ok is
// false when that is not known (everything was rewritten, or the journal no
// longer goes back that far).
func touchedSince(base string, seq int) (map[string]bool, bool) {
	j := readJournal(base)
	var newer []journalEntry
	for _, entry := range j.Log {
		if entry.Seq > seq {
			newer = append(newer, entry)
		}
	}
	if seq > j.Seq || len(newer) != j.Seq-seq {
		return nil, false
	}
	touched := map[string]bool{}
	for _, entry := range newer {
		if entry.All {
			return nil, false
		}
		for _, f := range entry.Files {
			touched[f] = true
		}
	}
	return touched, true
}

type cargoSeen struct {
	fresh    map[string]bool
	compiled []string
	reasons  map[string]string
	local    map[string]string
}

// parseCargoLog reads cargo's verbose package lines from a step's log.
func parseCargoLog(logPath string) cargoSeen {
	seen := cargoSeen{fresh: map[string]bool{}, reasons: map[string]string{}, local: map[string]string{}}
	f, err := os.Open(logPath)
	if err != nil {
		return seen
	}
	defer f.Close()
	compiled := map[string]bool{}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1024*1024), 64*1024*1024)
	for scanner.Scan() {
		found := cargoLine.FindStringSubmatch(strings.TrimRight(scanner.Text(), "\r\n"))
		if found == nil {
			continue
		}
		kind, name, ver, where, reason := found[1], found[2], found[3], found[4], found[5]
		pkg := name + " v" + ver
		if where != "" && (filepath.IsAbs(where) || strings.HasPrefix(where, "/")) {
			seen.local[pkg] = where
		}
		switch kind {
		case "Fresh":
			seen.fresh[pkg] = true
		case "Dirty":
			seen.reasons[pkg] = reason
		default:
			if !compiled[pkg] {
				compiled[pkg] = true
				seen.compiled = append(seen.compiled, pkg)
			}
		}
	}
	return seen
}

// wholeWorkspace is true when a rewritten file can make any crate rebuild.
func wholeWorkspace(touched map[string]bool) bool {
	for path := range touched {
		name := path
		if i := strings.LastIndex(path, "/"); i >= 0 {
			name = path[i+1:]
		}
		if name == "Cargo.lock" || name == "Cargo.toml" || strings.HasPrefix(name, "rust-toolchain") ||
			strings.Contains("/"+path, "/.cargo/") {
			return true
		}
	}
	return false
}

func realPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

// unexpectedRebuilds is the compiled packages that nothing accounts for.
func unexpectedRebuilds(seen cargoSeen, touched map[string]bool, src, wsDir string) []M {
	src = realPath(src)
	folders := map[string]string{}
	for pkg, where := range seen.local {
		rel, err := filepath.Rel(src, realPath(where))
		if err != nil {
			continue
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "..") {
			continue
		}
		if rel == "." {
			folders[pkg] = ""
		} else {
			folders[pkg] = rel + "/"
		}
	}
	// Each rewritten file belongs to the deepest package folder holding it.
	dirtyFolders := map[string]bool{}
	for path := range touched {
		owner, found := "", false
		for _, folder := range folders {
			if strings.HasPrefix(path, folder) && (!found || len(folder) > len(owner)) {
				owner, found = folder, true
			}
		}
		if found {
			dirtyFolders[owner] = true
		}
	}
	prefix := ""
	if wsDir != "" && wsDir != "." {
		prefix = wsDir + "/"
	}
	names := map[string]bool{}
	for path := range touched {
		names[path] = true
		if prefix != "" && strings.HasPrefix(path, prefix) {
			names[path[len(prefix):]] = true
		}
	}
	out := []M{}
	for _, pkg := range seen.compiled {
		reason, hasReason := seen.reasons[pkg]
		if folder, ok := folders[pkg]; ok && dirtyFolders[folder] {
			continue
		}
		if hasReason && strings.Contains(reason, "dependency") {
			continue
		}
		named := false
		if hasReason && reason != "" {
			for name := range names {
				if name != "" && strings.Contains(strings.ReplaceAll(reason, "\\", "/"), name) {
					named = true
					break
				}
			}
		}
		if named {
			continue
		}
		if reason == "" {
			reason = noReason
		}
		out = append(out, M{"crate": pkg, "reason": reason})
	}
	return out
}

// stepIdentity is a step in a target folder, whatever commit it runs on.
func stepIdentity(wsID string, step planStep) string {
	return digestOf([]any{step.Class, wsID, step.Cmd, step.Extra})
}

// expectation is what a step may rebuild: the files rewritten since it last
// passed in this target folder. Note says why nothing is checked.
type expectation struct {
	Touched map[string]bool
	Note    string
}

func marksFile(base, wsID string) string { return filepath.Join(base, "audit", wsID+".json") }

func expected(base string, ws *Workspace, step planStep) expectation {
	mark, ok := num(readJSON(marksFile(base, ws.ID)), stepIdentity(ws.ID, step))
	if !ok {
		return expectation{Note: "first pass of this step here; nothing to compare with"}
	}
	touched, known := touchedSince(base, int(mark))
	if !known {
		return expectation{Note: "not checked: the build copy was filled afresh"}
	}
	if wholeWorkspace(touched) {
		return expectation{Note: "not checked: a lockfile, toolchain file, manifest or Cargo config changed"}
	}
	return expectation{Touched: touched}
}

const (
	stoppedEarly = "Nothing the gate changed since this step last passed here accounts for it, so the build was stopped before compiling."
	stoppedLate  = "Nothing the gate changed since this step last passed here accounts for it. The rebuild has already happened."
	whatItMeans  = "This points at the machine or the gate (a changed toolchain or setting, a damaged target folder), not at the code. Run it again: the next run is let through. The same message again means something keeps going cold."
)

// auditReview checks one finished step. found is nil when it did not run
// cargo; problem is not empty when the step must fail.
func auditReview(base, src string, ws *Workspace, step planStep, want expectation,
	logPath, lease string, passed bool, jobID string) (found M, problem string) {
	refused := takeRefused(lease)
	seen := parseCargoLog(logPath)
	if len(seen.compiled) == 0 && len(seen.fresh) == 0 && len(refused) == 0 {
		return nil, ""
	}
	found = M{"compiled": len(seen.compiled), "reused": len(seen.fresh)}
	surprises, how := refused, stoppedEarly
	if len(refused) > 0 {
		found["stopped"] = "before compiling"
	} else if want.Note != "" {
		found["note"] = want.Note
	} else {
		surprises, how = unexpectedRebuilds(seen, want.Touched, src, filepath.ToSlash(ws.Dir)), stoppedLate
	}
	marksPath, ident := marksFile(base, ws.ID), stepIdentity(ws.ID, step)
	marks := readJSON(marksPath)
	if marks == nil {
		marks = M{}
	}
	if len(surprises) > 0 {
		found["unexpected"] = surprises
		stamp := time.Now().Format("2006-01-02 15:04:05")
		lines := []string{}
		f, err := os.OpenFile(p("logs", "cache-alerts.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		for _, item := range surprises {
			lines = append(lines, fmt.Sprintf("unexpected rebuild: %s: %s", item["crate"], item["reason"]))
			if err == nil {
				fmt.Fprintf(f, "%s  job=%s  workspace=%s  step=%s  crate=%s  reason=%s\n",
					stamp, jobID, ws.ID, step.Name, item["crate"], item["reason"])
			}
		}
		if err == nil {
			f.Close()
		}
		problem = strings.Join(lines, "\n") + "\n" + how + "\n" + whatItMeans
		if len(refused) > 0 {
			// The target folder is still cold. Let the next run rebuild it.
			delete(marks, ident)
			_ = writeJSON(marksPath, marks)
		}
		return found, problem
	}
	if passed {
		marks[ident] = readJournal(base).Seq
		_ = writeJSON(marksPath, marks)
	}
	return found, ""
}

func auditAlerts() (int, []string) { return lastLines(p("logs", "cache-alerts.log"), 5) }
