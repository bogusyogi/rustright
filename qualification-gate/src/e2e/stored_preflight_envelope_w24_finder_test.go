package e2e_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Digests prove which bytes were read, not that a matching envelope was
// recognized. Keep the real Class A, artifact and Stage 3 evidence verified.
func TestStoredPackageRejectsUnknownAdmittingPreflightSchema(t *testing.T) {
	j := newJourney(t)
	j.plan(planOf([]map[string]any{check("counted", j.note("checked"))}, space("app", map[string]any{
		"build":   []any{makes(stepCmd("made", "bin", "built"), "bin")},
		"tests":   []string{j.note("tested")},
		"package": []any{makes(j.note("packed")+" && "+stepCmd("made", "archive", "packed"), "archive")},
	})))
	j.commit("selected fixture")
	built := j.ask(0, "build", "--workspace", "app", "--to", "package")
	dir := j.resultsOf(built)
	args := []string{"stored", "--workspace", "app", "--to", "package"}
	path := func(stage string) string { return filepath.Join(dir, stage+".json") }
	archive := filepath.Join(j.home, "builds", stageKey(t, j.envBox), "out", "app", "archive")
	before := fileSHA(t, archive)
	if len(before) != 64 || readText(t, archive) != "packed" {
		t.Fatal("package must create a real archive")
	}
	read := func(stage string) []byte { return []byte(readText(t, path(stage))) }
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
	digest := func(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }

	goodPreflight, goodBuild, goodTests := read("preflight"), read("build"), read("test")
	notes := j.noted()
	healthy := func() {
		t.Helper()
		if code, doc := gateJSON(t, j.envBox, args...); code != 0 || doc["class_a"] != "pass" ||
			doc["tests_status"] != "pass" || doc["preflight_digest"] != digest(goodPreflight) ||
			j.noted() != notes || fileSHA(t, archive) != before {
			t.Fatalf("genuine exact package stopped qualifying: exit=%d answer=%v", code, doc)
		}
	}
	healthy()

	preflight, build, tests := readResult(t, dir, "preflight"), readResult(t, dir, "build"), readResult(t, dir, "test")
	if preflight["schema"] != "rustright.preflight/1" || build["preflight_digest"] != digest(goodPreflight) || tests["build_digest"] != digest(goodBuild) {
		t.Fatalf("fixture did not start from production receipt chain: %v %v %v", preflight, build, tests)
	}
	preflight["schema"] = "rustright.preflight/0"
	badPreflight := marshal(preflight)
	build["preflight_receipt"], build["preflight_digest"] = string(badPreflight), digest(badPreflight)
	badBuild := marshal(build)
	tests["build_digest"] = digest(badBuild)
	write("build", badBuild)
	write("test", marshal(tests))

	for _, latest := range []struct {
		name string
		raw  []byte
	}{
		{"matching latest unknown schema", badPreflight},
		{"valid latest but matching embedded unknown schema", goodPreflight},
	} {
		t.Run(latest.name, func(t *testing.T) {
			write("preflight", latest.raw)
			code, doc := gateJSON(t, j.envBox, args...)
			if code != 1 || doc["preflight_digest"] != "" || doc["class_a"] != "pass" ||
				doc["build_status"] != "pass" || doc["tests_status"] != "pass" ||
				j.noted() != notes || fileSHA(t, archive) != before {
				t.Errorf("unrecognized envelope qualified or disturbed independently good evidence: exit=%d answer=%v", code, doc)
			}
		})
	}
	// The standalone preflight projection doesn't have a Stage 2 envelope
	// against which to check the latest bytes. It still must not advertise an
	// unknown envelope even while the independently checked Class A stays warm.
	checkOnly := []string{"stored", "--workspace", "app", "--to", "preflight"}
	write("preflight", badPreflight)
	if code, got := gateJSON(t, j.envBox, checkOnly...); code == 0 || got["status"] != "not-stored" ||
		got["class_a"] != "pass" || got["preflight_digest"] != "" || j.noted() != notes {
		t.Errorf("preflight-only result exposed an unsupported envelope or changed independent evidence: %d %v", code, got)
	}
	write("preflight", goodPreflight)
	write("build", goodBuild)
	write("test", goodTests)
	healthy()
	if code, got := gateJSON(t, j.envBox, checkOnly...); code != 0 || got["class_a"] != "pass" || got["preflight_digest"] != digest(goodPreflight) || j.noted() != notes {
		t.Errorf("restored genuine Stage 1 evidence was not reusable: %d %v", code, got)
	}
}
