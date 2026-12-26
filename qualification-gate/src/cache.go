// Content-keyed passes; schema changes invalidate only affected evidence.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Schema 3 binds each check to all its inputs. Change the schema only when pass semantics change.
const keySchema = 3

// Extra is the part of a key that is not the command or the inputs.
type Extra struct {
	Dir     string   `json:"dir"`
	Setup   []string `json:"setup"`
	Context Context  `json:"context"`
	Builds  string   `json:"builds,omitempty"` // tests: the commands that build what they test
	Tags    string   `json:"tags,omitempty"`   // workspaces that read tags: the repository's tags
	Staged  string   `json:"staged,omitempty"` // a workspace that takes inputs: what its producers stored
}

func sortedPairs(inputs [][2]string) [][2]string {
	out := append([][2]string{}, inputs...)
	sort.Slice(out, func(i, j int) bool {
		return out[i][0] < out[j][0] || (out[i][0] == out[j][0] && out[i][1] < out[j][1])
	})
	return out
}

func cacheKey(kind, ident, cmd string, inputs [][2]string, extra any) string {
	schema := keySchema
	switch kind {
	case "setup":
		// 26 December 2026: a setup's pass now also says that no refused compile was swallowed (P120, setup.go), so setups run once more too.
		schema = 6 // 5: per-invocation Node results and direct Rust compiler admission
	case "check", "test":
		// 26 December 2026: a pass now also says that no refused compile was swallowed and that tests ran (P120, P165). What an older Gate
		// stored does not say that, so checks and tests run once more after the update. Builds keep their passes, except a Rust build stored before the reads list
		// (26 December 2026): it has no list, so it runs once more, as a Rust build stored by Gate 0.6.39 does.
		schema = 6
	}
	return digestOf(struct {
		Schema int         `json:"schema"`
		Kind   string      `json:"kind"`
		ID     string      `json:"id"`
		Cmd    string      `json:"cmd"`
		Inputs [][2]string `json:"inputs"`
		Extra  any         `json:"extra"`
	}{schema, kind, ident, cmd, sortedPairs(inputs), extra})
}

func cachePath(k string) string { return p("cache", k[:2], k+".json") }

func stepIdent(rkey, wsID, step string) string { return rkey + "/" + wsID + "/" + step }

func cacheGet(k string) bool {
	record := readJSON(cachePath(k))
	return str(record, "key") == k && str(record, "status") == "pass"
}

// cachePut records that a step passed for this key: the next run of the same inputs is not run again.
func cachePut(k, kind, ident, commit, job string, seconds float64, cmd string, inputs [][2]string, extra any) {
	if err := writeJSON(cachePath(k), M{"key": k, "status": "pass", "kind": kind, "id": ident, "job": job,
		"first_commit": commit, "seconds": round3(seconds), "stored_at": now()}); err != nil { // the step runs again next time: its pass is not kept (attack 24, 3)
		eprint("gate: a pass could not be stored, so " + ident + " runs again next time: " + err.Error())
	}
}

// readsKeyA names the field of a cargo pass that lists the files its units read inside the repository and the commit does not hold, with
// their sums when it passed (26 December 2026: a stale engine or dist beside a new commit kept its pass). A pass without the field runs once more.
const readsKeyA = "reads"

// profileDepFilesA is the dep-info files (.d) directly in the workspace's target: <profile>/x.d, <profile>/examples/x.d (examples are finished
// programs that a test step builds too: cargo test compiles them, so a pass covers what they read), and the same under <triple>/<profile>/
// when the folder's name is a target triple (two dashes or more: x86_64-apple-darwin, aarch64-pc-windows-msvc). Nothing deeper is read: no
// deps/, build/ or incremental/ folder, whose files are other units' dep-info. Cargo puts one .d beside each finished program or library, and it
// names the sources of every path dependency and what build scripts name with rerun-if-changed. Layout read from a workspace's target folder on
// the Mac (Adrian's machine, 26 December 2026): no deps/ folder is used here.
func profileDepFilesA(target string) []string {
	var files []string
	add := func(pattern string) {
		found, _ := filepath.Glob(filepath.Join(target, pattern))
		files = append(files, found...)
	}
	add("*/*.d")
	add("*/examples/*.d")
	for _, pattern := range []string{"*/*/*.d", "*/*/examples/*.d"} {
		found, _ := filepath.Glob(filepath.Join(target, pattern))
		for _, file := range found {
			rel, err := filepath.Rel(target, file)
			if err != nil {
				continue
			}
			if triple := strings.Split(filepath.ToSlash(rel), "/")[0]; strings.Count(triple, "-") >= 2 {
				files = append(files, file)
			}
		}
	}
	sort.Strings(files)
	return files
}

