package e2e_test

import (
	"encoding/csv"
	"os"
	"testing"
)

// The original catalogue has a frozen roster. Keep new failures additive.
func TestGCA18RegressionCatalogue(t *testing.T) {
	file, err := os.Open("testdata/dec31/failures.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	rows, err := csv.NewReader(file).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	required := []string{
		"A18-CLIPPY:gate", "A18-FEATURE:gate", "A18-RELEASE:gate", "A18-TEST:gate",
		"A18-INVENTORY:gate", "A18-SELECT:gate", "A18-DISCOVER:gate", "A18-ATTR:gate", "A18-RAW:gate",
		"A18-MARKERS:gate", "A18-ANCESTORS:gate",
	}
	for _, problem := range failureListProblems(rows, required, gateTestNames(t)) {
		t.Error(problem)
	}
}
