package e2e_test

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStoredPackageRefusesAfterCurrentMachineCheckFails(t *testing.T) {
	j := newJourney(t)
	machine := filepath.Join(j.tmp, "fixture-machine-state")
	set := func(value string) {
		t.Helper()
		if err := os.WriteFile(machine, []byte(value), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	set("ready")
	j.plan(planOf([]map[string]any{
		check("release-fixture", stepCmd("check", j.ledger, "machine-probe", machine), "workspace", "app", "reads", []string{"src.txt"}),
	}, space("app", map[string]any{
		"build":   []any{makes(stepCmd("made", "bin", "fixture"), "bin")},
		"tests":   []string{j.note("actual-test")},
		"package": []any{makes(stepCmd("made", "app.zip", "fixture"), "app.zip")},
	})))
	sha := j.commit("a package with independently checked machine readiness")
	j.ask(0, "build", "--workspace", "app", "--to", "package")
	stored := func() (int, map[string]any) {
		return gateJSON(t, j.envBox, "stored", "--workspace", "app", "--to", "package")
	}
	code, good := stored()
	artifact := at(good, "workspaces", "app", "stored", 1, "sha256", "app.zip")
	if code != 0 || good["class_a"] != "pass" || good["tests_status"] != "pass" || artifact == nil || j.noted() != "machine-probe,actual-test" {
		t.Fatalf("positive package did not establish Class A and actual tests: %d %v, %q", code, good, j.noted())
	}

	set("BAD: readiness revoked")
	failed := j.ask(1, "preflight", "--workspace", "app")
	if failed["commit"] != sha || at(checkRows(failed)["release-fixture"], "status") != "fail" || j.noted() != "machine-probe,actual-test,machine-probe" {
		t.Fatalf("fixture did not force an actual new failure at the same commit: %v, %q", failed, j.noted())
	}
	code, got := stored()
	if code == 0 || got["class_a"] == "pass" || got["tests_status"] != "pass" || got["build_digest"] != good["build_digest"] ||
		at(got, "workspaces", "app", "stored", 1, "sha256", "app.zip") != artifact || j.noted() != "machine-probe,actual-test,machine-probe" {
		t.Errorf("latest machine failure must withhold qualification without discarding old diagnostic evidence: %d %v, %q", code, got, j.noted())
	}

	set("ready again")
	j.ask(0, "preflight", "--workspace", "app")
	if code, recovered := stored(); code != 0 || recovered["class_a"] != "pass" || recovered["build_digest"] != good["build_digest"] ||
		recovered["test_digest"] != good["test_digest"] || j.noted() != "machine-probe,actual-test,machine-probe,machine-probe" {
		t.Errorf("successful machine recheck should restore eligibility without rebuild or replaying tests: %d %v, %q", code, recovered, j.noted())
	}
}