// namesRustA is a step that compiles Rust by its command: cargo, rustc, or a Tauri build.
// The discovered app and journey steps are right-release's build-app and journeys-build, which compile Rust (26 December 2026); web-build is the web
// step the setup runs, and names no Rust.
var namesRustA = regexp.MustCompile(`\b(?:cargo|rustc|tauri)\b|\bright-release\s+(?:build-app|journeys-build)\b`)

// listsReadsA is whether a step's stored pass keeps the files its units read: every step of a workspace that is not Go or node, and any step that
// names Rust (26 December 2026). Other steps keep their passes as before, and no list is asked of them.
func listsReadsA(ws *Workspace, cmd string) bool {
	if productA.MatchString(cmd) || testBuildA.MatchString(cmd) {
		return true
	}
	// A lint, check, doc or fmt step makes no product and reads no list: its pass is judged on its key, as before lists (26 December 2026).
	// An ignored file a lint reads cannot make a wrong product, since a lint writes none.
	if lintA.MatchString(cmd) {
		return false
	}
	// A script of a cargo workspace may compile Rust, so it is asked; a known web tool is not.
	return ws.Kind != "go" && ws.Kind != "node" && !webToolA.MatchString(cmd)
}

// productA names the steps that make a product: a Cargo build, run, rustc or package, a Tauri build, and right-release's build-app and
// journeys-build. testBuildA names the steps that compile test programs, and lintA the steps that make none (26 December 2026).
var (
	productA   = regexp.MustCompile(`\bcargo\s+(?:[+-]\S+\s+)*(?:build|b|run|r|rustc|package)\b|\btauri\b|\bright-release\s+(?:build-app|journeys-build)\b`)
	testBuildA = regexp.MustCompile(`\bcargo\s+(?:[+-]\S+\s+)*(?:test|t|nextest)\b`)
	lintA      = regexp.MustCompile(`\bcargo\s+(?:[+-]\S+\s+)*(?:clippy|check|c|doc|fmt|rustfmt)\b`)
)

// webToolA names the known web and Go tools: a step that runs one of them compiles no Rust.
var webToolA = regexp.MustCompile(`\b(?:pnpm|npm|npx|yarn|bun|node|vite|tsc|eslint|prettier|go)\b`)

// keepsListA is whether a stored pass keeps its list: a step asked for one keeps it. With no dep-info at all, a product step keeps none (a
// program was due and is missing, so the pass runs once more); a test step or a script keeps an empty list, so its pass stands (26 December 2026).
func keepsListA(ws *Workspace, cmd, units string) bool {
	return listsReadsA(ws, cmd) && (units != "none" || !productA.MatchString(cmd))
}

// settleReadsA decides, before a part is compiled, which stored steps must run after all: one that reads files a step of this job has
// rebuilt (a web step's dist) or that changed since (the list). The steps before it decide first, in order (26 December 2026).
func settleReadsA(job M, ws *Workspace, repo string, steps []planStep) {
	for i := range steps {
		if steps[i].Run {
			job["ran"] = true
		} else if job["ran"] == true && listsReadsA(ws, steps[i].Cmd) && !readsStandA(repo, steps[i].Key) {
			steps[i].Run, job["ran"] = true, true
		}
	}
	for _, reason := range rerunChangedA(repo, steps) { // the steps before a Rust step of this part, when a file it embeds changed (26 December 2026)
		eprint("gate: " + ws.ID + ": " + reason)
		job["ran"] = true
	}
}

