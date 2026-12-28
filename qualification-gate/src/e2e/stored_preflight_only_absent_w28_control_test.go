package e2e_test

import (
	"os"
	"path/filepath"
	"testing"
)

// The cache can still say Class A passed when no receipt file exists.
// There is no digest for that legacy/diagnostic response to certify.
func TestStoredPreflightWithoutReceiptReportsOnlyVerifiedCachedClassA(t *testing.T) {
	j := newJourney(t)
	j.plan(planOf([]map[string]any{check("counted", j.note("checked"))}, space("app", map[string]any{
		"build": []string{stepCmd("pass")}, // no test stage is required for this workspace
	})))
	j.commit("preflight-only Class A fixture")
	admitted := j.ask(0, "preflight", "--workspace", "app")
	args := []string{"stored", "--to", "preflight", "--workspace", "app"}
	if good := j.ask(0, args...); good["preflight_digest"] == "" || good["class_a"] != "pass" {
		t.Fatalf("expected a genuine standalone Stage 1 receipt: %v", good)
	}
	if err := os.Remove(filepath.Join(j.resultsOf(admitted), "preflight.json")); err != nil {
		t.Fatal(err)
	}
	code, got := gateJSON(t, j.envBox, args...)
	if code != 0 || got["class_a"] != "pass" || got["preflight_digest"] != "" || got["tests_status"] != "not-required" || j.noted() != "checked" {
		t.Fatalf("legacy absence should not erase a verified Class A cache result or invent a receipt: %d %v, notes %q", code, got, j.noted())
	}
}
