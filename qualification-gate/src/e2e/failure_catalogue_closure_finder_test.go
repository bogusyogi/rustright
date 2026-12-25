package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFailureCatalogueRejectsAnUncalledJourneyStep(t *testing.T) {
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
	helper := func() {
		j.step("retired but still in source", func(t *testing.T) {})
	}
	_ = helper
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
	if problems := failureListProblems(rows, required, have); len(problems) != 0 {
		t.Fatalf("live journey step was not recognized: %v", problems)
	}
	rows[1][5] = "TestOnlyLiveJourney > retired but still in source"
	if problems := strings.Join(failureListProblems(rows, required, have), "\n"); !strings.Contains(problems, "no test reference") {
		t.Fatalf("uncalled closure satisfied the catalogue: %q", problems)
	}
}
