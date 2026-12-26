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
			receipt := M{"schema": testReceiptSchema, "tree": tree, "build_digest": build, "outcomes": tc.rows}
			required := map[string]string{"app\x00test:1": "test:1-inputs", "app\x00test:2": "test:2-inputs"}
			if got := linkedTestsStatus(receipt, tree, build, required); (got == "pass") != tc.pass {
				t.Errorf("linkedTestsStatus = %q, wanted pass = %v", got, tc.pass)
			}
		})
	}
}

// An outcome row's gross shape cannot be inferred from workspace selection.
// An unrelated complete row remains outside the selected test verdict.
func TestLinkedTestOutcomesDistinguishEmptyListsAndMalformedRows(t *testing.T) {
	const tree, build = "fixture-tree", "fixture-build"
	row := M{"workspace": "other", "name": "test:1", "status": "pass", "key": "inputs"}
	for _, tc := range []struct {
		name string
		rows any
		want string
	}{
		{"typed present empty", []M{}, "pass"},
		{"JSON present empty", []any{}, "pass"},
		{"typed nil is not an empty list", []M(nil), "missing"},
		{"JSON nil is not an empty list", []any(nil), "missing"},
		{"unselected well-shaped row", []M{row}, "pass"},
		{"unselected plus typed null row", []M{row, nil}, "missing"},
		{"unselected plus JSON null row", []any{row, nil}, "missing"},
		{"unselected plus JSON scalar row", []any{row, false}, "missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := M{"schema": testReceiptSchema, "tree": tree, "build_digest": build, "outcomes": tc.rows}
			if got := linkedTestsStatus(doc, tree, build, nil); got != tc.want {
				t.Errorf("status = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLinkedTestOutcomeIdentityPrecedesWorkspaceSelection(t *testing.T) {
	const tree, build = "fixture-tree", "fixture-build"
	pass := M{"workspace": "app", "name": "test:1", "status": "pass", "key": "inputs"}
	other := func(workspace, name any, status string) M {
		return M{"workspace": workspace, "name": name, "status": status}
	}
	for _, tc := range []struct {
		name string
		row  M
		want string
	}{
		{"unselected not-run", other("other", "test:2", "not-run"), "pass"},
		{"unselected missing", other("other", "test:2", "missing"), "pass"},
		{"unselected nonpass", other("other", "test:2", "fail"), "pass"},
		{"empty workspace", other("", "test:2", "pass"), "missing"},
		{"wrong workspace type", other(17, "test:2", "pass"), "missing"},
		{"wrong name type", other("other", 2, "pass"), "missing"},
		{"non-test step", other("other", "package:2", "pass"), "missing"},
		{"missing positive ordinal", other("other", "test:0", "not-run"), "missing"},
		{"noncanonical ordinal", other("other", "test:02", "pass"), "missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := M{"schema": testReceiptSchema, "tree": tree, "build_digest": build, "outcomes": []M{pass, tc.row}}
			if got := linkedTestsStatus(doc, tree, build, map[string]string{"app\x00test:1": "inputs"}); got != tc.want {
				t.Errorf("status = %q, want %q", got, tc.want)
			}
		})
	}
}
