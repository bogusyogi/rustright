package e2e_test

import (
	"slices"
	"testing"
)

func TestStoredNamedBuildDoesNotSubstituteAnotherWorkspaceReceipt(t *testing.T) {
	j := newJourney(t)
	ws := func(id string) map[string]any {
		return space(id, map[string]any{
			"reads": []string{id + ".txt"},
			"build": []any{makes(j.note("compiled-"+id)+" && "+stepCmd("made", id+".out", id), id+".out")},
		})
	}
	j.write("alpha.txt", "alpha unchanged\n")
	j.write("beta.txt", "before\n")
	j.plan(planOf(nil, ws("alpha"), ws("beta")))
	old := j.commit("initial alpha")
	j.ask(0, "build", "--workspace", "alpha")
	args := []string{"stored", "--workspace", "alpha", "--to", "compile"}
	if got := j.ask(0, args...); got["commit"] != old || at(got, "workspaces", "alpha", "build_status") != "pass" ||
		at(got, "workspaces", "alpha", "stored", 0, "sha256", "alpha.out") == nil {
		t.Fatalf("genuine Alpha receipt not reusable: %v", got)
	}

	j.write("beta.txt", "unrelated edit\n")
	current := j.commit("beta changes, alpha output stays valid")
	j.ask(0, "preflight", "--workspace", "alpha") // valid Class A for Alpha, not a build
	qualifiedBeta := j.ask(0, "build", "--workspace", "beta")
	dir := j.resultsOf(qualifiedBeta)
	preamble, build, tests := readResult(t, dir, "preflight"), readResult(t, dir, "build"), readResult(t, dir, "test")
	scope, _ := preamble["named"].([]any)
	if build["commit"] != current || !slices.Contains(scope, any("alpha")) || !slices.Contains(scope, any("beta")) ||
		at(build, "workspaces", "alpha") != nil || at(build, "workspaces", "beta", "status") != "pass" ||
		tests["build_digest"] != qualifiedBeta["build_digest"] || at(tests, "counts", "total") != float64(0) {
		t.Fatalf("fixture did not create only Beta's exact build pair under a joint valid preflight: %v %v %v", preamble, build, tests)
	}
	code, notAuthored := gateJSON(t, j.envBox, args...)
	if code == 0 || notAuthored["class_a"] != "pass" || at(notAuthored, "workspaces", "alpha", "build_status") != "missing" ||
		at(notAuthored, "workspaces", "alpha", "stored", 0, "sha256", "alpha.out") == nil {
		t.Errorf("Beta's exact Stage 2/3 pair should not qualify Alpha; Alpha's reusable output must remain visible: %d %v", code, notAuthored)
	}

	notes := j.noted()
	j.ask(0, "build", "--workspace", "alpha") // qualify the current revision without recompiling unchanged Alpha
	if got := j.ask(0, args...); got["commit"] != current || got["tests_status"] != "pass" ||
		at(got, "workspaces", "alpha", "build_status") != "pass" || j.noted() != notes {
		t.Errorf("missing proof should be repairable with a cache hit and its own receipt, without recompilation: %v notes=%q", got, j.noted())
	}
}
