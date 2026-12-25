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
