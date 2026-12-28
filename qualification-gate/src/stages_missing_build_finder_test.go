package main

import "testing"

// Having a test receipt does not establish a stage result when the paired
// build receipt is absent and no build digest was recorded.
func TestStoredTestsRequireBuildReceiptAndDigest(t *testing.T) {
	for _, recorded := range []bool{false, true} {
		t.Run(either(recorded, "digest empty", "digest omitted"), func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			const repo, tree = "fixture-repo", "fixture-tree"
			result := M{
				"schema": "rustright.test/1", "tree": tree, "commit": "fixture-commit",
				"status": "pass", "outcomes": []M{{"workspace": "alpha", "name": "test:1", "status": "pass", "key": "alpha-inputs"}},
			}
			if recorded {
				result["build_digest"] = ""
			}
			if err := writeJSON(resultFile(repo, tree, "test"), result); err != nil {
				t.Fatal(err)
			}
			required := map[string]string{"alpha\x00test:1": "alpha-inputs"}
			if got := testsStatus(repo, tree, required); got != "missing" {
				t.Fatalf("without build receipt or digest got %q, want missing", got)
			}
		})
	}
}

func TestStoredTestsAcceptLinkedBuildReceipt(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	const repo, tree = "fixture-repo", "fixture-tree"
	if err := writeJSON(resultFile(repo, tree, "build"), M{
		"schema": "rustright.build/1", "tree": tree, "commit": "fixture-commit", "status": "pass",
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(resultFile(repo, tree, "test"), M{
		"schema": "rustright.test/1", "tree": tree, "commit": "fixture-commit", "status": "pass",
		"build_digest": resultDigest(repo, tree, "build"),
		"outcomes":     []M{{"workspace": "alpha", "name": "test:1", "status": "pass", "key": "alpha-inputs"}},
	}); err != nil {
		t.Fatal(err)
	}
	if got := testsStatus(repo, tree, map[string]string{"alpha\x00test:1": "alpha-inputs"}); got != "pass" {
		t.Fatalf("valid linked receipt got %q, want pass", got)
	}
}

func testsStatus(rkey, tree string, required map[string]string) string {
	return linkedTestsStatus(readJSON(resultFile(rkey, tree, "test")), tree, resultDigest(rkey, tree, "build"), required)
}
