package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoredNamedCompileDistinguishesPreStepFailureFromPackageFailure(t *testing.T) {
	j := newJourney(t)
	j.plan(planOf(nil, space("app", map[string]any{
		"build":   []any{makes(j.note("compiled")+" && "+stepCmd("made", "app.bin", "compiled bytes"), "app.bin")},
		"package": []string{stepCmd("fail")},
	})))
	j.commit("build with no required tests and a failing package")
	good := j.ask(0, "build", "--workspace", "app")
	args := []string{"stored", "--workspace", "app", "--to", "compile"}
	initial := j.ask(0, args...)
	artifact := at(initial, "workspaces", "app", "stored", 0, "sha256", "app.bin")
	if artifact == nil || at(initial, "workspaces", "app", "build_status") != "pass" || j.noted() != "compiled" {
		t.Fatalf("the fixture did not retain actual build output: %v", initial)
	}
	dir := j.resultsOf(good)
	j.ask(1, "build", "--workspace", "app", "--to", "package")
	pack := readResult(t, dir, "build")
	steps, _ := at(pack, "workspaces", "app", "steps").([]any)
	if !hasReceiptStep(steps, "package:1", "fail") ||
		at(pack, "workspaces", "app", "reason") != nil {
		t.Fatalf("fixture did not isolate an ordinary package-only failure: %v", pack)
	}
	if projected := j.ask(0, args...); at(projected, "workspaces", "app", "stored", 0, "sha256", "app.bin") != artifact {
		t.Fatalf("package-only failure invalidated independently compiled output: %v", projected)
	}

	target := filepath.Join(j.home, "builds", stageKey(t, j.envBox), "out", "app")
	saved := target + "-saved"
	if err := os.Rename(target, saved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, failed := gateJSON(t, j.envBox, "build", "--workspace", "app"); code == 0 || failed["status"] != "fail" {
		t.Fatalf("fixture did not fail before any workspace command: %d %v", code, failed)
	}
	persisted := readResult(t, dir, "build")
	verdict := readResult(t, dir, "test")
	rows, _ := at(persisted, "workspaces", "app", "steps").([]any)
	reason, _ := at(persisted, "workspaces", "app", "reason").(string)
	if at(persisted, "workspaces", "app", "status") != "fail" || len(rows) != 0 ||
		!strings.Contains(reason, "could not create the workspace output folder") || verdict["status"] != "pass" ||
		at(verdict, "counts", "total") != float64(0) || verdict["build_digest"] != fileSHA(t, filepath.Join(dir, "build.json")) {
		t.Fatalf("fixture did not record the pre-step failure paired to its genuine empty Stage 3: %v %v", persisted, verdict)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(saved, target); err != nil {
		t.Fatal(err)
	}
	if code, denied := gateJSON(t, j.envBox, args...); code == 0 || denied["class_a"] != "pass" ||
		at(denied, "workspaces", "app", "build_status") != "fail" ||
		at(denied, "workspaces", "app", "stored", 0, "sha256", "app.bin") != artifact {
		t.Errorf("restored cached output hid its exact failed build receipt: %d %v", code, denied)
	}
	j.ask(0, "build", "--workspace", "app")
	if recovered := j.ask(0, args...); at(recovered, "workspaces", "app", "build_status") != "pass" || j.noted() != "compiled" {
		t.Errorf("recovery should re-attest original bytes without recompiling: %v %q", recovered, j.noted())
	}
}

func hasReceiptStep(rows []any, name, status string) bool {
	for _, row := range rows {
		if at(row, "name") == name && at(row, "status") == status {
			return true
		}
	}
	return false
}
