package main

import (
	"strings"
	"testing"
)

func TestPartitionRequiresTheExactExecutedSet(t *testing.T) {
	test := []string{"TestA"}
	run := `{"Package":"gate/e2e","Test":"TestA","Action":"run"}`
	pass := `{"Package":"gate/e2e","Test":"TestA","Action":"pass"}`
	end := `{"Package":"gate/e2e","Action":"pass"}`
	sub := strings.Replace(run, "TestA", "TestA/cold", 1)
	good := run + sub + strings.Replace(sub, "run", "pass", 1) + pass + end
	if err := verifyE2EPart(strings.NewReader(good), test); err != nil {
		t.Fatal(err)
	}
	for _, events := range []string{end, run + end, run + pass, run + pass + pass + end,
		run + strings.Replace(sub, "run", "skip", 1) + pass + end,
		run + sub + pass + end, run + strings.Replace(sub, "run", "pass", 1) + pass + end,
		sub + good, run + sub + sub + strings.Replace(sub, "run", "pass", 1) + pass + end,
		strings.Replace(good, "pass", "fail", 1), strings.ReplaceAll(good, "TestA", "TestB"),
		strings.ReplaceAll(good, "gate/e2e", "other"), good + end, good + "bad"} {
		if err := verifyE2EPart(strings.NewReader(events), test); err == nil {
			t.Errorf("accepted incomplete or inconsistent test results: %s", events)
		}
	}
}
