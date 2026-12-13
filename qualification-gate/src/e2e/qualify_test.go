package e2e_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// From sample-app/qualify.py, ported 11 December 2026. The sample workspaces through the gate: cold, the same
// again, then six edits.
//
// The sample (sample-app, graph.json) has two workspaces that share crates: main (27 crates) and tools (6, on two
// of main's by path). It has a proc macro, a build script that watches a folder, another that reads a file,
// examples (one built a second time with a feature, as RightKit's are: rustright#5), several binaries, and
// CodeRight's Tauri shape (a cdylib whose dev-dependency changes a feature set between the test build and the
// release build, coderight 928dc407).
//
// The first run is cold: checks, lints, docs, test builds, release builds, tests, for both workspaces. The second
// asks for exactly the same and must run nothing. Then six commits follow, each made from the one before. Each
// must make cargo rebuild exactly the crates it affects, in each workspace, and no other. The affected crates are
// the edited one and every crate that uses it, by any kind of dependency, taken from graph.json. A crate rebuilt
// that the edit does not affect fails the test, and so does an affected crate that a step which sees every crate
// did not rebuild. The tests compile nothing. After each edit the same request is asked again and must run
// nothing.
//
// What Cargo reports is checked against the disk: the crates whose files in the target's deps folder were written
// are exactly the affected ones, every program of an unaffected crate keeps the same bytes, the packaged program
// prints what the commit says, and asking again writes nothing.

type set map[string]bool

func setOf(names ...string) set {
	s := set{}
	for _, n := range names {
		s[n] = true
	}
	return s
}

func (s set) list() []string {
	out := make([]string, 0, len(s))
	for n := range s {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func (s set) String() string { return strings.Join(s.list(), ", ") }

func (s set) minus(o set) set {
	out := set{}
	for n := range s {
		if !o[n] {
			out[n] = true
		}
	}
	return out
}

func (s set) and(o set) set {
	out := set{}
	for n := range s {
		if o[n] {
			out[n] = true
		}
	}
	return out
}

func (s set) same(o set) bool { return len(s.minus(o)) == 0 && len(o.minus(s)) == 0 }

// reach is names and everything reachable from them along edges.
func reach(names []string, edges map[string][]string) set {
	seen, todo := set{}, append([]string{}, names...)
	for len(todo) > 0 {
		name := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if !seen[name] {
			seen[name] = true
			todo = append(todo, edges[name]...)
		}
	}
	return seen
}

type sampleGraph struct {
	uses, usedBy, testsOf map[string][]string
	crates                map[string]set // each workspace's crates: its members and every crate they or their tests use
	onEveryCommit         []string       // crates whose build script watches the repository's HEAD
	binaries              map[string]string
}

func readSampleGraph(t *testing.T, sample string) *sampleGraph {
	t.Helper()
	var graph map[string]struct {
		WS            string   `json:"ws"`
		Uses          []string `json:"uses"`
		TestsUse      []string `json:"tests_use"`
		WatchesCommit bool     `json:"watches_commit"`
	}
	raw, err := os.ReadFile(filepath.Join(sample, "graph.json"))
	if err != nil || json.Unmarshal(raw, &graph) != nil {
		t.Fatalf("graph.json: %v", err)
	}
	g := &sampleGraph{uses: map[string][]string{}, usedBy: map[string][]string{}, testsOf: map[string][]string{}, crates: map[string]set{}, binaries: map[string]string{}}
	members := map[string][]string{}
	for name, crate := range graph {
		g.uses[name] = crate.Uses
		for _, dep := range crate.Uses {
			g.usedBy[dep] = append(g.usedBy[dep], name)
		}
		for _, dep := range crate.TestsUse {
			g.testsOf[dep] = append(g.testsOf[dep], name)
		}
		members[crate.WS] = append(append(members[crate.WS], name), crate.TestsUse...)
		if crate.WatchesCommit {
			g.onEveryCommit = append(g.onEveryCommit, name)
		}
	}
	for _, ws := range []string{"main", "tools"} {
		g.crates[ws] = reach(members[ws], g.uses)
	}
	// Each program the sample builds, by the name it has in the release folder ("examples/<name>" for an
	// example), and the crate it belongs to.
	stem := func(path string) string { return strings.TrimSuffix(filepath.Base(path), ".rs") }
	mains, _ := filepath.Glob(filepath.Join(sample, "*", "*", "src", "main.rs"))
	for _, p := range mains {
		name := filepath.Base(filepath.Dir(filepath.Dir(p)))
		g.binaries[name] = name
	}
	bins, _ := filepath.Glob(filepath.Join(sample, "*", "*", "src", "bin", "*.rs"))
	for _, p := range bins {
		g.binaries[stem(p)] = filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(p))))
	}
	examples, _ := filepath.Glob(filepath.Join(sample, "*", "*", "examples", "*.rs"))
	for _, p := range examples {
		g.binaries["examples/"+stem(p)] = filepath.Base(filepath.Dir(filepath.Dir(p)))
	}
	return g
}

