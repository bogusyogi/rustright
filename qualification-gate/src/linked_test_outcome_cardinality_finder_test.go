package main

import "testing"

// A linked Stage 3 record owes one outcome per required step. Reading only the
// first row can hide a conflicting failure when both records name that step.
func TestLinkedTestsRejectDuplicateRequiredOutcomes(t *testing.T) {
	const tree, build = "fixture-tree", "fixture-build"
	row := func(workspace, name, status string) M {
		return M{"workspace": workspace, "name": name, "status": status, "key": name + "-inputs"}
	}
	first := row("app", "test:1", "pass")
	second := row("app", "test:2", "pass")
	failure := row("app", "test:1", "fail")
	for _, tc := range []struct {
		name string
		rows []M
		pass bool
	}{
		{"one result per required step", []M{first, second}, true},
		{"unselected workspace has its own outcome", []M{first, second, row("other", "test:1", "fail")}, true},
		{"first pass hides later failure", []M{first, second, failure}, false},
		{"failure before later pass remains a refusal", []M{failure, second, first}, false},
		{"repeating a pass is still ambiguous", []M{first, second, first}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receipt := M{"tree": tree, "build_digest": build, "outcomes": tc.rows}
			required := map[string]string{"app\x00test:1": "test:1-inputs", "app\x00test:2": "test:2-inputs"}
			if got := linkedTestsStatus(receipt, tree, build, required); (got == "pass") != tc.pass {
				t.Errorf("linkedTestsStatus = %q, wanted pass = %v", got, tc.pass)
			}
		})
	}
}
