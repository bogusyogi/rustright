package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestStoredExactPackageAcceptsGeneratedEmptyTestReceipt(t *testing.T) {
	j := newJourney(t)
	j.step("a build-only package has an exact empty Stage 3 receipt", func(t *testing.T) {
		j.clear()
		j.plan(planOf(nil, space("app", map[string]any{
			"package": []any{makes(stepCmd("made", "app.zip", "packed"), "app.zip")},
		})))
		commit := j.commit("package with no required tests")
		built := j.ask(0, "build", "--workspace", "app", "--to", "package")
		receipt := readResult(t, j.resultsOf(built), "test")
		if receipt["commit"] != commit || receipt["build_digest"] != built["build_digest"] ||
			at(receipt, "counts", "total") != float64(0) || built["test_digest"] == "" {
			t.Fatalf("fixture did not produce the exact empty Stage 3 receipt: %v", receipt)
		}
		path := filepath.Join(j.resultsOf(built), "test.json")
		original, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if outcomes, ok := receipt["outcomes"].([]any); !ok || len(outcomes) != 0 {
			t.Fatalf("the genuine receipt must explicitly encode an empty array: %v", receipt)
		}
		for _, shape := range []string{"omitted", "null", "object", "scalar row", "empty row object", "row missing identity"} {
			switch shape {
			case "omitted":
				delete(receipt, "outcomes")
			case "null":
				receipt["outcomes"] = nil
			case "object":
				receipt["outcomes"] = map[string]any{}
			case "scalar row":
				receipt["outcomes"] = []any{false}
			case "empty row object":
				receipt["outcomes"] = []any{map[string]any{}}
			case "row missing identity":
				receipt["outcomes"] = []any{map[string]any{"workspace": "app", "status": "pass"}}
			}
			if err := os.WriteFile(path, must(json.Marshal(receipt)), 0o644); err != nil {
				t.Fatal(err)
			}
			code, got := gateJSON(t, j.envBox, "stored", "--workspace", "app", "--to", "package")
			if code == 0 || got["tests_status"] != "missing" || got["test_digest"] == "" {
				t.Errorf("%s outcomes must not attest an exact empty Stage 3 receipt: exit %d, %v", shape, code, got)
			}
		}
		if err := os.WriteFile(path, original, 0o644); err != nil {
			t.Fatal(err)
		}
		code, got := gateJSON(t, j.envBox, "stored", "--workspace", "app", "--to", "package")
		if code != 0 || got["commit"] != commit || got["test_digest"] != built["test_digest"] ||
			at(got, "workspaces", "app", "stored", 0, "sha256", "app.zip") == nil {
			t.Errorf("complete package with zero required tests was rejected: %d %v", code, got)
		}
	})
}