// depInfoA is the paths a dep-info file names as read: the words after "target: ", where "\ " and "\#" stand for a space and a hash,
// and a backslash at a line's end joins the next line. A drive letter's colon is not the separator, which has a space after it.
func depInfoA(text string) []string {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\\\r\n", " "), "\\\n", " ")
	_, rest, found := strings.Cut(text, ": ")
	if !found {
		return nil
	}
	var out []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(rest); i++ {
		switch c := rest[i]; {
		case c == '\\' && i+1 < len(rest) && (rest[i+1] == ' ' || rest[i+1] == '#'):
			cur.WriteByte(rest[i+1])
			i++
		case c == ' ' || c == '\n' || c == '\r' || c == '\t':
			flush()
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return out
}

// depMemoA remembers, for this process, what one dep-info file named that the commit does not hold. Its key is the repository, the commit,
// the file's path, size and mtime, so a file that changed is read again. Sums are never remembered: readsOfA takes them fresh.
var depMemoA sync.Map

// depMemoValA is what one dep-info file gave: the program it stands beside, and the repository files it names that the commit does not hold.
type depMemoValA struct {
	program string
	names   []string
}

// depNamesA is the program one dep-info file stands beside (the target before ": "), and the repository-relative files it names that the
// commit does not hold (memoised, see depMemoA). A file that is not there names nothing.
func depNamesA(repo, sha, file string) (string, []string, error) {
	info, err := os.Stat(file)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, nil
		}
		return "", nil, err // an error is an error, not a file that is not there (26 December 2026)
	}
	key := strings.Join([]string{repo, sha, file, strconv.FormatInt(info.Size(), 10), strconv.FormatInt(info.ModTime().UnixNano(), 10)}, "\x00")
	if known, ok := depMemoA.Load(key); ok {
		v := known.(depMemoValA)
		return v.program, v.names, nil
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, nil
		}
		return "", nil, err
	}
	before, _, _ := strings.Cut(string(raw), ": ")
	program := strings.TrimSpace(before)
	var paths []string
	for _, dep := range depInfoA(string(raw)) {
		if !filepath.IsAbs(dep) {
			continue
		}
		if rel, ok := repoRelA(repo, dep); ok {
			paths = append(paths, rel)
		}
	}
	var out []string
	if len(paths) > 0 {
		ids, err := objectIDs(repo, sha, paths)
		if err != nil {
			return "", nil, err
		}
		for _, pair := range ids {
			if pair[1] == "absent" {
				out = append(out, pair[0])
			}
		}
	}
	depMemoA.Store(key, depMemoValA{program: program, names: out})
	return program, out, nil
}

// readsOfA is what a cargo step read inside its repository that its commit does not hold, with the sums it read them at: the names in the
// dep-info files directly in the target (profileDepFilesA, each one memoised by depNamesA), without the files that are not there. Build folders
// are outside the repository, so they are never listed. With no dep-info file at all the units are "none": nothing is kept as a list, so the
// pass runs once more (26 December 2026). Build-script output under the shared build folder is not read: a test program's own include_str!
// of an ignored file is therefore not covered, and is named as uncovered in the report.
func readsOfA(repo, sha, target string) ([]M, string, error) {
	files := profileDepFilesA(target)
	if len(files) == 0 {
		return nil, "none", nil
	}
	seen := map[string]bool{}
	var names []string
	for _, file := range files {
		_, got, err := depNamesA(repo, sha, file)
		if err != nil {
			return nil, "listed", err
		}
		for _, rel := range got {
			if !seen[rel] {
				seen[rel] = true
				names = append(names, rel)
			}
		}
	}
	reads := []M{}
	for _, rel := range names { // a file that is missing is listed with an empty sum, so its appearing later is a change (26 December 2026)
		sum, err := digestA(filepath.Join(repo, filepath.FromSlash(rel)))
		if err != nil {
			return nil, "listed", err
		}
		reads = append(reads, M{"path": rel, "sha256": sum})
	}
	sort.Slice(reads, func(i, j int) bool { return str(reads[i], "path") < str(reads[j], "path") })
	return reads, "listed", nil
}

// cacheReadsPut keeps with a pass the files its step read (readsOfA) and how they were named. The pass is written first, so the list is only
// ever read with it.
func cacheReadsPut(k string, reads []M, units string) error {
	rec := readJSON(cachePath(k))
	if str(rec, "key") != k {
		return fmt.Errorf("the pass of %s is not stored", k)
	}
	rec[readsKeyA], rec["reads_units"] = reads, units
	return writeJSON(cachePath(k), rec)
}

// readsStandA is whether the files a stored cargo pass read inside its repository still have the sums it recorded. A pass without that list
// stands for nothing and runs once more. A missing file is a changed one. The first three that changed are named.
func readsStandA(repo, k string) bool {
	changed, listed := readsDiffA(repo, k)
	if !listed {
		eprint("gate: a stored pass has no list of the files it read, so its step runs once more")
		return false
	}
	if len(changed) == 0 {
		return true
	}
	eprint("a file a stored pass read has changed, so its step runs again: " + strings.Join(changed[:min(3, len(changed))], ", "))
	return false
}

