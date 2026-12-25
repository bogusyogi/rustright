package main

import (
	"strings"
	"testing"
)

// P057 (26 December 2026): a trigger in flow style and a time limit that is an expression are refused; a limit of 60 minutes is still accepted, and a chain
// of jobs is not summed, since G16 names the limit of each job.
func TestP057(t *testing.T) {
	job := func(limit string) string {
		return "on:\n  workflow_dispatch:\njobs:\n  run:\n    runs-on: ubuntu-latest\n    timeout-minutes: " + limit + "\n    steps: []\n"
	}
	for name, c := range map[string]struct{ text, refusal string }{
		"an expression is no limit":      {job("${{ vars.T }}"), "none may run longer than 60"},
		"a trigger in flow style":        {"on: { workflow_dispatch: {}, push: {} }\njobs:\n  run:\n    runs-on: ubuntu-latest\n    timeout-minutes: 5\n    steps: []\n", "it also starts on push"},
		"a job of 60 minutes passes":     {job("60"), ""},
		"a job of 90 minutes is refused": {job("90"), "none may run longer than 60"},
	} {
		got := ciPolicy(c.text)
		if (c.refusal == "" && got != "") || (c.refusal != "" && !strings.Contains(got, c.refusal)) {
			t.Errorf("%s: the policy said %q, want %q", name, got, c.refusal)
		}
	}
}
