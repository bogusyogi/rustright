package e2e_test

import (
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
	})
}
