package main

import "testing"

func TestBuildReceiptKeepsAdmittedPreflightDigestAfterReplacement(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ws := Workspace{ID: "alpha"}
	run := &stageRun{
		repo: t.TempDir(), rkey: "repo", tree: "files", sha: "first-commit",
		cfg:   &Config{Workspaces: []Workspace{ws}},
		named: []string{ws.ID}, asked: []string{ws.ID},
	}
	// Use the fresh production admission path with no external check commands.
	if pass, err := run.preflightInTurn(false); err != nil || !pass {
		t.Fatalf("fixture preflight not admitted: pass=%v err=%v", pass, err)
	}
	original := resultDigest(run.rkey, run.tree, "preflight")
	if original == "" {
		t.Fatal("admitted preflight has no receipt")
	}

	// Deterministically place a second writer between admission and build
	// receipt construction. The file is keyed by tree, not by this attempt.
	path := resultFile(run.rkey, run.tree, "preflight")
	if err := writeJSON(path, M{
		"schema": "rustright.preflight/1", "commit": run.sha, "tree": run.tree,
		"status": "fail", "named": []string{ws.ID},
	}); err != nil {
		t.Fatal(err)
	}
	if changed := resultDigest(run.rkey, run.tree, "preflight"); changed == "" || changed == original {
		t.Fatalf("preflight replacement not observed: %q", changed)
	}
	doc := run.buildDoc([]*Workspace{&ws}, map[string]M{ws.ID: {"status": "pass"}})
	if got := str(doc, "preflight_digest"); got != original {
		t.Fatalf("build linked the wrong preflight: got %q, admitted %q", got, original)
	}
}
