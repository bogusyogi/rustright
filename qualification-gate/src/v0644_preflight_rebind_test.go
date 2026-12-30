package main

import (
	"testing"
)

// TestPreflightRebindAfterIdenticalTreeRebase proves the BLOCKER 2 fix: when a branch commit A is
// rebased to main commit B and the git tree is identical, a preflight.json stored with
// "commit": A must NOT satisfy preflightPassed for commit B, even though the tree matches.
// After the receipt is updated to "commit": B it must pass (uses the same Class A fixture
// pattern as TestStoredPreflightAdmitsOnlyCurrentReceiptSchema).
func TestPreflightRebindAfterIdenticalTreeRebase(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ws := Workspace{ID: "app"}
	shaA := "aaaa0000aaaa0000aaaa0000aaaa0000aaaa0000"
	shaB := "bbbb1111bbbb1111bbbb1111bbbb1111bbbb1111"
	tree := "tttttttttttttttttttttttttttttttttttttttt"
	rkey := "rebind-fixture"

	run := &stageRun{
		repo:  t.TempDir(),
		rkey:  rkey,
		tree:  tree,
		sha:   shaA,
		cfg:   &Config{Workspaces: []Workspace{ws}, Checks: []Check{{ID: "synthetic-check", Cmd: "never invoked"}}},
		named: []string{ws.ID},
	}

	// Seed a Class A cache pass for shaA so the receipt for A would otherwise be accepted.
	plan, err := planChecks(run.repo, shaA, run.cfg, run.named, false)
	if err != nil || len(plan) != 1 {
		t.Fatalf("expected one plan item, got %v: %v", plan, err)
	}
	cachePut(plan[0].key, "check", "synthetic-check", shaA, "", 0, "")

	// Store a valid preflight receipt for commit A under the shared tree.
	docA := M{
		"schema": "rustright.preflight/1",
		"commit": shaA,
		"tree":   tree,
		"status": "pass",
		"named":  []string{ws.ID},
		"checks": []M{{"id": "synthetic-check", "status": "pass", "cached": true, "reason": "", "seconds": 0, "log": ""}},
		"counts": M{"pass": 1, "fail": 0, "total": 1},
	}
	if err := writeJSON(resultFile(rkey, tree, "preflight"), docA); err != nil {
		t.Fatal(err)
	}

	// preflightPassed for commit A must pass (baseline sanity check).
	if !run.preflightPassed() {
		t.Fatal("stored receipt for commitA should pass preflightPassed for commitA")
	}

	// Seed Class A for shaB too — same check key because same repo/cfg.
	planB, err := planChecks(run.repo, shaB, run.cfg, run.named, false)
	if err != nil || len(planB) != 1 {
		t.Fatalf("expected one plan item for shaB, got %v: %v", planB, err)
	}
	cachePut(planB[0].key, "check", "synthetic-check", shaB, "", 0, "")

	// Now switch to commit B with the same tree: preflightPassed must return false.
	runB := &stageRun{
		repo:  run.repo,
		rkey:  rkey,
		tree:  tree,
		sha:   shaB,
		cfg:   run.cfg,
		named: []string{ws.ID},
	}
	if runB.preflightPassed() {
		t.Fatal("stale-commit bug: preflightPassed returned true for commitB using a receipt stored for commitA with the same tree")
	}

	// Rewrite the receipt with commit: B (what runPreflight does after a rebase).
	docB := M{
		"schema": "rustright.preflight/1",
		"commit": shaB,
		"tree":   tree,
		"status": "pass",
		"named":  []string{ws.ID},
		"checks": []M{{"id": "synthetic-check", "status": "pass", "cached": true, "reason": "", "seconds": 0, "log": ""}},
		"counts": M{"pass": 1, "fail": 0, "total": 1},
	}
	if err := writeJSON(resultFile(rkey, tree, "preflight"), docB); err != nil {
		t.Fatal(err)
	}
	runB.preflightDigest, runB.preflightReceipt = "", ""
	if !runB.preflightPassed() {
		t.Fatal("preflightPassed returned false for commitB after receipt was rebound to commit: B")
	}
}
