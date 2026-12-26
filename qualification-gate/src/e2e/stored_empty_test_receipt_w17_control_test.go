package e2e_test

import "testing"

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
		code, got := gateJSON(t, j.envBox, "stored", "--workspace", "app", "--to", "package")
		if code != 0 || got["commit"] != commit || got["test_digest"] != built["test_digest"] ||
			at(got, "workspaces", "app", "stored", 0, "sha256", "app.zip") == nil {
			t.Errorf("complete package with zero required tests was rejected: %d %v", code, got)
		}
	})
}
