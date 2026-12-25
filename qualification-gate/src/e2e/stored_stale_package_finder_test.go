package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// A legitimate rebuild at the same commit does not establish that an archive
// made before the rebuild actually contains the now-tested artifact.
func TestRebuiltArtifactCannotReusePackageOfOtherBytes(t *testing.T) {
	j := newJourney(t)
	j.step("changed producer bytes make the previous package stale", func(t *testing.T) {
		j.clear()
		target := filepath.Join(j.home, "builds", stageKey(t, j.envBox), "out", "app")
		nextOutput := filepath.Join(j.tmp, "package-producer-next-output")
		put := func(value string) {
			t.Helper()
			if err := os.WriteFile(nextOutput, []byte(value), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		put("first payload")
		j.plan(planOf(nil, space("app", map[string]any{
			"build":   []any{makes(j.note("built")+" && "+stepCmd("made-from", "artifact", nextOutput), "artifact")},
			"tests":   []string{j.note("tested")},
			"package": []any{makes(j.note("packed")+" && "+stepCmd("made-from", "archive", filepath.Join(target, "artifact")), "archive")},
		})))
		sha := j.commit("declare one producer, test and package")
		args := []string{"build", "--workspace", "app", "--to", "package"}
		first := j.ask(0, args...)
		if first["commit"] != sha || j.noted() != "built,tested,packed" ||
			readText(t, filepath.Join(target, "archive")) != "first payload" {
			t.Fatalf("cold control did not pack the first payload: %v; %q", first, j.noted())
		}
		if warm := j.ask(0, args...); warm["commit"] != sha || j.noted() != "built,tested,packed" {
			t.Fatalf("unchanged work must remain cacheable: %v; %q", warm, j.noted())
		}

		// Discard just the producer's retained marker, as for a rebuild, but
		// keep the package record, archive and its marker. The same producer
		// command can now make different bytes without a Git identity change.
		marker := filepath.Join(target, ".gate-last-built.json")
		refs := readResult(t, target, ".gate-last-built")
		if refs["build:1"] == nil || refs["package:1"] == nil {
			t.Fatalf("fixture did not retain both target passes: %v", refs)
		}
		delete(refs, "build:1")
		raw, err := json.Marshal(refs)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(marker, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		put("replacement payload")
		next := j.ask(0, args...)
		if next["commit"] != sha || next["tree"] != first["tree"] ||
			readText(t, filepath.Join(target, "artifact")) != "replacement payload" {
			t.Fatalf("fixture did not rebuild the same commit: %v", next)
		}
		if j.noted() != "built,tested,packed,built,tested,packed" ||
			readText(t, filepath.Join(target, "archive")) != "replacement payload" {
			t.Errorf("old archive is not a package of the rebuilt and tested bytes: %q, %v", j.noted(), next)
		}
	})
}