// affected is the crate an edit touches, every crate that uses it, and every crate whose tests use one of those
// (its tests rebuild, not what uses it), in each workspace. A new commit also rebuilds the crates that watch
// HEAD, and what uses them.
func (g *sampleGraph) affected(crate string) map[string]set {
	hit := reach(append([]string{crate}, g.onEveryCommit...), g.usedBy)
	for _, name := range hit.list() {
		for _, tester := range g.testsOf[name] {
			hit[tester] = true
		}
	}
	return map[string]set{"main": hit.and(g.crates["main"]), "tools": hit.and(g.crates["tools"])}
}

var (
	// a file the compiler wrote in deps: lib<crate>-<hash>.rlib, <crate>-<hash>[.exe], ...
	depsFile = regexp.MustCompile(`^(?:lib)?([a-z0-9_]+?)-[0-9a-f]{16}(?:\..*)?$`)
	// cargo's verbose line for each package it looks at in a step
	cargoLine = regexp.MustCompile(`^\s+(Fresh|Compiling|Checking|Documenting) (\S+) v\S+`)
)

// rebuiltIn is the crates cargo rebuilt in a step, and those it left alone, from the step's log.
func rebuiltIn(t *testing.T, step map[string]any, crates set) (built, fresh set) {
	t.Helper()
	log, err := os.ReadFile(step["log"].(string))
	if err != nil {
		t.Fatal(err)
	}
	built, fresh = set{}, set{}
	for _, line := range strings.Split(string(log), "\n") {
		if m := cargoLine.FindStringSubmatch(line); m != nil && crates[m[2]] {
			if m[1] == "Fresh" {
				fresh[m[2]] = true
			} else {
				built[m[2]] = true
			}
		}
	}
	return built, fresh.minus(built)
}

type fileSeen struct {
	size  int64
	mtime int64
	sha   string
}

// onDisk is every file in a target's release folder, its deps and its examples: size, time and SHA-256, read from
// the disk, not from anything Cargo or the gate reports. Since Revision 3 what the compiler writes is in the
// machine's build folder (build), read as the target's own was.
func onDisk(target, build string) map[string]fileSeen {
	seen, release := map[string]fileSeen{}, filepath.Join(target, "release")
	for _, folder := range []string{"", "deps", "examples"} {
		entries, _ := os.ReadDir(filepath.Join(release, folder))
		for _, e := range entries {
			info, err := e.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			raw, _ := os.ReadFile(filepath.Join(release, folder, e.Name()))
			sum := sha256.Sum256(raw)
			seen[strings.TrimPrefix(folder+"/"+e.Name(), "/")] = fileSeen{info.Size(), info.ModTime().UnixNano(), hex.EncodeToString(sum[:])}
		}
	}
	// Cargo 1.100 and later keep what the compiler writes under build/<package>/<hash>/out: read as deps was.
	since, _ := filepath.Glob(filepath.Join(release, "build", "*", "*", "out", "*"))
	shared, _ := filepath.Glob(filepath.Join(build, "release", "build", "*", "*", "out", "*"))
	since = append(since, shared...)
	for _, path := range since {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			raw, _ := os.ReadFile(path)
			sum := sha256.Sum256(raw)
			seen["deps/"+filepath.Base(path)] = fileSeen{info.Size(), info.ModTime().UnixNano(), hex.EncodeToString(sum[:])}
		}
	}
	return seen
}

