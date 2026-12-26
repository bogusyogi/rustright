package e2e_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestStoredNamedBuildUsesItsAdmittingHistoryAfterAnotherPreflight(t *testing.T) {
	j := newJourney(t)
	j.write("base.txt", "base\n")
	trunk := j.commit("base trunk")
	j.git("update-ref", "refs/remotes/origin/main", trunk)
	workspace := func(id string) map[string]any {
		return space(id, map[string]any{
			"build": []any{makes(stepCmd("made", id+".txt", id), id+".txt")},
			"tests": []string{stepCmd("wants", id+".txt", id)},
		})
	}
	historyFault := filepath.Join(t.TempDir(), "late-history-fault.txt")
	j.plan(planOf([]map[string]any{
		check("alpha-history", stepCmd("check", j.ledger, "alpha", historyFault), "workspace", "alpha", "reads_commit", true),
		check("beta-history", j.note("beta"), "workspace", "beta", "reads_commit", true),
		check("gamma-fail", j.note("gamma")+" && "+stepCmd("fail"), "workspace", "gamma"),
	}, workspace("alpha"), workspace("beta"), workspace("gamma")))
	tip := j.commit("subject builds")
	alpha := j.ask(0, "build", "--workspace", "alpha")
	dir := j.resultsOf(alpha)
	if proof := readResult(t, dir, "preflight"); proof["trunk"] != trunk || alpha["preflight_digest"] == "" {
		t.Fatalf("Alpha did not establish its own history preflight: %v %v", alpha, proof)
	}
	args := []string{"stored", "--workspace", "alpha", "--to", "build"}
	if before := j.ask(0, args...); before["preflight_digest"] != alpha["preflight_digest"] || before["class_a"] != "pass" {
		t.Fatalf("original Alpha proof not reusable: %v", before)
	}
	// A real intervening failed preflight is not carried. This lets Beta
	// acquire its own preflight under the new trunk without rerunning Alpha.
	j.ask(1, "preflight", "--workspace", "gamma")
	j.git("update-ref", "refs/remotes/origin/main", tip)
	beta := j.ask(0, "preflight", "--workspace", "beta")
	scope, _ := beta["named"].([]any)
	if beta["trunk"] != tip || !slices.Equal(scope, []any{"beta"}) || j.noted() != "alpha,gamma,beta" {
		t.Fatalf("Beta did not independently use the new trunk: %v notes=%q", beta, j.noted())
	}
	if code, fresh := gateJSON(t, j.envBox, "stored", "--to", "preflight", "--workspace", "beta"); code != 0 || fresh["class_a"] != "pass" {
		t.Fatalf("Beta's actual latest history proof should still qualify: %d %v", code, fresh)
	}
	if code, kept := gateJSON(t, j.envBox, args...); code != 0 || kept["class_a"] != "pass" ||
		kept["preflight_digest"] != alpha["preflight_digest"] || kept["tests_status"] != "pass" || j.noted() != "alpha,gamma,beta" {
		t.Fatalf("Alpha's unchanged recorded history no longer qualifies: %d %v notes=%q", code, kept, j.noted())
	}
	// A new actual Alpha check in the changed history must still run and
	// fail independently: historical build proof is not a current verdict.
	if err := os.WriteFile(historyFault, []byte("BAD"), 0o644); err != nil {
		t.Fatal(err)
	}
	changed := j.ask(1, "preflight", "--workspace", "alpha")
	if changed["trunk"] != tip || changed["status"] != "fail" || j.noted() != "alpha,gamma,beta,alpha" {
		t.Fatalf("current Alpha never tested the changed history: %v notes=%q", changed, j.noted())
	}
	if code, refused := gateJSON(t, j.envBox, args...); code == 0 || refused["class_a"] != "none" ||
		refused["preflight_digest"] != alpha["preflight_digest"] || j.noted() != "alpha,gamma,beta,alpha" {
		t.Fatalf("historical admitting proof overrode current Alpha failure: %d %v", code, refused)
	}
}
