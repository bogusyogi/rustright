package e2e_test

import (
	"os"
	"path/filepath"
	"testing"
)

// A result path that exists but cannot be read is not the legacy case in
// which no aggregate test record ever existed. Individual cache rows cannot
// attest that this commit's existing result file is structurally valid.
func TestStoredRefusesUnreadableExistingTestReceipt(t *testing.T) {
	j := newJourney(t)
	j.write("src.txt", "fixture input\n")
	j.step("a directory in place of test.json is not a legacy cache-only pass", func(t *testing.T) {
		j.plan(planOf(nil, space("app", map[string]any{
			"build": []any{makes(stepCmd("made", "artifact", "fixture"), "artifact")},
			"tests": []string{stepCmd("pass")},
		})))
		j.commit("passing build and one test")
		built := j.ask(0, "build", "--workspace", "app")
		args := []string{"stored", "--to", "build", "--workspace", "app"}
		j.ask(0, args...)
		path := filepath.Join(j.resultsOf(built), "test.json")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if code, got := gateJSON(t, j.envBox, args...); code == 0 || got["tests_status"] == "pass" {
			t.Errorf("an unreadable existing test receipt was accepted: exit %d, reply %v", code, got)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		j.ask(0, args...)
	})
}