// repoRelA is the slash-separated path of dep inside the repository, and false for a path outside it or in its git folder.
func repoRelA(repo, dep string) (string, bool) {
	rel, err := filepath.Rel(repo, filepath.Clean(dep))
	if err != nil || rel == "." || rel == ".." || rel == ".git" || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || strings.HasPrefix(rel, ".git"+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// changedDuringA is the repository files a step changed while it ran, which its pass cannot stand on (26 December 2026). A file counts when
// (a) the commit does not hold it (the names depNamesA remembers), (b) it is later than the start of the step, and (c) it is later than the
// program its dep-info stands beside. (a) and (b) leave out another crate's old programs, its sources and its files, and everything changed
// before the step: Cargo has compared those itself. (c) leaves out what the step made before it linked the program (a step's output before
// the compile). A program that is not there counts as never built, so a changed file then counts (no pass is kept). Equal times are not later
// (coarse file systems). Only the names and the programs' times are read: the dep-info files are read once per process (depMemoA).
func changedDuringA(repo, sha, target string, start time.Time) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, file := range profileDepFilesA(target) {
		program, names, err := depNamesA(repo, sha, file)
		if err != nil {
			return nil, err
		}
		var built time.Time // the program's time, read once a name is later than the start
		looked := false
		for _, rel := range names {
			if seen[rel] {
				continue
			}
			info, err := os.Stat(filepath.Join(repo, filepath.FromSlash(rel)))
			if err != nil && !os.IsNotExist(err) {
				return nil, err
			}
			if err != nil || !info.ModTime().After(start) {
				continue
			}
			if !looked {
				looked = true
				if p, err := os.Stat(program); err == nil {
					built = p.ModTime()
				}
			}
			if info.ModTime().After(built) {
				seen[rel] = true
				out = append(out, rel)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// stepStartA writes the start marker of a step into its target and returns the time the file system gave it: the clock the files of this
// step carry, not the wall clock. A zero time when the marker cannot be written, so every listed file counts as changed and no pass is kept.
func stepStartA(target string) time.Time {
	if err := os.MkdirAll(target, 0o755); err != nil {
		return time.Time{}
	}
	path := filepath.Join(target, ".gate-step-start")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		return time.Time{}
	}
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

// sumMemoA remembers, for this process, the sum of each file by its path, size and modification time (26 December 2026).
var sumMemoA sync.Map

// digestA is the sha256 of a file as it is now: "" when the file is not there, and an error when it is there and cannot be read. One file is
// hashed once for each path, size and time it has, however many checks ask in the process. A rewrite with the same size and time is not seen
// by this memory, as the dep-info memo does not see one either; coarse file systems can give that.
func digestA(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	if info.IsDir() {
		return "", fmt.Errorf("%s is a folder, not a file", path)
	}
	f, err := os.Open(path) // opened first, so a file that cannot be read now is an error even when its sum is remembered (26 December 2026)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	defer f.Close()
	key := strings.Join([]string{path, strconv.FormatInt(info.Size(), 10), strconv.FormatInt(info.ModTime().UnixNano(), 10)}, "\x00")
	if known, ok := sumMemoA.Load(key); ok {
		return known.(string), nil
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	sumMemoA.Store(key, sum)
	return sum, nil
}

// readsDiffA is the files a stored pass's list names that differ from their sums, or are missing. listed is false for a pass without a list.
func readsDiffA(repo, k string) (changed []string, listed bool) {
	list, listed := readJSON(cachePath(k))[readsKeyA]
	if !listed {
		return nil, false
	}
	for _, item := range objs(list) {
		rel := str(item, "path")
		sum, err := digestA(filepath.Join(repo, filepath.FromSlash(rel)))
		if err != nil || sum != str(item, "sha256") { // a file that cannot be read is named as changed: no pass stands on it (26 December 2026)
			changed = append(changed, rel)
		}
	}
	return changed, true
}

// rerunChangedA is the steps a changed file calls for (26 December 2026). A Rust step (it names cargo, rustc or tauri, and is not a test) whose
// list names a file that differs from its sum, or that is missing, runs; so does every earlier step of the plan that is neither a test nor a
// Rust step, because one of them may have made that file, so that what the crate embeds is what the sources say. Gate cannot know which step
// made a file, since a step declares no outputs in the repository: so all of them run. A file no earlier step can have made (a plan whose
// earlier steps are all tests or Rust steps, or an engine built by another route) runs only its Rust step, which embeds the file as it lies.
// Each step it sets to run is returned with its reason, which names the file.
func rerunChangedA(repo string, steps []planStep) []string {
	var reasons []string
	for i := range steps {
		if steps[i].Class == "test" || !namesRustA.MatchString(steps[i].Cmd) {
			continue
		}
		changed, listed := readsDiffA(repo, steps[i].Key)
		if !listed || len(changed) == 0 {
			continue
		}
		why := strings.Join(changed[:min(3, len(changed))], ", ")
		if !steps[i].Run {
			reasons = append(reasons, steps[i].Name+" runs again: "+why+" changed")
		}
		steps[i].Run, steps[i].Hit = true, false
		for j := 0; j < i; j++ {
			if steps[j].Class == "test" || namesRustA.MatchString(steps[j].Cmd) || steps[j].Run {
				continue
			}
			steps[j].Run, steps[j].Hit = true, false
			reasons = append(reasons, steps[j].Name+" runs again: "+why+" changed, and it may have made that file")
		}
	}
	return reasons
}