type qualification struct {
	t      *testing.T
	b      *envBox
	g      *sampleGraph
	known  set // the jobs already looked at
	commit string
}

// request is one request for the commit, to the package and the tests.
func (q *qualification) request() (int, map[string]any) {
	return q.b.ciJSON("package", "--commit", q.commit)
}

// newJobs is the jobs a run added to the home.
func (q *qualification) newJobs() (jobs []map[string]any) {
	q.t.Helper()
	found, _ := filepath.Glob(filepath.Join(q.b.home, "jobs", "*", "result.json"))
	sort.Strings(found)
	for _, path := range found {
		if id := filepath.Base(filepath.Dir(path)); !q.known[id] {
			q.known[id] = true
			jobs = append(jobs, readJSONFile(q.t, path))
		}
	}
	return jobs
}

// fail says why, and what the gate still holds: a second request is refused while any of it is there.
func (q *qualification) fail(format string, args ...any) {
	q.t.Helper()
	left := ""
	for _, folder := range []string{"queue", "state/running", "state/testing"} {
		entries, _ := os.ReadDir(filepath.Join(q.b.home, filepath.FromSlash(folder)))
		left += fmt.Sprintf("\nleft in %s: %d", folder, len(entries))
	}
	q.t.Fatalf("FAILED: "+format+"%s", append(args, left)...)
}

// seesEveryCrate is a Class B step that builds every target of every crate (the lint, the test build): it must
// rebuild all that an edit affects. A later step may find some of it already built by these, so it is held only
// to what is affected.
func seesEveryCrate(step map[string]any) bool {
	cmd, _ := step["cmd"].(string)
	return strings.HasPrefix(step["name"].(string), "b:") && (strings.Contains(cmd, "--all-targets") || strings.Contains(cmd, "--no-run"))
}

// checkEdit holds that every step ran, none rebuilt a crate the edit does not affect, each step that builds every
// target rebuilt all that it does, and the tests compiled nothing.
func (q *qualification) checkEdit(what string, expected, crates set, job map[string]any) {
	q.t.Helper()
	ws := job["workspace"]
	for _, s := range job["steps"].([]any) {
		step := s.(map[string]any)
		name := step["name"].(string)
		if log, _ := step["log"].(string); step["status"] != "pass" || log == "" {
			q.fail("%s: %v step %s did not run and pass: %v", what, ws, name, step["status"])
		}
		built, fresh := rebuiltIn(q.t, step, crates)
		q.t.Logf("  %-5v %-8s rebuilt %s", ws, name, built)
		if more := built.minus(expected); len(more) > 0 {
			q.fail("%s: %v step %s rebuilt more than the edit affects: %s", what, ws, name, more)
		}
		if cache, _ := step["cache"].(map[string]any); cache != nil {
			if noted, _ := cache["unexpected"].([]any); len(noted) > 0 {
				q.fail("%s: %v step %s had rebuilds the gate could not account for: %v", what, ws, name, noted)
			}
		}
		if strings.HasPrefix(name, "test:") && len(built) > 0 {
			q.fail("%s: the %v tests compiled %s; they run what was built", what, ws, built)
		}
		if seesEveryCrate(step) {
			if !built.same(expected) {
				q.fail("%s: %v step %s rebuilt %s, not exactly the affected %s", what, ws, name, built, expected)
			}
			if missing := crates.minus(built).minus(fresh); len(missing) > 0 {
				q.fail("%s: %v step %s did not account for every crate: missing %s", what, ws, name, missing)
			}
		}
	}
}

