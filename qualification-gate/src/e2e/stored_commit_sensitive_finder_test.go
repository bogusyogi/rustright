package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceTestPassCannotCrossCommitWhenTheTestReadsSelectedRevision(t *testing.T) {
	j := newJourney(t)
	j.step("a new commit with the same tree must not get the old commit's test pass", func(t *testing.T) {
		j.clear()
		expected := filepath.Join(j.tmp, "approved-revision")
		observed := filepath.Join(j.tmp, "observed-revisions")
		j.plan(planOf(nil, map[string]any{
			"id": "app", "dir": ".", "reads": []string{"src.txt"},
			"build": []any{makes(stepCmd("made", "artifact", "fixture"), "artifact")},
			"tests": []string{stepCmd("approved-revision", expected, observed)},
		}))
		first := j.commit("approved revision")
		if err := os.WriteFile(expected, []byte(first), 0o600); err != nil {
			t.Fatal(err)
		}
		events := func() string { return strings.TrimSpace(readOr(observed)) }
		j.ask(0, "build", "--workspace", "app")
		before := events()
		if !strings.Contains(before, first) {
			t.Fatalf("fixture did not evaluate the original commit %s: %q", first, before)
		}
		j.ask(0, "build", "--workspace", "app")
		if got := events(); got != before {
			t.Fatalf("unchanged same-commit rerun must reuse the verified verdict; got %q, before %q", got, before)
		}

		stored := func() (int, map[string]any) {
			return gateJSON(t, j.envBox, "stored", "--workspace", "app", "--to", "build")
		}
		if code, got := stored(); code != 0 || got["tests_status"] != "pass" {
			t.Fatalf("authored receipt should report pass before changing revisions: exit %d, result %v", code, got)
		}
		j.git("commit", "--allow-empty", "-qm", "same files, different commit")
		second := j.git("rev-parse", "HEAD")
		if first == second || j.git("rev-parse", first+"^{tree}") != j.git("rev-parse", second+"^{tree}") {
			t.Fatal("fixture did not make two distinct commits of the identical tree")
		}
		if code, got := stored(); code == 0 || got["tests_status"] != "missing" || got["test_digest"] == "" {
			t.Errorf("old pair exists but must not attest current tests before any rerun: exit %d, result %v", code, got)
		}
		if got := events(); got != before {
			t.Fatalf("stored should not run the test: got %q, before %q", got, before)
		}
		code, got := gateJSON(t, j.envBox, "build", "--workspace", "app", "--json")
		if code != 1 || !strings.Contains(events(), second) {
			t.Fatalf("new commit should run and fail the actual test, not inherit the old verdict: exit %d, result %v, observed %q", code, got, events())
		}
		storedCode, result := stored()
		if storedCode == 0 || fmt.Sprint(result["tests_status"]) == "pass" {
			t.Fatalf("stored certified the test after its selected-revision check failed: exit %d, result %v", storedCode, result)
		}
	})
}
