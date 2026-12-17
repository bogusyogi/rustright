// Cargo rebuild audit: compare actual compiler work with changes since a step passed.
// Unexplained rebuilds are observed and logged to logs/cache-anomalies.jsonl without failing valid builds.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	j.Log = lastN(append(j.Log, entry), journalKeep)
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
		name := path[strings.LastIndex(path, "/")+1:]
		if name == "Cargo.lock" || name == "Cargo.toml" || strings.HasPrefix(name, "rust-toolchain") ||
			strings.Contains("/"+path, "/.cargo/") {
			return true
		}
	}
	return false
}

// A path not made yet is resolved through the nearest folder above it that is (CI, 11 December: under macOS's
// /var, a link to /private/var, and a Windows short name, a compile into a folder not yet made was taken for one
// outside the gate's target folder).
func realPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	if parent := filepath.Dir(abs); parent != abs {
		return filepath.Join(realPath(parent), filepath.Base(abs))
	}
	return abs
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
		folders[pkg] = either(rel == ".", "", rel+"/")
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
	prefix := either(wsDir != "" && wsDir != ".", wsDir+"/", "")
	names := map[string]bool{}
	for path := range touched {
		names[path] = true
		if prefix != "" && strings.HasPrefix(path, prefix) {
			names[path[len(prefix):]] = true
		}
	}
	out := []M{}
next:
	for _, pkg := range seen.compiled {
		reason := seen.reasons[pkg]
		if folder, ok := folders[pkg]; (ok && dirtyFolders[folder]) || strings.Contains(reason, "dependency") {
			continue
		}
		for name := range names {
			if name != "" && strings.Contains(strings.ReplaceAll(reason, "\\", "/"), name) {
				continue next
			}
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

func unitUseFile(name string) string { return sharedPath("unit-use", digestOf([]string{name})+".json") }

// noteUse records when Cargo last built or reused each package, by name, one small file per package: the evidence
// gate trim goes by before it takes a package's units out of the machine's build folder (RR-02/03, Revision 3 §3).
// One file per package, written whole, so two steps ending at once cannot lose each other's refresh.
func noteUse(seen cargoSeen) {
	pkgs := seen.compiled
	for pkg := range seen.fresh {
		pkgs = append(pkgs, pkg)
	}
	for _, pkg := range pkgs {
		name, _, _ := strings.Cut(pkg, " v")
		_ = writeJSON(unitUseFile(name), M{"name": name, "at": now()})
	}
}

// auditReview observes one finished Cargo step without aborting valid builds.
// Unexplained rebuilds are recorded in result.json, logs/cache-alerts.log, and
// structured JSONL at logs/cache-anomalies.jsonl so downstream tooling can file
// a deduplicated issue without stalling builds.
func auditReview(base, src, repo, sha string, ws *Workspace, step planStep, want expectation,
	logPath string, passed bool, jobID string) M {
	seen := parseCargoLog(logPath)
	if len(seen.compiled) == 0 && len(seen.fresh) == 0 {
		return nil
	}
	noteUse(seen)
	found := M{"compiled": len(seen.compiled), "reused": len(seen.fresh)}
	var surprises []M
	if want.Note != "" {
		found["note"] = want.Note
	} else {
		surprises = unexpectedRebuilds(seen, want.Touched, src, filepath.ToSlash(ws.Dir))
	}
	marksPath, ident := marksFile(base, ws.ID), stepIdentity(ws.ID, step)
	marks := readJSON(marksPath)
	if marks == nil {
		marks = M{}
	}
	if len(surprises) > 0 {
		found["unexpected"] = surprises
		stamp := time.Now().Format("2006-01-02 15:04:05")
		sig := make([]string, 0, len(surprises))
		for _, item := range surprises {
			sig = append(sig, str(item, "crate")+"|"+str(item, "reason"))
			appendLine(p("logs", "cache-alerts.log"), fmt.Sprintf("%s  job=%s  workspace=%s  step=%s  crate=%s  reason=%s",
				stamp, jobID, ws.ID, step.Name, item["crate"], item["reason"]))
		}
		slices.Sort(sig)
		anomalyKey := digestOf([]any{ws.ID, step.Name, sig})[:16]
		if raw, err := json.Marshal(M{
			"ts": now(), "issue_repo": anomalyIssueRepo, "anomaly_key": anomalyKey,
			"repo": repo, "commit": sha, "job": jobID, "workspace": ws.ID,
			"step": step.Name, "compiled": len(seen.compiled), "reused": len(seen.fresh),
			"unexpected": surprises,
		}); err == nil {
			appendLine(p("logs", "cache-anomalies.jsonl"), string(raw))
		}
		noteAnomalyGitHub(repo, sha, ws.ID, step.Name, jobID, anomalyKey, surprises)
	}
	// A step that passed is the next one's comparison, whatever was noted of it (row 1): noted every time.
	if delete(marks, ident); passed {
		marks[ident] = readJournal(base).Seq
	}
	_ = writeJSON(marksPath, marks)
	return found
}

func auditAlerts() (int, []string) {
	lines := splitLines(strings.ToValidUTF8(readText(p("logs", "cache-alerts.log")), "�"))
	return len(lines), lastN(lines, 5)
}
