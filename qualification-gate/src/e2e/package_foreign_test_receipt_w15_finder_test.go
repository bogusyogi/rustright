package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// A complete package does not excuse an existing Stage 3 receipt that
// contradicts the selected commit, even when each individual test key passed.
func TestStoredPackageRejectsForeignSameTreeTestReceipt(t *testing.T) {
	j := newJourney(t)
	j.plan(planOf(nil, space("app", map[string]any{
		"build":   []any{makes(stepCmd("made", "bin", "built"), "bin")},
		"tests":   []string{j.note("tested")},
		"package": []any{makes(j.note("packed")+" && "+stepCmd("made", "archive", "packed"), "archive")},
	})))
	foreign := j.commit("previous revision")
	j.git("commit", "--allow-empty", "-m", "selected revision with identical tree")
	selected := j.git("rev-parse", "HEAD")
	if foreign == selected || j.git("rev-parse", foreign+"^{tree}") != j.git("rev-parse", selected+"^{tree}") {
		t.Fatal("fixture must use distinct real commits of one tree")
	}
	build := []string{"build", "--workspace", "app", "--to", "package"}
	j.ask(0, build...)
	built := j.ask(0, build...) // a genuine warm pass, not hand-seeded keys
	archive := filepath.Join(j.home, "builds", stageKey(t, j.envBox), "out", "app", "archive")
	before := fileSHA(t, archive)
	if len(before) != 64 || readText(t, archive) != "packed" {
		t.Fatal("no actual package outputs")
	}
	args := []string{"stored", "--workspace", "app", "--to", "package"}
	if code, doc := gateJSON(t, j.envBox, args...); code != 0 || doc["tests_status"] != "pass" || j.noted() != "tested,packed" {
		t.Fatalf("control package did not qualify with its exact test receipt: %d %v, ran %q", code, doc, j.noted())
	}
	path := filepath.Join(j.resultsOf(built), "test.json")
	receipt := readResult(t, filepath.Dir(path), "test")
	if receipt["commit"] != selected {
		t.Fatalf("did not obtain an original receipt for selected commit: %v", receipt)
	}
	receipt["commit"] = foreign // same tree, same test key, same linked build bytes; only the exact revision contradicts this package
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, doc := gateJSON(t, j.envBox, args...); code == 0 || doc["tests_status"] == "pass" || j.noted() != "tested,packed" || fileSHA(t, archive) != before {
		t.Errorf("foreign same-tree receipt qualified a package or re-executed a test: %d %v, ran %q", code, doc, j.noted())
	}
}