// checkDisk holds what the compiler really wrote: the crates with new or rewritten files in deps must be exactly
// the affected ones, and every program of a crate the edit does not affect must be the same bytes as before.
func (q *qualification) checkDisk(what, ws string, expected set, before, after map[string]fileSeen) {
	q.t.Helper()
	changed, wrote := set{}, set{}
	for rel, seen := range after {
		if before[rel] != seen {
			changed[rel] = true
			if m := depsFile.FindStringSubmatch(strings.TrimPrefix(rel, "deps/")); strings.HasPrefix(rel, "deps/") && m != nil && q.g.crates[ws][m[1]] {
				wrote[m[1]] = true
			}
		}
	}
	if !wrote.same(expected) {
		q.fail("%s: %s: the compiler wrote files for %s, not exactly the affected %s (more: %s, missing: %s)", what, ws, wrote, expected, wrote.minus(expected), expected.minus(wrote))
	}
	for rel := range after {
		name := strings.TrimSuffix(rel, ".exe")
		if owner, isProgram := q.g.binaries[name]; isProgram && changed[rel] && !expected[owner] {
			q.fail("%s: %s: %s changed, but the edit does not affect %s", what, ws, rel, owner)
		}
	}
}

// packaged is what the tools package a run made says its binary prints, from the package's weight.txt, after
// checking that the packaged binary still prints it.
func (q *qualification) packaged(jobs []map[string]any) string {
	q.t.Helper()
	for _, job := range jobs {
		step := map[string]any(nil)
		if job["workspace"] == "tools" {
			step = stepNamed(job, "package:1")
		}
		if step == nil {
			continue
		}
		folder := filepath.Join(q.b.home, "artifacts", step["key"].(string), "package")
		said, err := os.ReadFile(filepath.Join(folder, "weight.txt"))
		binary := filepath.Join(folder, "tools_f"+exeExt)
		if err != nil || !exists(binary) {
			q.fail("the tools package holds no weight.txt or no tools binary: %v", err)
		}
		runs, err := exec.Command(binary).Output()
		if err != nil || strings.TrimSpace(string(runs)) != strings.TrimSpace(string(said)) {
			q.fail("the packaged tools binary prints %q (%v), but the package says %q", runs, err, said)
		}
		return strings.TrimSpace(string(said))
	}
	q.fail("no tools package was made")
	return ""
}

