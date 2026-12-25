package e2e_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// These are historical requirements and references, not test execution
// evidence. The initial cohort came unchanged from 429e900d.
var gateWitnessCohorts = []struct{ name, digest string }{
	{"required-gate-witnesses.json", "7a4b6268aeb7d235ca53ccc21b040f24106eb8540ad3c692fb8d3f3097ca47a8"},
}

// An entry requires owner approval and evidence that the replacement asserts
// the same obligation. Keep the original witness in the frozen cohort. This
// is a reviewed change record, not runtime authorization or execution proof.
var approvedGateWitnessChanges = []struct {
	id, prior, replacement, approval, evidence string
}{
	// No approved replacements.
}

func documentedFailureListProblems(t *testing.T, rows [][]string, required []string, have map[string]bool) []string {
	t.Helper()
	if problems := failureListProblems(rows, required, have); len(problems) != 0 {
		return problems
	}
	frozen := map[string][2]string{}
	for _, cohort := range gateWitnessCohorts {
		data, err := os.ReadFile(filepath.Join("testdata", cohort.name))
		if err != nil {
			t.Fatal(err)
		}
		data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
		if got := fmt.Sprintf("%x", sha256.Sum256(data)); got != cohort.digest {
			t.Fatalf("required Gate witness cohort %s changed: got %s", cohort.name, got)
		}
		var pairs map[string][2]string
		if err := json.Unmarshal(data, &pairs); err != nil {
			t.Fatal(err)
		}
		for id, binding := range pairs {
			if _, ok := frozen[id]; ok || binding[0] == "" || binding[1] == "" {
				t.Fatalf("required Gate witness cohort has duplicate or incomplete binding for %s", id)
			}
			frozen[id] = binding
		}
	}
	next := map[string]string{}
	for _, change := range approvedGateWitnessChanges {
		pair, ok := frozen[change.id]
		prior := pair[1]
		if value, ok := next[change.id]; ok {
			prior = value
		}
		if !ok || prior != change.prior || change.replacement == "" ||
			change.replacement == prior || change.approval == "" || change.evidence == "" {
			t.Fatalf("invalid Gate witness supersession for %s", change.id)
		}
		next[change.id] = change.replacement
	}
	var problems []string
	for _, row := range rows[1:] {
		if row[1] != "gate" {
			continue
		}
		id := row[0]
		binding, ok := frozen[id]
		delete(frozen, id)
		if replacement, ok := next[id]; ok {
			binding[1] = replacement
		}
		if !ok || row[4] != binding[0] || row[5] != binding[1] {
			problems = append(problems, fmt.Sprintf("failure %s changed its Gate obligation or witness without a reviewed binding", id))
		}
	}
	for id := range frozen {
		problems = append(problems, fmt.Sprintf("failure %s no longer has its required Gate witness binding", id))
	}
	return problems
}
