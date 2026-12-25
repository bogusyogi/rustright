package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFailureCatalogueRejectsJourneyInsideFalseLoop(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "e2e")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const source = `package e2e_test
import "testing"

func TestJourneyLoopWitness(t *testing.T) {
	j := newJourney(t)
	j.step("live", func(t *testing.T) {})
	for j.step("init", func(t *testing.T) {}); (false); j.step("post", func(t *testing.T) {}) {
		j.step("dead", func(t *testing.T) {})
	}
	{
		false := true
		for false {
			j.step("shadowed", func(t *testing.T) {})
			break
		}
	}
}
`
	if err := os.WriteFile(filepath.Join(dir, "journey_loop_fixture_test.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	have := gateTestNames(t)
	rows := [][]string{
		{"id", "owner", "failure", "reported", "what must hold", "tests"},
		{"L242", "gate", "fixture", "", "", ""},
	}
	required := []string{"L242:gate"}
	for _, live := range []string{"live", "init", "shadowed"} {
		rows[1][5] = "TestJourneyLoopWitness > " + live
		if problems := failureListProblems(rows, required, have); len(problems) != 0 {
			t.Fatalf("executable %q witness rejected: %v", live, problems)
		}
	}
	for _, dead := range []string{"dead", "post"} {
		rows[1][5] = "TestJourneyLoopWitness > " + dead
		if got := strings.Join(failureListProblems(rows, required, have), "\n"); !strings.Contains(got, "no test reference") {
			t.Errorf("a zero-iteration loop satisfied the catalogue via %q: %q", dead, got)
		}
	}
}
