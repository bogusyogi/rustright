package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// L307 applies to the first commit of a new repository, not only to later
// working snapshots made from an existing committed base.
func TestFirstRootCommitKeepsExactDirtyVerdict(t *testing.T) {
	j := newJourney(t)
	j.step("committing the first-ever tested tree keeps the pass", func(t *testing.T) {
		expected := filepath.Join(j.tmp, "approved-unborn-tree")
		observed := filepath.Join(j.tmp, "observed-unborn-revisions")
		j.write("src.txt", "first-ever source")
		j.plan(planOf(nil, map[string]any{
			"id": "app", "dir": ".", "reads": []string{"src.txt"},
			"build": []any{makes(stepCmd("made", "artifact", "fixture"), "artifact")},
			"tests": []string{stepCmd("approved-revision", expected, observed)},
		}))
		if _, err := os.Stat(filepath.Join(j.repo, ".git", "logs", "HEAD")); !os.IsNotExist(err) {
			t.Fatalf("fixture must have no HEAD reflog before the first-ever commit: %v", err)
		}
		dirty := j.ask(0, "preflight", "--workspace", "app")
		tree, _ := dirty["tree"].(string)
		if tree == "" || dirty["commit"] != tree {
			t.Fatalf("first snapshot must name the working tree: %v", dirty)
		}
		if err := os.WriteFile(expected, []byte(tree), 0o600); err != nil {
			t.Fatal(err)
		}
		j.ask(0, "build", "--workspace", "app")
		before := strings.TrimSpace(readOr(observed))
		if !strings.Contains(before, tree) {
			t.Fatalf("no verdict for the tested working tree %s: %q", tree, before)
		}
		first := j.commit("first-ever commit of tested files")
		if first == tree || j.git("rev-parse", first+"^{tree}") != tree || j.git("rev-list", "--parents", "-n", "1", first) != first {
			t.Fatal("fixture did not create a root commit containing exactly the tested files")
		}
		code, got := gateJSON(t, j.envBox, "build", "--workspace", "app", "--json")
		if after := strings.TrimSpace(readOr(observed)); code != 0 || after != before {
			t.Fatalf("exact first committed tree lost its dirty verdict: exit %d, before %q, after %q, reply %v", code, before, after, got)
		}
	})
}
