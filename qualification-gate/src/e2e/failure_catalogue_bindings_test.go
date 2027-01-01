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
	{"required-gate-witnesses-package-json.json", "2b861531a991ab9105d3e33368dff0817993514436d59cb2dae0227b4790d504"},
	{"required-gate-witnesses-parallel.json", "7dc4ccd6e2e761664999a2b408ea1640b4c3baa43da20074b5fd1b99844a45ac"},
	{"required-gate-witnesses-named.json", "296eac5e2934268e6709045192567348afa0a65ac39917fc5f2b5861f141dd57"},
	{"required-gate-witnesses-lock-targets.json", "45f2b9b05f8be40cc9665888e78809b02262271a135aca42b6cb656a82faa7cf"},
	{"required-gate-witnesses-child-sources.json", "f8b053d91b9734735f33707e0c7067de6a5c1e93e7166b9b0f7cd465f62d32a1"},
	{"required-gate-witnesses-unit-readers.json", "278721e89a03668ea88f88733cf988b5ac6c917788a7514ae0161ee0e206e595"},
	{"required-gate-witnesses-stage0.json", "2d1fefa03c030a3ac1a0951a19c7dc6831076578f5c717f5088beec55940d8fc"},
	{"required-gate-witnesses-held-step.json", "cb64610d9ec3663bc205c986354fb07dd5347bd4013002b19dd42f874996ef88"},
	{"required-gate-witnesses-stored-upgrade.json", "a13480ea49dea9aaf26c4f87896cbba3221cb4c7b26ef6b0eb917742b6039e30"},
	{"required-gate-witnesses-partial-timings.json", "94001e0d38e284941eb2c072bfbfb8d70dafd53abfb55eae39c308501c1ff039"},
	{"required-gate-witnesses-remote-head.json", "dcab0b77287c1a49b1c6f47556aec4af613fd592b2cf9040e87951c556e916f2"},
	{"required-gate-witnesses-requester.json", "37a9af6904252f26a8fc3359a00d5f100e70e83ad6b4a5aeabeff2f35da5cc63"},
}

// An entry requires owner approval and a coverage reference for the updated
// binding. Keep the original obligation and witness in the frozen cohort.
// This is a reviewed change record, not runtime authorization or a test pass.
var approvedGateWitnessChanges = []struct {
	id, approval, evidence string
	prior, replacement     [2]string
}{
	{
		id:          "L126",
		approval:    "Adrian, 2026-12-26 00:11:42 IST: Yes, narrow L126",
		evidence:    "Same-commit test reuse; original artifact digest and no recompile on package-only commit; fresh test before packaging the new commit; no packaging after failing test or check.",
		prior:       [2]string{"Change only a downstream package command. Do not rerun unchanged tests.", "TestJourneyWhatIsStored > packaging takes the stored build and never follows a failure"},
		replacement: [2]string{"Change only a downstream package command. Reuse verified build artifacts. Re-run tests for the new commit unless revision independence is proved.", "TestJourneyWhatIsStored > packaging takes the stored build and never follows a failure"},
	},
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
	next := map[string][2]string{}
	for _, change := range approvedGateWitnessChanges {
		prior, known := frozen[change.id]
		if value, ok := next[change.id]; ok {
			prior = value
		}
		if !known || prior != change.prior || change.replacement[0] == "" || change.replacement[1] == "" ||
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
			binding = replacement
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
