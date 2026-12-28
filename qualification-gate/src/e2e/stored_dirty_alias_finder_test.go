package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// L307 lets a tested dirty tree keep its pass when those files are first
// committed. A later real commit must not inherit that alias (narrowed L126).
func TestDirtyTestVerdictOnlyAliasesTheFirstCommit(t *testing.T) {
	j := newJourney(t)
	j.step("a later commit of a tested dirty tree needs its own verdict", func(t *testing.T) {
		j.clear()
		expected := filepath.Join(j.tmp, "approved-dirty-tree")
		observed := filepath.Join(j.tmp, "observed-revisions")
		j.plan(planOf(nil, map[string]any{
			"id": "app", "dir": ".", "reads": []string{"src.txt"},
			"build": []any{makes(stepCmd("made", "artifact", "fixture"), "artifact")},
			"tests": []string{stepCmd("approved-revision", expected, observed)},
		}))
		base := j.commit("configured revision")
		j.write("src.txt", "changed and still uncommitted")
		dirty := j.ask(0, "preflight", "--workspace", "app")
		tree, _ := dirty["tree"].(string)
		if tree == "" || dirty["commit"] != tree || dirty["commit"] == base {
			t.Fatalf("fixture needs a real dirty snapshot identified by its tree: %v", dirty)
		}
		if err := os.WriteFile(expected, []byte(tree), 0o600); err != nil {
			t.Fatal(err)
		}
		events := func() string { return strings.TrimSpace(readOr(observed)) }
		j.ask(0, "build", "--workspace", "app")
		before := events()
		if !strings.Contains(before, tree) {
			t.Fatalf("fixture did not evaluate the dirty tree %s: %q", tree, before)
		}
		first := j.commit("first commit of tested files")
		if first == tree || j.git("rev-parse", first+"^{tree}") != tree {
			t.Fatal("fixture did not commit exactly the tested files")
		}
		code, stored := gateJSON(t, j.envBox, "stored", "--workspace", "app", "--to", "build")
		if code != 0 || stored["tests_status"] != "pass" || stored["commit"] != first || events() != before {
			t.Fatalf("L307: stored should recognize the first true commit of tested dirty files before rebuilding: %d %v", code, stored)
		}
		foreign := j.git("commit-tree", tree, "-p", first, "-m", "same files outside the first matching reflog entry")
		if foreign == first || j.git("rev-parse", foreign+"^{tree}") != tree {
			t.Fatal("fixture did not create a distinct same-tree revision")
		}
		if code, result := gateJSON(t, j.envBox, "stored", "--workspace", "app", "--to", "build", "--commit", foreign); code == 0 || result["tests_status"] != "missing" || result["test_digest"] == "" || events() != before {
			t.Errorf("L307: the same genuine dirty pair must not attest another revision: %d %v", code, result)
		}
		j.ask(0, "build", "--workspace", "app")
		if got := events(); got != before {
			t.Fatalf("the exact first committed tree lost its existing verdict: %q, originally %q", got, before)
		}
		j.git("commit", "--allow-empty", "-qm", "new revision of same files")
		second := j.git("rev-parse", "HEAD")
		if second == first || j.git("rev-parse", second+"^{tree}") != tree {
			t.Fatal("fixture did not create a new revision with the same tree")
		}
		code, got := gateJSON(t, j.envBox, "build", "--workspace", "app", "--json")
		if code != 1 || !strings.Contains(events(), second) {
			t.Fatalf("later revision must execute the test and fail: exit %d, reply %v, observed %q", code, got, events())
		}
	})
}

// L307 retains a verified artifact when an explicitly build-only dirty
// workspace is committed. No test pass or package proof comes with that artifact.
func TestDirtyBuildOnlyStoresWithoutPretendingTestsPassed(t *testing.T) {
	j := newJourney(t)
	j.step("build-only dirty artifacts are kept but are not package or test proof", func(t *testing.T) {
		j.clear()
		j.plan(planOf(nil, space("app", map[string]any{
			"build": []any{makes(stepCmd("made", "artifact", "fixture"), "artifact")},
		})))
		j.commit("build-only workspace")
		j.write("src.txt", "uncommitted build-only input")
		dirty := j.ask(0, "build", "--workspace", "app")
		if dirty["tree"] == "" || dirty["commit"] != dirty["tree"] || at(dirty, "test", "counts", "total") != float64(0) {
			t.Fatalf("need a genuine dirty build-only receipt: %v", dirty)
		}
		first := j.commit("commit the built files")
		if first == dirty["tree"] || j.git("rev-parse", first+"^{tree}") != dirty["tree"] {
			t.Fatal("fixture did not commit exactly the built files")
		}
		ask := func(to string) (int, map[string]any) {
			return gateJSON(t, j.envBox, "stored", "--workspace", "app", "--to", to)
		}
		if code, got := ask("build"); code != 0 || got["build_status"] != "pass" || got["tests_status"] != "not-required" ||
			got["test_digest"] != dirty["test_digest"] || at(got, "workspaces", "app", "stored", 0, "sha256", "artifact") == nil {
			t.Errorf("verified artifact should be usable with no Stage 3 pass: %d %v", code, got)
		}
		if code, got := ask("package"); code == 0 || got["tests_status"] != "missing" {
			t.Errorf("a dirty build-only pair is not an exact package receipt: %d %v", code, got)
		}
	})
}
