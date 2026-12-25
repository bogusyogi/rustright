package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFailureCatalogueRejectsStepOnUnrelatedReceiver(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "e2e")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const source = `package e2e_test
import "testing"

type unrelated struct{}
func (unrelated) step(_ string, _ func(*testing.T)) {}

func TestJourneyReceiverWitness(t *testing.T) {
	j := newJourney(t)
	j.step("real before", func(t *testing.T) {})
	{
		j := unrelated{}
		j.step("not a journey", func(t *testing.T) { t.Error("never runs") })
	}
	j.step("real after", func(t *testing.T) {})
}
`
	if err := os.WriteFile(filepath.Join(dir, "journey_receiver_fixture_test.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	have := gateTestNames(t)
	rows := [][]string{
		{"id", "owner", "failure", "reported", "what must hold", "tests"},
		{"L242", "gate", "fixture", "", "", ""},
	}
	required := []string{"L242:gate"}
	for _, label := range []string{"real before", "real after"} {
		rows[1][5] = "TestJourneyReceiverWitness > " + label
		if problems := failureListProblems(rows, required, have); len(problems) != 0 {
			t.Fatalf("actual journey receiver was rejected: %v", problems)
		}
	}
	rows[1][5] = "TestJourneyReceiverWitness > not a journey"
	if got := strings.Join(failureListProblems(rows, required, have), "\n"); !strings.Contains(got, "no test reference") {
		t.Errorf("a no-op method on an unrelated receiver satisfied the catalogue: %q", got)
	}
}
