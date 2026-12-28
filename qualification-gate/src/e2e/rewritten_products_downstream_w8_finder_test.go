package e2e_test

import "testing"

// A failed producer cannot lend a pass to its downstream tests. This
// separately checks the execution fence, not just the final build exit.
func TestDetectedBuildRewriteStopsTestExecution(t *testing.T) {
	j := newJourney(t)
	j.write("src.txt", "fixture input\n")
	plan := func(second, note string) {
		j.plan(planOf(nil, space("app", map[string]any{
			"build": []any{
				makes(stepCmd("made", "first.bin", "aaaa"), "first.bin"),
				makes(stepCmd("made", second, "cccc"), second),
			},
			"tests": []string{j.note(note)},
		})))
	}
	plan("second.bin", "control tests ran")
	j.ask(0, "build", "--workspace", "app")
	if got := j.noted(); got != "control tests ran" {
		t.Fatalf("control with two different outputs never reached Stage 3: %q", got)
	}

	j.clear()
	plan("first.bin", "tests ran after rewrite")
	result := j.ask(1, "build", "--workspace", "app")
	if got := j.noted(); got != "control tests ran" {
		t.Fatalf("Stage 3 executed even though Stage 2 lost its output integrity: %q; %v", got, result)
	}
}
