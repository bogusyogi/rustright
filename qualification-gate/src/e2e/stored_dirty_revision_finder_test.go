package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoredCommittedTestPassSurvivesAnUnrelatedDirtyBuild(t *testing.T) {
	j := newJourney(t)
	j.step("a dirty build must not replace a committed test verdict for stored", func(t *testing.T) {
		j.clear()
		j.write("README.md", "committed docs\n")
		ran := filepath.Join(j.tmp, "observed-test-revisions")
		j.plan(planOf(nil, space("app", map[string]any{
			"build": []any{makes(stepCmd("made", "artifact", "fixture"), "artifact")},
			"tests": []string{stepCmd("env", ran, "GATE_COMMIT")},
		})))
		commit := j.commit("committed source")
		committed := j.ask(0, "build", "--workspace", "app")
		if got := strings.TrimSpace(readOr(ran)); got != commit {
			t.Fatalf("committed test did not execute at %s: %q", commit, got)
		}
		j.ask(0, "stored", "--commit", commit, "--workspace", "app", "--to", "build")

		j.write("README.md", "unrelated uncommitted docs\n")
		dirty := j.ask(0, "build", "--workspace", "app")
		if dirty["tree"] == committed["tree"] || dirty["commit"] != dirty["tree"] || j.git("rev-parse", "HEAD") != commit {
			t.Fatalf("fixture did not build a distinct, dirty tree: %v", dirty)
		}
		if got := strings.TrimSpace(readOr(ran)); got != dirty["commit"] {
			t.Fatalf("dirty-cache witness did not replace the warm verdict: observed %q, result %v", got, dirty)
		}
		got := j.ask(0, "stored", "--commit", commit, "--workspace", "app", "--to", "build")
		if got["commit"] != commit || got["tests_status"] != "pass" {
			t.Fatalf("stored returned the wrong revision or verdict: %v", got)
		}
		for _, digest := range []string{"preflight_digest", "build_digest", "test_digest"} {
			if committed[digest] == "" || got[digest] != committed[digest] {
				t.Errorf("stored replaced the committed %s: got %v, want %v", digest, got[digest], committed[digest])
			}
		}

		receipt := filepath.Join(j.resultsOf(committed), "test.json")
		raw := []byte(readText(t, receipt))
		t.Cleanup(func() { _ = os.WriteFile(receipt, raw, 0o644) })
		for _, field := range []string{"key", "commit"} {
			var changed map[string]any
			if err := json.Unmarshal(raw, &changed); err != nil {
				t.Fatal(err)
			}
			if field == "key" {
				row := at(changed, "outcomes", 0).(map[string]any)
				if key, _ := row["key"].(string); key == "" {
					t.Fatal("retained pass has no planner key")
				}
				row["key"] = "unrelated test inputs"
			} else {
				changed["commit"] = dirty["commit"]
			}
			if err := os.WriteFile(receipt, must(json.Marshal(changed)), 0o644); err != nil {
				t.Fatal(err)
			}
			if code, got := gateJSON(t, j.envBox, "stored", "--commit", commit, "--workspace", "app", "--to", "build"); code == 0 {
				t.Errorf("stored certified a Stage 3 record with the wrong %s: %v", field, got)
			}
		}
	})
}
