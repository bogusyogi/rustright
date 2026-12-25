package e2e_test

import (
	"strings"
	"testing"
)

func TestFailureCatalogueRefusesUnreviewedWitnessSubstitution(t *testing.T) {
	rows, required, have := readFailureList(t), readRequiredFailureBindings(t), gateTestNames(t)
	if problems := documentedFailureListProblems(t, rows, required, have); len(problems) != 0 {
		t.Fatalf("unchanged catalogue rejected: %v", problems)
	}
	// This is a valid Gate test, but checks Cargo test failure diagnostics,
	// not whether the build detects loss of a required catalogue witness.
	const unrelated = "TestJourneyFailedTestProgramsAreNamed"
	if !have[unrelated] {
		t.Fatal("negative control must be a real registered Gate test")
	}
	for i, row := range rows[1:] {
		if row[0] != "L242" {
			continue
		}
		if row[5] != "TestEveryFailureOnTheListHasItsTest" {
			t.Fatalf("unexpected original witness: %q", row[5])
		}
		mutated := append([][]string(nil), rows...)
		mutated[i+1] = append([]string(nil), row...)
		mutated[i+1][5] = unrelated
		problems := strings.Join(documentedFailureListProblems(t, mutated, required, have), "\n")
		if !strings.Contains(problems, "L242") {
			t.Fatalf("L242 lost its original obligation witness without a recorded supersession: %q", problems)
		}
		return
	}
	t.Fatal("L242 is absent")
}

func TestFailureCataloguePinsActiveL126WithoutRewritingHistory(t *testing.T) {
	rows, required, have := readFailureList(t), readRequiredFailureBindings(t), gateTestNames(t)
	if problems := documentedFailureListProblems(t, rows, required, have); len(problems) != 0 {
		t.Fatalf("authorized L126 catalogue rejected: %v", problems)
	}
	for i, row := range rows[1:] {
		if row[0] != "L126" {
			continue
		}
		const historical = "Change only a downstream package command. Do not rerun unchanged tests."
		mutated := append([][]string(nil), rows...)
		mutated[i+1] = append([]string(nil), row...)
		mutated[i+1][4] = historical
		if problems := strings.Join(documentedFailureListProblems(t, mutated, required, have), "\n"); !strings.Contains(problems, "L126") {
			t.Fatalf("old L126 obligation was accepted in place of the exact active obligation: %q", problems)
		}
		return
	}
	t.Fatal("L126 is absent")
}
