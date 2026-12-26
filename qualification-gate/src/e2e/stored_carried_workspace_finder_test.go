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

// Keeping rows from independent same-commit builds is supported. Each kept
// workspace must still identify the preflight that actually admitted its run.
func TestStoredCarriedWorkspaceRetainsItsOwnAdmittingPreflight(t *testing.T) {
	j := newJourney(t)
	j.step("independent named builds keep their own admission receipt", func(t *testing.T) {
		j.clear()
		ws := func(id string) map[string]any {
			return space(id, map[string]any{
				"build": []any{makes(stepCmd("made", id+".txt", id), id+".txt")},
				"tests": []string{stepCmd("wants", id+".txt", id)},
			})
		}
		j.plan(planOf([]map[string]any{
			check("alpha-only", j.note("alpha-check"), "workspace", "alpha", "reads", []string{"src.txt"}),
			check("beta-only", j.note("beta-check"), "workspace", "beta", "reads", []string{"src.txt"}),
		}, ws("alpha"), ws("beta")))
		sha := j.commit("independently checked workspaces")
		hasCheck := func(receipt map[string]any, id string) bool {
			rows, _ := receipt["checks"].([]any)
			return slices.ContainsFunc(rows, func(row any) bool { return at(row, "id") == id && at(row, "status") == "pass" })
		}
		one := j.ask(0, "build", "--workspace", "alpha")
		preAlpha := readResult(t, j.resultsOf(one), "preflight")
		if one["commit"] != sha || one["preflight_digest"] == "" ||
			!hasCheck(preAlpha, "alpha-only") || hasCheck(preAlpha, "beta-only") {
			t.Fatalf("alpha must actually be independently admitted: %v, %v", one, preAlpha)
		}
		if stored := j.ask(0, "stored", "--workspace", "alpha"); stored["preflight_digest"] != one["preflight_digest"] {
			t.Fatalf("initial alpha stored receipt: %v", stored)
		}

		two := j.ask(0, "build", "--workspace", "beta")
		preBeta := readResult(t, j.resultsOf(two), "preflight")
		// Gate may keep already-passing alpha checks in the later preflight.
		// It still could not have admitted the build that completed before it.
		if two["commit"] != sha || two["tree"] != one["tree"] || two["preflight_digest"] == "" ||
			two["preflight_digest"] == one["preflight_digest"] || !hasCheck(preBeta, "beta-only") {
			t.Fatalf("beta must have a different admission receipt at the same commit and tree: %v, %v", two, preBeta)
		}
		if stored := j.ask(0, "stored", "--workspace", "beta"); stored["preflight_digest"] != two["preflight_digest"] {
			t.Fatalf("beta must identify its actual admission receipt: %v", stored)
		}
		if stored := j.ask(0, "stored", "--workspace", "alpha"); stored["preflight_digest"] != one["preflight_digest"] ||
			stored["tests_status"] != "pass" {
			t.Errorf("carried alpha belongs to its original admission, not beta's: got %v, want digest %v", stored, one["preflight_digest"])
		}

		// Simulate loss of Alpha's embedded admission only. The new linked
		// build/test pair still names exactly the same artifact and test rows.
		pairDir := j.resultsOf(two)
		buildPath, testPath := filepath.Join(pairDir, "build.json"), filepath.Join(pairDir, "test.json")
		priorBuild, priorTest := readText(t, buildPath), readText(t, testPath)
		pair := readResult(t, pairDir, "build")
		proofs, ok := pair["preflight_receipts"].(map[string]any)
		alphaDigest, _ := one["preflight_digest"].(string)
		if !ok || proofs[alphaDigest] == nil {
			t.Fatalf("the fixture must carry Alpha's independently admitted bytes: %v", pair)
		}
		delete(proofs, alphaDigest)
		changedBuild := must(json.Marshal(pair))
		linked := readResult(t, pairDir, "test")
		linked["build_digest"] = fmt.Sprintf("%x", sha256.Sum256(changedBuild))
		write := func(path string, raw []byte) {
			t.Helper()
			if err := os.WriteFile(path, raw, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		write(buildPath, changedBuild)
		write(testPath, must(json.Marshal(linked)))
		if code, got := gateJSON(t, j.envBox, "stored", "--workspace", "alpha", "--to", "build"); code == 0 || got["preflight_digest"] != "" {
			t.Fatalf("the damaged Alpha admission is not valid before carry: %d %v", code, got)
		}
		projected := j.ask(0, "build", "--workspace", "beta")
		if alpha := at(projected, "build", "workspaces", "alpha"); alpha != nil {
			t.Errorf("fresh Beta evidence adopted Alpha without its admitting preflight: %v", alpha)
		}
		if latest := j.ask(0, "stored", "--workspace", "beta", "--to", "build"); latest["tests_status"] != "pass" {
			t.Errorf("independent Beta evidence should still qualify: %v", latest)
		}
		write(buildPath, []byte(priorBuild))
		write(testPath, []byte(priorTest))

		// Do not parse a neighboring schema as v1 or promote its rows just
		// by rewriting the current pair. Everything except the schema still
		// binds the old producer, tree, verdict key and build receipt.
		dir := j.resultsOf(two)
		donor := readResult(t, dir, "test")
		if donor["schema"] != "rustright.test/1" {
			t.Fatalf("the baseline needs a genuine v1 donor: %v", donor)
		}
		donor["schema"] = "rustright.test/2"
		if err := os.WriteFile(filepath.Join(dir, "test.json"), must(json.Marshal(donor)), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, got := gateJSON(t, j.envBox, "stored", "--workspace", "alpha", "--to", "build"); code == 0 ||
			got["tests_status"] != "missing" || got["test_digest"] == "" {
			t.Errorf("unrecognized Stage 3 schema must not certify a cached test: %d %v", code, got)
		}
		rebuilt := j.ask(0, "build", "--workspace", "beta")
		fresh := readResult(t, j.resultsOf(rebuilt), "test")
		if alpha := at(rebuilt, "build", "workspaces", "alpha"); alpha != nil || fresh["schema"] != "rustright.test/1" ||
			at(fresh, "counts", "total") != float64(1) || at(fresh, "outcomes", 0, "workspace") != "beta" {
			t.Errorf("a fresh beta receipt adopted unidentified-schema alpha rows: build=%v, tests=%v", rebuilt, fresh)
		}
		if got := j.ask(0, "stored", "--workspace", "beta", "--to", "build"); got["tests_status"] != "pass" {
			t.Errorf("the new genuine beta receipt should still qualify: %v", got)
		}

	})
}
