package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFailureCatalogueRejectsAnUnreachableJourneyStep(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "e2e")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	const source = `package e2e_test
import "testing"

func TestOnlyLiveJourney(t *testing.T) {
	j := newJourney(t)
	j.step("executed", func(t *testing.T) {})
	if false {
		j.step("registration behind constant false", func(t *testing.T) {})
	} else {
		j.step("executed else", func(t *testing.T) {})
	}
	if false := true; false {
		j.step("executed despite the local variable name", func(t *testing.T) {})
	}
	if true {
		j.step("executed then", func(t *testing.T) {})
	} else {
		j.step("registration behind constant true else", func(t *testing.T) {})
	}
}
`
	if err := os.WriteFile(filepath.Join(dir, "fixture_test.go"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	have := gateTestNames(t)
	required := []string{"L242:gate"}
	rows := [][]string{
		{"id", "owner", "failure", "reported", "what must hold", "tests"},
		{"L242", "gate", "fixture", "", "", "TestOnlyLiveJourney > executed"},
	}
	for _, name := range []string{"executed", "executed else", "executed then", "executed despite the local variable name"} {
		rows[1][5] = "TestOnlyLiveJourney > " + name
		if problems := failureListProblems(rows, required, have); len(problems) != 0 {
			t.Fatalf("live journey step %q was not recognized: %v", name, problems)
		}
	}
	for _, name := range []string{"registration behind constant false", "registration behind constant true else"} {
		rows[1][5] = "TestOnlyLiveJourney > " + name
		if problems := strings.Join(failureListProblems(rows, required, have), "\n"); !strings.Contains(problems, "no test reference") {
			t.Errorf("unreachable branch %q satisfied the catalogue: %q", name, problems)
		}
	}
}
