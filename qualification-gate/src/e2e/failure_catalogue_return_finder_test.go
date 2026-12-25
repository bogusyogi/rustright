package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFailureCatalogueRejectsAJourneyStepAfterReturn(t *testing.T) {
	dir := t.TempDir()
	const source = `package e2e_test
import "testing"

func TestJourneyWithEarlyExit(t *testing.T) {
	j := newJourney(t)
	j.step("live witness", func(t *testing.T) {})
	return
	j.step("unreachable witness", func(t *testing.T) {})
}
`
	if err := os.WriteFile(filepath.Join(dir, "catalogue_fixture_test.go"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	// gateTestNames also scans the parent directory; keep that scan inside
	// this isolated fixture so another checkout cannot supply the witness.
	inner := filepath.Join(dir, "e2e")
	if err := os.Mkdir(inner, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(inner)
	have := gateTestNames(t)
	rows := [][]string{
		{"id", "owner", "failure", "reported", "what must hold", "tests"},
		{"L242", "gate", "fixture", "", "", "TestJourneyWithEarlyExit > live witness"},
	}
	required := []string{"L242:gate"}
	if problems := failureListProblems(rows, required, have); len(problems) != 0 {
		t.Fatalf("live step did not satisfy its reference: %v", problems)
	}
	rows[1][5] = "TestJourneyWithEarlyExit > unreachable witness"
	if problems := strings.Join(failureListProblems(rows, required, have), "\n"); !strings.Contains(problems, "no test reference") {
		t.Fatalf("step after unconditional return satisfied the catalogue: %q", problems)
	}
}
