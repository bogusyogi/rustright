package e2e_test

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"testing"
)

// Re-running preflight is a normal operation. If it replaces the fixed-name
// receipt after a build, stored must not certify its digest as the build's
// prerequisite. Preserving the admitted evidence or withholding the pass are
// both acceptable.
func TestStoredDoesNotCertifyUnlinkedPreflight(t *testing.T) {
	j := newJourney(t)
	j.step("a standalone preflight refreshes the receipt after a build", func(t *testing.T) {
		j.clear()
		j.write("src/input", "fixture")
		j.write("other/input", "second workspace")
		j.plan(planOf([]map[string]any{check("counted", j.note("counted"), "reads", []string{"src"})}, map[string]any{
			"id": "app", "dir": "src", "build": []any{makes(stepCmd("made", "artifact", "fixture"), "artifact")},
			"tests": []string{stepCmd("pass")},
		}, map[string]any{
			"id": "other", "dir": "other", "build": []any{makes(stepCmd("made", "other-artifact", "fixture"), "other-artifact")},
			"tests": []string{stepCmd("pass")},
		}))
		built := j.ask(0, "build", "--workspace", "app")
		dir := j.resultsOf(built)
		digest := func() string {
			return fmt.Sprintf("%x", sha256.Sum256([]byte(readText(t, filepath.Join(dir, "preflight.json")))))
		}
		admitted := readResult(t, dir, "build")["preflight_digest"]
		if admitted == "" || admitted != built["preflight_digest"] || admitted != digest() {
			t.Fatalf("the build did not initially link its admitting receipt: %v", built)
		}
		args := []string{"stored", "--workspace", "app", "--to", "build"}
		original := j.ask(0, args...)
		if original["preflight_digest"] != admitted || original["build_digest"] == "" {
			t.Fatalf("stored did not answer from the original chain: %v", original)
		}

		// Add a named workspace to force a different receipt over the same
		// tree, without sleeps, artificial edits or cache-dependent timings.
		j.ask(0, "preflight", "--workspace", "app", "--workspace", "other")
		if refreshed := digest(); refreshed == admitted {
			t.Fatal("standalone preflight did not replace the admitted receipt")
		}
		code, got := gateJSON(t, j.envBox, args...)
		if got["class_a"] != "pass" || got["build_status"] != "pass" || got["tests_status"] != "pass" ||
			got["build_digest"] != original["build_digest"] || got["test_digest"] != original["test_digest"] {
			t.Fatalf("unrelated qualification failure or changed build/test records: exit=%d answer=%v", code, got)
		}
		if code == 0 && got["preflight_digest"] != admitted {
			t.Errorf("stored certified preflight digest %v that never admitted this build (admitted %v)", got["preflight_digest"], admitted)
		} else if code != 0 && (code != 1 || got["status"] != "not-stored" || got["preflight_digest"] != "") {
			t.Errorf("stored neither preserved the admitted chain nor explicitly withheld the mismatched receipt: exit=%d answer=%v", code, got)
		}
	})
}
