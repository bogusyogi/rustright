// Content-keyed passes; schema changes invalidate only affected evidence.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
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
		// stored does not say that, so checks and tests run once more after the update; builds are kept.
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

// profileDepFilesA is the dep-info files (.d) directly in the workspace's target, under <profile>/ and <triple>/<profile>/ (no deeper). Cargo
// puts one beside each finished program or library, and it names the sources of every path dependency and what build scripts name with
// rerun-if-changed. Layout read from a workspace's target folder on the Mac (Adrian's machine, 26 December 2026): no deps/ folder is used here.
func profileDepFilesA(target string) []string {
	var files []string
	for _, pattern := range []string{"*/*.d", "*/*/*.d"} {
		found, _ := filepath.Glob(filepath.Join(target, pattern))
		files = append(files, found...)
	}
	sort.Strings(files)
	return files
}

// namesRustA is a step that compiles Rust by its command: cargo, rustc, or a Tauri build.
var namesRustA = regexp.MustCompile(`\b(?:cargo|rustc|tauri)\b`)

// listsReadsA is whether a step's stored pass keeps the files its units read: every step of a workspace that is not Go or node, and any step that
// names Rust (26 December 2026). Other steps keep their passes as before, and no list is asked of them.
func listsReadsA(ws *Workspace, cmd string) bool {
	return ws.Kind != "go" && ws.Kind != "node" || namesRustA.MatchString(cmd)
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

// depNamesA is the repository-relative files one dep-info file names that the commit does not hold (memoised, see depMemoA). A file that
// is not there names nothing.
func depNamesA(repo, sha, file string) ([]string, error) {
	info, err := os.Stat(file)
	if err != nil {
		return nil, nil
	}
	key := strings.Join([]string{repo, sha, file, strconv.FormatInt(info.Size(), 10), strconv.FormatInt(info.ModTime().UnixNano(), 10)}, "\x00")
	if known, ok := depMemoA.Load(key); ok {
		return known.([]string), nil
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, nil
	}
	var paths []string
	for _, dep := range depInfoA(string(raw)) {
		if !filepath.IsAbs(dep) {
			continue
		}
		rel, err := filepath.Rel(repo, filepath.Clean(dep))
		if err != nil || rel == "." || rel == ".." || rel == ".git" || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || strings.HasPrefix(rel, ".git"+string(filepath.Separator)) {
			continue
		}
		paths = append(paths, filepath.ToSlash(rel))
	}
	var out []string
	if len(paths) > 0 {
		ids, err := objectIDs(repo, sha, paths)
		if err != nil {
			return nil, err
		}
		for _, pair := range ids {
			if pair[1] == "absent" {
				out = append(out, pair[0])
			}
		}
	}
	depMemoA.Store(key, out)
	return out, nil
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
		got, err := depNamesA(repo, sha, file)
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
	for _, rel := range names {
		if digest := fileDigest(filepath.Join(repo, filepath.FromSlash(rel))); digest != "" {
			reads = append(reads, M{"path": rel, "sha256": digest})
		}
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

// readsDiffA is the files a stored pass's list names that differ from their sums, or are missing. listed is false for a pass without a list.
func readsDiffA(repo, k string) (changed []string, listed bool) {
	list, listed := readJSON(cachePath(k))[readsKeyA]
	if !listed {
		return nil, false
	}
	for _, item := range objs(list) {
		if rel := str(item, "path"); fileDigest(filepath.Join(repo, filepath.FromSlash(rel))) != str(item, "sha256") {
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
