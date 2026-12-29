package main

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const q1Held = `{"devDependencies":{"@rightkit/qa":"1.0.0"},"scripts":{"qa":"rightkit-qa run"}}`

// q1Lines is the Q1 findings the standard reports for a commit or a tree.
func q1Lines(t *testing.T, r *testRepo, sha string) []string {
	t.Helper()
	broken, err := standardCommit(r.dir, sha)
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(broken, func(line string) bool { return !strings.HasPrefix(line, "Q1 ") })
}

// q1Repo is a repository whose origin/main holds a retired pin and command that the baseline grandfathers.
func q1Repo(t *testing.T) (*testRepo, string) {
	t.Helper()
	r := newRepo(t)
	r.write("package.json", q1Held)
	first := r.commit()
	lines := q1Lines(t, r, first) // no origin/main yet: every claim is refused, and each line names its key
	if len(lines) != 2 {
		t.Fatalf("(d) a claim with no history to verify must fail closed, got %q", lines)
	}
	for _, line := range lines {
		key := regexp.MustCompile(`\[q1 ([0-9a-f]{16})\]$`).FindStringSubmatch(line)[1]
		if !suiteLegacyBaseline[key] {
			suiteLegacyBaseline[key] = true
			t.Cleanup(func() { delete(suiteLegacyBaseline, key) })
		}
	}
	r.git("update-ref", "refs/remotes/origin/main", first)
	if got := q1Lines(t, r, first); len(got) != 0 {
		t.Fatalf("the held bytes must pass: %q", got)
	}
	return r, first
}

func TestQ1ChangedPinOrCommandFails(t *testing.T) {
	r, first := q1Repo(t)
	for name, changed := range map[string]string{
		"version": strings.Replace(q1Held, "1.0.0", "1.0.1", 1),
		"alias":   strings.Replace(q1Held, `"@rightkit/qa":"1.0.0"`, `"qa":"npm:@rightkit/qa@1.0.0"`, 1),
		"command": strings.Replace(q1Held, "rightkit-qa run", "rightkit-qa run --all", 1),
	} {
		r.git("reset", "-q", "--hard", first)
		r.write("package.json", changed)
		if got := q1Lines(t, r, r.commit()); len(got) != 1 {
			t.Errorf("(a) %s change: want one Q1 finding, got %q", name, got)
		}
	}
}

// A parent holding the same finding in other bytes is no removal: the baseline alone judges the bytes.
func TestQ1EarlierBytesAreNoRemoval(t *testing.T) {
	r, first := q1Repo(t)
	r.write("package.json", strings.Replace(q1Held, "1.0.0", "0.9.0", 1))
	r.commit()
	r.write("package.json", q1Held)
	last := r.commit()
	r.git("update-ref", "refs/remotes/origin/main", last)
	if got := q1Lines(t, r, last); len(got) != 0 || last == first {
		t.Fatalf("held bytes after other bytes must pass: %q", got)
	}
}

func TestQ1RemovedFindingCannotComeBack(t *testing.T) {
	r, first := q1Repo(t)
	r.write("package.json", `{}`)
	removed := r.commit()
	if got := q1Lines(t, r, removed); len(got) != 0 {
		t.Fatalf("removing must pass: %q", got)
	}
	r.write("package.json", q1Held)
	tree, err := filesAsked(r.dir, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := q1Lines(t, r, tree); len(got) != 2 {
		t.Fatalf("(b) an uncommitted restore must fail, got %q", got)
	}
	if got := q1Lines(t, r, r.commit()); len(got) != 2 {
		t.Fatalf("(b) restore after removal must fail, got %q", got)
	}
	r.write("other.txt", "unrelated\n")
	if got := q1Lines(t, r, r.commit()); len(got) != 2 {
		t.Fatalf("(c) a later commit must still fail, got %q", got)
	}
	r.git("update-ref", "refs/remotes/origin/main", removed)
	r.git("reset", "-q", "--hard", first)
	if got := q1Lines(t, r, first); len(got) != 2 {
		t.Fatalf("a finding origin/main removed must fail, got %q", got)
	}
}

func TestQ1UnreadableHistoryFailsClosed(t *testing.T) {
	r, first := q1Repo(t)
	r.write("gate.json", "{}") // a trunk the standard cannot read
	r.git("update-ref", "refs/remotes/origin/main", r.commit())
	r.git("reset", "-q", "--hard", first)
	if got := q1Lines(t, r, first); len(got) != 2 {
		t.Fatalf("(d) unreadable history must fail closed, got %q", got)
	}
}

func TestWriteRatchetRecordsTheCounts(t *testing.T) {
	r := stdApp(t)
	for _, name := range []string{"a", "b", "c", "d"} {
		r.write("app/crates/core/tests/"+name+".rs", "#[test]\nfn t() {}\n")
	}
	r.commit()
	if err := writeRatchet(r.dir); err != nil {
		t.Fatal(err)
	}
	if got := readText(filepath.Join(r.dir, ".gate-ratchet.json")); !strings.Contains(got, `"app/crates/core": 4`) || strings.Contains(got, "p9_") {
		t.Fatalf("unexpected ratchet:\n%s", got)
	}
	broken, err := standardCommit(r.dir, r.commit())
	if err != nil || slices.ContainsFunc(broken, func(line string) bool { return strings.HasPrefix(line, "P8 ") }) {
		t.Fatalf("the written ratchet must hold: %v %q", err, broken)
	}
}

func TestTestCompileKeepsStoredProducts(t *testing.T) {
	built := []planStep{{Outputs: []string{"release/right-ctl"}}}
	if got := testsTargetDir("out", built, nil); got != filepath.Join("out", ".tests") {
		t.Fatalf("beside a release product the test compile links apart, got %q", got)
	}
	if got := testsTargetDir("out", []planStep{{Outputs: []string{"app.tgz"}}}, nil); got != "out" {
		t.Fatalf("with no profile product the target stays, got %q", got)
	}
	if got := testsTargetDir("out", built, built); got != "out" {
		t.Fatalf("a test compile with outputs of its own stays, got %q", got)
	}
}
