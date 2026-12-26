package e2e_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestStoredNamedBuildRejectsLatestReceiptOfAnotherWorkspace(t *testing.T) {
	j := newJourney(t)
	workspace := func(id string) map[string]any {
		return space(id, map[string]any{
			"build": []any{makes(stepCmd("made", id+".txt", id), id+".txt")},
			"tests": []string{stepCmd("wants", id+".txt", id)},
		})
	}
	j.plan(planOf([]map[string]any{
		check("alpha-only", j.note("alpha-check"), "workspace", "alpha"),
		check("beta-only", j.note("beta-check"), "workspace", "beta"),
	}, workspace("alpha"), workspace("beta")))
	j.commit("named admissions")
	dir := j.resultsOf(j.ask(0, "build", "--workspace", "alpha"))
	path := func(stage string) string { return filepath.Join(dir, stage+".json") }
	write := func(stage string, raw []byte) {
		t.Helper()
		if err := os.WriteFile(path(stage), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	digest := func(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }
	args := []string{"stored", "--workspace", "alpha", "--to", "build"}
	original := []byte(readText(t, path("preflight")))
	if unmodified := j.ask(0, args...); unmodified["preflight_digest"] != digest(original) || unmodified["tests_status"] != "pass" {
		t.Fatalf("genuine Alpha evidence was not reusable: %v", unmodified)
	}
	standalone := []string{"stored", "--workspace", "alpha", "--to", "preflight"}
	if own := j.ask(0, standalone...); own["preflight_digest"] != digest(original) || own["class_a"] != "pass" {
		t.Fatalf("Alpha's own latest standalone receipt was not usable: %v", own)
	}
	// Author a genuinely Beta-only admission while preserving cached checks
	// and the legitimate Alpha workspace build and verdict.
	if err := os.Remove(path("preflight")); err != nil {
		t.Fatal(err)
	}
	j.ask(0, "preflight", "--workspace", "beta")
	beta := []byte(readText(t, path("preflight")))
	scope, _ := readResult(t, dir, "preflight")["named"].([]any)
	if !slices.Equal(scope, []any{"beta"}) || digest(beta) == digest(original) {
		t.Fatalf("fixture did not produce a distinct Beta-only admission: %v", scope)
	}
	if code, doc := gateJSON(t, j.envBox, standalone...); code == 0 || doc["class_a"] != "pass" || doc["preflight_digest"] != "" {
		t.Fatalf("Alpha standalone read exposed Beta's receipt or changed independent Class A: %d %v", code, doc)
	}
	if unselected := j.ask(0, "stored", "--to", "preflight"); unselected["preflight_digest"] != digest(beta) || unselected["class_a"] != "pass" {
		t.Fatalf("no-selector view should still verify its authentic Beta scope: %v", unselected)
	}
	// First verify legitimate historical Alpha delivery while Beta is latest.
	if kept := j.ask(0, args...); kept["preflight_digest"] != digest(original) || kept["tests_status"] != "pass" {
		t.Fatalf("independent real Alpha proof was not retained: %v", kept)
	}
	build, tests := readResult(t, dir, "build"), readResult(t, dir, "test")
	build["preflight_digest"], build["preflight_receipt"] = digest(beta), string(beta)
	linked := must(json.Marshal(build))
	tests["build_digest"] = digest(linked)
	write("build", linked)
	write("test", must(json.Marshal(tests)))
	for _, latest := range []struct {
		name string
		raw  []byte
	}{{"matching latest bytes still outside scope", beta}, {"embedded fallback already rejects outside scope", original}} {
		t.Run(latest.name, func(t *testing.T) {
			write("preflight", latest.raw)
			if code, doc := gateJSON(t, j.envBox, args...); code == 0 || doc["class_a"] != "pass" ||
				doc["preflight_digest"] != "" || doc["tests_status"] != "pass" {
				t.Fatalf("Beta-only admission qualified Alpha or changed independent evidence: %d %v", code, doc)
			}
		})
	}
}