func TestSampleQualifiesColdThenTheSameAgainThenSixEdits(t *testing.T) {
	requireCargo(t)
	if _, err := exec.LookPath("cmake"); err != nil {
		t.Skip("cmake is not installed: the sample's package step is a native tool")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	const at = "qualification-gate/sample-app/"
	sample := filepath.Join(root, "sample-app")
	b := newBox(t)
	copyTree(t, sample, filepath.Join(b.repo, filepath.FromSlash(at)))
	steps, err := os.ReadFile(filepath.Join(sample, "steps.json"))
	if err != nil {
		t.Fatal(err)
	}
	b.write("gate.json", string(steps)) // the sample's steps are its commit's gate.json
	b.env["RUSTDOCFLAGS"] = "-D warnings"
	if code, out, errOut := b.gate("standin", "install"); code != 0 {
		t.Fatalf("gate standin install: %d %s%s", code, out, errOut)
	}
	q := &qualification{t: t, b: b, g: readSampleGraph(t, sample), known: set{}, commit: b.commit("the sample")}

	code, reply := q.request()
	jobs := q.newJobs()
	if code != 0 || len(jobs) == 0 {
		q.fail("the cold run did not pass: %d %v", code, reply["status"])
	}
	targets, disk := map[string]string{}, map[string]map[string]fileSeen{}
	for _, job := range jobs {
		if job["status"] != "pass" {
			q.fail("the cold run left a job that did not pass: %v %v", job["workspace"], job["status"])
		}
		targets[job["workspace"].(string)] = job["target"].(string)
	}
	said := q.packaged(jobs)

	code, reply = q.request()
	if again := q.newJobs(); code != 0 || reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 || len(again) != 0 {
		q.fail("the identical second run did not answer pass with nothing to run: %d %v, %d new job(s)", code, reply["status"], len(again))
	}
	// A stray file in a build folder is not what the gate made, and leaves the request as it was (merged from
	// TestCargoSampleAppFullQualification, 11 December).
	for _, target := range targets {
		_ = os.WriteFile(filepath.Join(target, "stray.tmp"), []byte("stray"), 0o644)
	}
	if code, reply = q.request(); code != 0 || reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 || len(q.newJobs()) != 0 {
		q.fail("a stray file in a build folder made the same request run again: %d %v", code, reply["status"])
	}
	for ws, target := range targets {
		disk[ws] = onDisk(target, filepath.Join(q.b.home, "cargo-build"))
	}

	own := func(value int) string { return fmt.Sprintf("const OWN: u64 = %d;\n", value) }
	for _, edit := range []struct{ what, path, find, put, crate string }{
		{"leaf edit", "crates/l2_c/src/lib.rs", own(7), own(70), "l2_c"},
		{"edit both workspaces share", "crates/l2_b/src/lib.rs", own(6), own(60), "l2_b"},
		{"watched-folder edit", "crates/codegen/data/motto.txt", "build only what changed\n", "build only what changed, nothing else\n", "codegen"},
		{"build-script input edit", "crates/envcfg/flavour.txt", "plain\n", "spiced\n", "envcfg"},
		{"feature change", "crates/app_cli/Cargo.toml", "default = []\n", "default = [\"loud\"]\n", "app_cli"},
		{"edit a crate another uses in its tests", "crates/l1_e/src/lib.rs", own(8), own(80), "l1_e"},
	} {
		text, err := os.ReadFile(filepath.Join(b.repo, filepath.FromSlash(at+edit.path)))
		if err != nil || strings.Count(string(text), edit.find) != 1 {
			q.fail("%s: the text to change is not in %s exactly once (%v)", edit.what, edit.path, err)
		}
		b.write(at+edit.path, strings.Replace(string(text), edit.find, edit.put, 1))
		q.commit = b.commit("sample: " + edit.what)
		code, reply = q.request()
		jobs = q.newJobs()
		if code != 0 || len(jobs) == 0 {
			for _, job := range jobs {
				if job["status"] != "pass" {
					t.Logf("%s: %v failed: %v", edit.what, job["workspace"], job["reason"])
					steps, _ := job["steps"].([]any)
					for _, raw := range steps {
						if step, _ := raw.(map[string]any); step["status"] == "fail" {
							t.Logf("%v: %v: %v", step["name"], step["reason"], step["tail"])
						}
					}
				}
			}
			q.fail("%s: the run did not pass: %d %v", edit.what, code, reply["status"])
		}
		expected := q.g.affected(edit.crate)
		t.Logf("%s (%s); affected: main: %s; tools: %s", edit.what, edit.path, expected["main"], expected["tools"])
		ran := set{}
		for _, job := range jobs {
			if job["status"] != "pass" {
				q.fail("%s: %v did not pass: %v", edit.what, job["workspace"], job["status"])
			}
			ran[job["workspace"].(string)] = true
		}
		for ws, names := range expected {
			if len(names) > 0 && !ran[ws] {
				q.fail("%s: workspace %s uses %s but ran nothing", edit.what, ws, names)
			}
		}
		for _, job := range jobs {
			ws := job["workspace"].(string)
			q.checkEdit(edit.what, expected[ws], q.g.crates[ws], job)
		}
		for ws, target := range targets {
			before := disk[ws]
			disk[ws] = onDisk(target, filepath.Join(q.b.home, "cargo-build"))
			q.checkDisk(edit.what, ws, expected[ws], before, disk[ws])
		}
		// The package is made again for each commit, from that commit's build: what it prints changes exactly
		// when the edit reaches the tools binary.
		before := said
		said = q.packaged(jobs)
		if (said != before) != reach([]string{edit.crate}, q.g.usedBy)["tools_f"] {
			q.fail("%s: the package went from %q to %q", edit.what, before, said)
		}
		code, reply = q.request()
		if again := q.newJobs(); code != 0 || reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 || len(again) != 0 {
			q.fail("%s: the same request again did not answer pass with nothing to run: %d %v", edit.what, code, reply["status"])
		}
		for ws, target := range targets {
			now := onDisk(target, filepath.Join(q.b.home, "cargo-build"))
			for rel, seen := range now {
				if disk[ws][rel] != seen {
					q.fail("%s: the same request again wrote %s in the %s target", edit.what, rel, ws)
				}
			}
			if len(now) != len(disk[ws]) {
				q.fail("%s: the same request again changed which files the %s target holds", edit.what, ws)
			}
		}
	}
}
