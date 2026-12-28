package e2e_test

import (
	"os"
	"path/filepath"
	"testing"
)

// A stopped receipt write or a missing file is not a passing Stage 3 outcome
// on a current package, even if its step cache and artifacts still exist.
func TestStoredPackageRequiresItsTestReceiptDespiteWarmCache(t *testing.T) {
	j := newJourney(t)
	j.step("a packaged revision loses qualification when its test receipt disappears", func(t *testing.T) {
		j.clear()
		j.plan(planOf(nil, space("app", map[string]any{
			"build":   []any{makes(stepCmd("made", "bin.txt", "built"), "bin.txt")},
			"tests":   []string{j.note("forced test executed")},
			"package": []any{makes(stepCmd("made", "app.zip", "packed"), "app.zip")},
		})))
		j.commit("package with a required test")
		j.ask(0, "build", "--workspace", "app", "--to", "package")
		stored := func() (int, map[string]any) {
			return gateJSON(t, j.envBox, "stored", "--workspace", "app", "--to", "package")
		}
		code, good := stored()
		artifact := at(good, "workspaces", "app", "stored", 1, "sha256", "app.zip")
		if code != 0 || artifact == nil || good["tests_status"] != "pass" || j.noted() != "forced test executed" {
			t.Fatalf("fixture did not produce and qualify a package through a real required test: %d %v", code, good)
		}
		path := filepath.Join(j.resultsOf(good), "test.json")
		receipt, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		code, missing := stored()
		if code == 0 || missing["tests_status"] != "missing" || missing["test_digest"] != "" ||
			at(missing, "workspaces", "app", "stored", 1, "sha256", "app.zip") != artifact || j.noted() != "forced test executed" {
			t.Errorf("artifact diagnostics should survive but never certify a package after test receipt loss: %d %v", code, missing)
		}
		if err := os.WriteFile(path, receipt, 0o644); err != nil {
			t.Fatal(err)
		}
		if code, restored := stored(); code != 0 || restored["tests_status"] != "pass" || restored["test_digest"] != good["test_digest"] {
			t.Errorf("restoring exact receipt bytes must restore qualification: %d %v", code, restored)
		}
	})
}
