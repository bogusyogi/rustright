package e2e_test

import (
	"strings"
	"testing"
)

func TestFailureListRefusesUnreviewedGateOwnerReassignment(t *testing.T) {
	rows, bindings, names := readFailureList(t), readRequiredFailureBindings(t), gateTestNames(t)
	if problems := failureListProblems(rows, bindings, names); len(problems) != 0 {
		t.Fatalf("unchanged catalogue rejected: %v", problems)
	}

	const id, witness = "L242", "TestNonexistentExternalL242Witness"
	if names[witness] {
		t.Fatalf("fixture witness %s is already in the Gate test source", witness)
	}
	for i, row := range rows[1:] {
		if row[0] != id {
			continue
		}
		if row[1] != "gate" {
			t.Fatalf("fixture seed %s belongs to %q, want gate", id, row[1])
		}
		// Keep the exact ID roster while moving a required local reference out of scope.
		mutated := append([][]string(nil), rows...)
		mutated[i+1] = append([]string(nil), row...)
		mutated[i+1][1], mutated[i+1][5] = "release", witness
		for _, problem := range failureListProblems(mutated, bindings, names) {
			if strings.Contains(problem, id) {
				return
			}
		}
		t.Fatalf("required Gate failure %s escaped local witness checks after an unreviewed reassignment", id)
	}
	t.Fatalf("fixture seed %s not found", id)
}
