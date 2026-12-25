package e2e_test

import "testing"

// Re-running preflight is a normal operation. If it replaces the fixed-name
// receipt after a build, stored must not certify its digest as the build's
// prerequisite. Preserving the admitted evidence or withholding the pass are
// both acceptable.
func TestStoredDoesNotCertifyUnlinkedPreflight(t *testing.T) {
	j := newJourney(t)
	j.step("a standalone preflight refreshes the receipt after a build", func(t *testing.T) {
		j.clear()
		j.write("src/input", "fixture")
		j.plan(planOf([]map[string]any{check("counted", j.note("counted"), "reads", []string{"src"})}, map[string]any{
			"id": "app", "dir": ".", "build": []any{makes(stepCmd("made", "artifact", "fixture"), "artifact")},
			"tests": []string{stepCmd("pass")},
		}))
		built := j.ask(0, "build", "--workspace", "app")
		admitted := readResult(t, j.resultsOf(built), "build")["preflight_digest"]
		if admitted == "" || admitted != built["preflight_digest"] {
			t.Fatalf("the build did not initially link its admitting receipt: %v", built)
		}
		j.ask(0, "preflight", "--workspace", "app")
		code, got := gateJSON(t, j.envBox, "stored", "--workspace", "app", "--to", "build")
		if code == 0 && got["preflight_digest"] != admitted {
			t.Errorf("stored certified preflight digest %v that never admitted this build (admitted %v)", got["preflight_digest"], admitted)
		}
	})
}
