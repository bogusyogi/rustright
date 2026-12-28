package main

import "testing"

func TestKeepEarlierRejectsChangedWorkspaceContext(t *testing.T) {
	t.Setenv("GATE_DONOR_CONTEXT_FIXTURE", "first")
	run, alpha, beta := donorFinderFixture(t)
	run.cfg.Env = []string{"GATE_DONOR_CONTEXT_FIXTURE"}
	writeDonorFinderPair(t, run, alpha)

	results := donorFinderPassingResult(beta)
	build, tests := run.buildDoc([]*Workspace{beta}, results), run.testDoc([]*Workspace{beta}, results)
	run.keepEarlier(build, tests)
	if build["workspaces"].(M)[alpha.ID] == nil {
		t.Fatal("unchanged workspace context did not carry")
	}

	t.Setenv("GATE_DONOR_CONTEXT_FIXTURE", "second")
	// Each request has its own context memo.
	run.cfg = &Config{Env: []string{"GATE_DONOR_CONTEXT_FIXTURE"}, Workspaces: run.cfg.Workspaces}
	build, tests = run.buildDoc([]*Workspace{beta}, results), run.testDoc([]*Workspace{beta}, results)
	run.keepEarlier(build, tests)
	if build["workspaces"].(M)[alpha.ID] != nil || len(objs(tests["outcomes"])) != 1 {
		t.Fatalf("changed workspace context carried stale evidence: %v %v", build, tests)
	}
}
