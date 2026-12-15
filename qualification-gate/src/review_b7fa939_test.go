package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Gemini's review of b7fa939 (rustright#15, 11 December 2026): three blocking findings, each held here.

// Finding 1. A commit's step list names the ref CI is started on. It is put into a command, so it must be a branch
// name and nothing else; and "ci" has two keys.
func TestTheCIRefIsABranchNameAndCIHasNoOtherKey(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	pinTestFloor(t)
	named := func(ci string) (string, error) {
		r.write(configFile, `{"checks": [`+standardCheck+`, {"id": "a", "cmd": "true"}], "ci": `+ci+`}`)
		_, ref, err := dispatchWorkflow(r.dir, r.commit())
		return ref, err
	}
	for _, good := range []string{"main", "qualification/claude", "release-1.2", "v1_0"} {
		if ref, err := named(`{"workflow": "ci.yml", "ref": "` + good + `"}`); err != nil || ref != good {
			t.Errorf("the branch %q: %q, %v", good, ref, err)
		}
	}
	for _, bad := range []string{`a\"b;whoami`, "--repo=attacker/repo", "-f", "a b", `a\nb`, `a\rb`, "a;b", "a|b", "a&b", "$(id)", "`id`", "a..b", "a'b", ""} {
		if bad == "" {
			continue // no ref at all is "main"
		}
		if ref, err := named(`{"workflow": "ci.yml", "ref": "` + bad + `"}`); err == nil {
			t.Errorf("the ref %q was accepted as %q", bad, ref)
		}
	}
	for _, bad := range []string{`{"workflow": "ci.yml", "bogus": 1}`, `{"workflow": "ci.yml", "ref": "main", "repo": "x/y"}`} {
		if _, err := named(bad); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

// Finding 1. A command that is to run without a shell is never given to one: what is not plain words does not run.
func TestACommandRunWithoutAShellIsNeverGivenToOne(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	dir := t.TempDir()
	marker, log := filepath.Join(dir, "ran"), filepath.Join(dir, "log.txt")
	for _, cmd := range []string{`echo a"b";touch ` + marker, "touch " + marker + " ; true", `echo "unclosed`, `gh workflow run ci.yml --ref a"b`} {
		if words(cmd) != nil {
			t.Fatalf("%q reads as plain words", cmd)
		}
		code, _, _ := runLogged(cmd, true, dir, stepEnv(nil), log, 30, nil)
		if code != 127 || exists(marker) || !strings.Contains(readText(log), "not plain words") {
			t.Fatalf("%q: exit %d, ran a shell: %v\n%s", cmd, code, exists(marker), readText(log))
		}
	}
}

// Finding 2. What a setup step declared it leaves: a file by its content, a folder by the size, time and mode of
// everything in it, with no folder left out for its name and nothing opened.
func TestSetupOutputsAFileByContentAFolderByWhatIsInItAndNothingLeftOut(t *testing.T) {
	dir := t.TempDir()
	put := func(rel, text string, at time.Time) {
		path := filepath.Join(dir, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(path, at, at)
	}
	then := time.Now().Add(-time.Hour).Truncate(time.Second)
	put("one.txt", "aaaa", then)
	put("dist/index.js", "aaaa", then)
	put("dist/deps/lib.js", "aaaa", then) // names Cargo's own folders have: here they are the step's output
	put("dist/tmp/chunk.js", "aaaa", then)
	put("dist/build/x.js", "aaaa", then)
	seen := func() M { return setupOutputs(dir, []string{"one.txt", "dist", "missing"}) }
	first := seen()
	if _, has := first["missing"]; has || first["one.txt"] == nil || first["dist"] == nil {
		t.Fatalf("the evidence: %v", first)
	}
	put("one.txt", "bbbb", then) // the same size and time, other content
	if after := seen(); after["one.txt"] == first["one.txt"] || after["dist"] != first["dist"] {
		t.Fatal("a file with other content at the same size and time is the same evidence")
	}
	put("dist/index.js", "bbbb", then) // same-size replacement inside a declared directory
	if seen()["dist"] == first["dist"] {
		t.Fatal("a changed directory member reused the old setup evidence")
	}
	for _, rel := range []string{"dist/deps/lib.js", "dist/tmp/chunk.js", "dist/build/x.js"} {
		before := seen()["dist"]
		put(rel, "longer than it was", then)
		if seen()["dist"] == before {
			t.Fatalf("%s is in a declared output and a change to it was not seen", rel)
		}
	}
	if err := os.Symlink("index.js", filepath.Join(dir, "dist", "current")); err == nil {
		before := seen()["dist"]
		_ = os.Remove(filepath.Join(dir, "dist", "current"))
		_ = os.Symlink("deps/lib.js", filepath.Join(dir, "dist", "current"))
		if seen()["dist"] == before {
			t.Fatal("a link that points elsewhere is the same evidence")
		}
	}
	if runtime.GOOS != "windows" {
		if err := mkfifo(filepath.Join(dir, "dist", "pipe")); err != nil {
			t.Fatal(err)
		}
		if _, has := seen()["dist"]; has { // and it returned: the pipe was not opened
			t.Fatal("a folder that holds a pipe has evidence")
		}
	}
}
