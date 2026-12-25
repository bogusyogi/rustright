package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFailureCatalogueRefusesCommentedOutWitness(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "e2e")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	const source = `package e2e_test
import "testing"

func TestLiveWitness(t *testing.T) {
	j := newJourney(t)
	const example = ` + "`" + `
	j.step("quoted phantom", nil)
	` + "`" + `
	j.step(
		"multiline live", nil)
	if true {
		j.step("nested live", nil)
	}
}

func helper(j journey) {
	j.step("helper phantom", nil)
}

func (j journey) TestMethod(t *testing.T) {
	j.step("method phantom", nil)
}


/*
func TestRetiredWitness(t *testing.T) {}
*/
`
	if err := os.WriteFile(filepath.Join(dir, "fixture_test.go"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	have := gateTestNames(t)
	for _, ref := range []string{"TestLiveWitness > multiline live", "TestLiveWitness > nested live"} {
		if !have[ref] {
			t.Errorf("real step missing: %q", ref)
		}
	}
	for _, ref := range []string{
		"TestLiveWitness > quoted phantom", "TestLiveWitness > helper phantom",
		"TestMethod", "TestMethod > method phantom",
	} {
		if have[ref] {
			t.Errorf("non-test witness accepted: %q", ref)
		}
	}
	required := []string{"L242:gate"}
	rows := [][]string{
		{"id", "owner", "failure", "reported", "what must hold", "tests"},
		{"L242", "gate", "fixture", "", "", "TestLiveWitness"},
	}
	if problems := failureListProblems(rows, required, have); len(problems) != 0 {
		t.Fatalf("live declaration was not recognized: %v", problems)
	}
	rows[1][5] = "TestRetiredWitness"
	if problems := strings.Join(failureListProblems(rows, required, have), "\n"); !strings.Contains(problems, "no test reference") {
		t.Fatalf("commented-out declaration satisfied the catalogue: %q", problems)
	}
}
