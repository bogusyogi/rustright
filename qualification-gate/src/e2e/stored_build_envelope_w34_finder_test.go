package e2e_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Change only the Stage 2 version marker and update its dependent digest.
// Current checks, produced artifacts and Stage 3 verdict rows stay genuine.
func TestStoredPackageRejectsUnknownAdmittingBuildSchema(t *testing.T) {
	j := newJourney(t)
	j.plan(planOf([]map[string]any{check("counted", j.note("checked"))}, space("app", map[string]any{
		"build":   []any{makes(stepCmd("made", "bin", "built"), "bin")},
		"tests":   []string{j.note("tested")},
		"package": []any{makes(stepCmd("made", "archive", "packed"), "archive")},
	})))
	j.commit("selected fixture")
	dir := j.resultsOf(j.ask(0, "build", "--workspace", "app", "--to", "package"))
	archive := filepath.Join(j.home, "builds", stageKey(t, j.envBox), "out", "app", "archive")
	before, notes := fileSHA(t, archive), j.noted()
	if len(before) != 64 || readText(t, archive) != "packed" {
		t.Fatal("package must create a real archive")
	}
	args := []string{"stored", "--workspace", "app", "--to", "package"}
	healthy := func(t *testing.T) {
		t.Helper()
		if code, doc := gateJSON(t, j.envBox, args...); code != 0 || doc["class_a"] != "pass" ||
			doc["build_status"] != "pass" || doc["tests_status"] != "pass" ||
			j.noted() != notes || fileSHA(t, archive) != before {
			t.Fatalf("genuine package is not reusable: %d %v", code, doc)
		}
	}
	healthy(t)
	path := func(stage string) string { return filepath.Join(dir, stage+".json") }
	originalBuild, originalTests := readText(t, path("build")), readText(t, path("test"))
	build, tests := readResult(t, dir, "build"), readResult(t, dir, "test")
	digest := func(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }
	if build["schema"] != "rustright.build/1" || tests["build_digest"] != digest([]byte(originalBuild)) {
		t.Fatalf("fixture did not start from a genuine production chain: %v %v", build, tests)
	}
	write := func(stage string, raw []byte) {
		t.Helper()
		if err := os.WriteFile(path(stage), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	marshal := func(doc map[string]any) []byte {
		t.Helper()
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	for _, schema := range []string{"rustright.build/0", ""} {
		t.Run(fmt.Sprintf("schema=%q", schema), func(t *testing.T) {
			if schema == "" {
				delete(build, "schema")
			} else {
				build["schema"] = schema
			}
			changed := marshal(build)
			tests["build_digest"] = digest(changed)
			write("build", changed)
			write("test", marshal(tests))
			if code, doc := gateJSON(t, j.envBox, args...); code == 0 || doc["class_a"] != "pass" ||
				doc["build_status"] == "pass" || j.noted() != notes || fileSHA(t, archive) != before {
				t.Fatalf("unsupported Stage 2 qualified or changed independent evidence: %d %v", code, doc)
			}
		})
	}
	// A genuinely absent compile receipt can still use its legacy step-cache
	// path; it must not manufacture a Stage 2 status or permit packaging.
	for _, stage := range []string{"build", "test"} {
		if err := os.Remove(path(stage)); err != nil {
			t.Fatal(err)
		}
	}
	if code, doc := gateJSON(t, j.envBox, "stored", "--workspace", "app", "--to", "compile"); code != 0 ||
		doc["class_a"] != "pass" || doc["build_status"] != "missing" || doc["tests_status"] != "pass" || j.noted() != notes {
		t.Fatalf("genuinely absent receipt should retain legacy compile-cache behavior: %d %v", code, doc)
	}
	write("build", []byte(originalBuild))
	write("test", []byte(originalTests))
	healthy(t)
}
