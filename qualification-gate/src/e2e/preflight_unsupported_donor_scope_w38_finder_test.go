package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestPreflightDoesNotAdoptScopeFromUnknownEnvelope(t *testing.T) {
	j := newJourney(t)
	workspace := func(id string) map[string]any {
		return space(id, map[string]any{"build": []string{stepCmd("pass")}})
	}
	j.plan(planOf([]map[string]any{
		check("alpha-only", j.note("alpha"), "workspace", "alpha"),
		check("beta-only", j.note("beta")+" && "+stepCmd("fail"), "workspace", "beta"),
	}, workspace("alpha"), workspace("beta")))
	j.commit("independent preflight checks")

	beta := j.ask(1, "preflight", "--workspace", "beta")
	path := filepath.Join(j.resultsOf(beta), "preflight.json")
	proof := readResult(t, j.resultsOf(beta), "preflight")
	if scope, _ := proof["named"].([]any); !slices.Equal(scope, []any{"beta"}) || proof["status"] != "fail" || proof["schema"] != "rustright.preflight/1" || j.noted() != "beta" {
		t.Fatalf("fixture did not author and execute an independent failed Beta scope: %v %q", proof, j.noted())
	}
	alphaArgs := []string{"preflight", "--workspace", "alpha"}
	if code, good := gateJSON(t, j.envBox, alphaArgs...); code != 0 || j.noted() != "beta,alpha" {
		t.Fatalf("genuine failed Beta must not prevent healthy named Alpha: %d %v %q", code, good, j.noted())
	}
	// Exercise unsupported metadata using the same legitimate tree and Beta
	// scope, but with a claimed pass under an unknown receipt version.
	proof["schema"], proof["status"] = "rustright.preflight/0", "pass"
	if err := os.WriteFile(path, must(json.Marshal(proof)), 0o644); err != nil {
		t.Fatal(err)
	}
	code, got := gateJSON(t, j.envBox, alphaArgs...)
	repaired := readResult(t, j.resultsOf(beta), "preflight")
	if scope, _ := repaired["named"].([]any); code != 0 || !slices.Equal(scope, []any{"alpha"}) || j.noted() != "beta,alpha" {
		t.Fatalf("unsupported receipt imported an unrelated Beta check: %d %v %v %q", code, got, repaired, j.noted())
	}
}
