package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDonorDoesNotRelabelIndirectCommitReader(t *testing.T) {
	run, alpha, beta := donorFinderFixture(t)
	// Two commits have the very same file tree. The command is unchanged and
	// does not name GATE_COMMIT, but the script it runs receives that value
	// from the broker and checks which commit it is actually testing.
	alpha.Tests[0] = Step{Cmd: "node version.cjs", Reads: []string{"version.cjs"}}
	if err := os.WriteFile(filepath.Join(run.repo, "version.cjs"), []byte("if (!process.env.GATE_COMMIT) process.exit(1); console.log(process.env.GATE_COMMIT);\n"), 0600); err != nil {
		t.Fatal(err)
	}
	writeDonorFinderPair(t, run, alpha)
	results := donorFinderPassingResult(beta)
	build, tests := run.buildDoc([]*Workspace{beta}, results), run.testDoc([]*Workspace{beta}, results)
	run.keepEarlier(build, tests)
	if _, carried := build["workspaces"].(M)[alpha.ID]; !carried || len(objs(tests["outcomes"])) != 2 {
		t.Fatalf("same-commit donor must actually qualify before cross-commit refusal: %v %v", build, tests)
	}
	run.sha = "second-commit-same-tree"
	assertDonorFinderOmitted(t, run, alpha, beta)
}

func donorFinderFixture(t *testing.T) (*stageRun, *Workspace, *Workspace) {
	t.Helper()
	t.Setenv("GATE_HOME", t.TempDir())
	cfg := &Config{Workspaces: []Workspace{
		{ID: "alpha", Tests: []Step{{Cmd: "test-alpha"}}},
		{ID: "beta", Tests: []Step{{Cmd: "test-beta"}}},
	}}
	return &stageRun{repo: t.TempDir(), rkey: "repo", tree: "files", sha: "first-commit", cfg: cfg},
		&cfg.Workspaces[0], &cfg.Workspaces[1]
}

func setDonorFinderPreflight(t *testing.T, run *stageRun) {
	t.Helper()
	writeDonorFinderDocument(t, run, "preflight", M{
		"schema": "rustright.preflight/1", "commit": run.sha, "tree": run.tree,
		"status": "pass", "named": []string{"alpha", "beta"},
	})
	run.preflightReceipt = readText(resultFile(run.rkey, run.tree, "preflight"))
	run.preflightDigest = sha256Hex([]byte(run.preflightReceipt))
}

func writeDonorFinderPair(t *testing.T, run *stageRun, ws *Workspace) {
	t.Helper()
	setDonorFinderPreflight(t, run)
	results := donorFinderPassingResult(ws)
	writeDonorFinderDocument(t, run, "build", run.buildDoc([]*Workspace{ws}, results))
	test := run.testDoc([]*Workspace{ws}, results)
	test["build_digest"] = resultDigest(run.rkey, run.tree, "build")
	writeDonorFinderDocument(t, run, "test", test)
}

func writeDonorFinderDocument(t *testing.T, run *stageRun, kind string, doc M) {
	t.Helper()
	if err := writeJSON(resultFile(run.rkey, run.tree, kind), doc); err != nil {
		t.Fatal(err)
	}
}

func donorFinderPassingResult(ws *Workspace) map[string]M {
	return map[string]M{ws.ID: {"status": "pass", "steps": []M{{"name": "test:1", "status": "pass"}}}}
}

func assertDonorFinderOmitted(t *testing.T, run *stageRun, alpha, beta *Workspace) {
	t.Helper()
	results := donorFinderPassingResult(beta)
	build := run.buildDoc([]*Workspace{beta}, results)
	test := run.testDoc([]*Workspace{beta}, results)
	run.keepEarlier(build, test)
	if _, carried := build["workspaces"].(M)[alpha.ID]; carried {
		t.Error("carried a workspace without compatible donor provenance")
	}
	for _, row := range objs(test["outcomes"]) {
		if str(row, "workspace") == alpha.ID {
			t.Errorf("carried a test outcome without compatible donor provenance: %v", row)
		}
	}
}
