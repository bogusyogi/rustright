package e2e_test

import (
	"slices"
	"testing"
)

func TestL176LaterStepCannotKeepEarlierProductPassing(t *testing.T) {
	j := newJourney(t)
	j.write("src.txt", "input\n")
	plan := func(second string) {
		j.plan(planOf(nil, space("app", map[string]any{
			"build": []any{
				makes(stepCmd("made", "first.bin", "aaaa"), "first.bin"),
				makes(stepCmd("made", second, "cccc"), second),
			},
		})))
	}
	plan("second.bin")
	j.ask(0, "build", "--workspace", "app")
	if code, doc := gateJSON(t, j.envBox, "stored", "--workspace", "app", "--to", "build"); code != 0 {
		t.Fatalf("distinct products were not stored: %d %v", code, doc)
	}

	plan("first.bin") // change only the second step's destination; both files hold four bytes
	result := j.ask(1, "build", "--workspace", "app")
	steps, _ := at(result, "build", "workspaces", "app", "steps").([]any)
	if !slices.ContainsFunc(steps, func(step any) bool {
		return at(step, "name") == "build:1" && at(step, "status") == "fail" && at(step, "reason") == "rewritten-output"
	}) {
		t.Fatalf("earlier step was not failed for the named rewrite: %v", steps)
	}
	code, doc := gateJSON(t, j.envBox, "stored", "--workspace", "app", "--to", "build")
	missing, _ := at(doc, "workspaces", "app", "not_stored").([]any)
	if code == 0 || !slices.Contains(missing, any("build:1")) {
		t.Fatalf("the earlier product was not specifically refused by stored: %d %v", code, doc)
	}
}
