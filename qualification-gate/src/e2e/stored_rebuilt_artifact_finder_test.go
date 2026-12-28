package e2e_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// A test of one set of build outputs must not be certified against changed
// bytes merely because the producer command and selected commit are unchanged.
func TestRebuiltArtifactCannotInheritVerdictForOtherBytes(t *testing.T) {
	j := newJourney(t)
	j.step("a same-commit rebuild changes the artifact and must rerun its test", func(t *testing.T) {
		j.clear()
		nextOutput := filepath.Join(j.tmp, "producer-next-output")
		put := func(value string) {
			t.Helper()
			if err := os.WriteFile(nextOutput, []byte(value), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		put("approved bytes")
		j.plan(planOf(nil, space("app", map[string]any{
			"build": []any{makes(j.note("built")+" && "+stepCmd("made-from", "artifact", nextOutput), "artifact")},
			"tests": []string{j.note("tested") + " && " + stepCmd("wants", "artifact", "approved bytes")},
		})))
		sha := j.commit("declare the producer and its test")
		first := j.ask(0, "build", "--workspace", "app")
		if first["commit"] != sha || j.noted() != "built,tested" {
			t.Fatalf("cold control did not build and test the chosen commit: %v; %q", first, j.noted())
		}
		warm := j.ask(0, "build", "--workspace", "app")
		if warm["commit"] != sha || j.noted() != "built,tested" {
			t.Fatalf("same bytes must remain eligible for an actual warm hit: %v; %q", warm, j.noted())
		}

		// Model loss of the build-folder marker, not of its independent
		// stored test verdict. The synthetic producer's next result differs,
		// while neither its command nor an object ID in the checkout changes.
		target := filepath.Join(j.home, "builds", stageKey(t, j.envBox), "out", "app")
		if err := os.Remove(filepath.Join(target, ".gate-last-built.json")); err != nil {
			t.Fatal(err)
		}
		put("new rejected bytes")
		code, got := gateJSON(t, j.envBox, "build", "--workspace", "app", "--json")
		if got["commit"] != sha || got["tree"] != first["tree"] ||
			readText(t, filepath.Join(target, "artifact")) != "new rejected bytes" {
			t.Fatalf("the fixture must rebuild different bytes at the identical commit: %d %v", code, got)
		}
		produced := fmt.Sprintf("%x", sha256.Sum256([]byte("new rejected bytes")))
		if actual := at(got, "build", "workspaces", "app", "steps", 0, "sha256", "artifact"); actual != produced {
			t.Fatalf("new receipt must name the rebuilt artifact: got %v, want %s", actual, produced)
		}
		if code != 1 || j.noted() != "built,tested,built,tested" ||
			at(got, "test", "outcomes", 0, "status") != "fail" {
			t.Errorf("the old test did not verify the new bytes: exit %d, steps %q, answer %v", code, j.noted(), got)
		}
	})
}
