package main

import "testing"

func TestBuildReceiptKeepsAdmittedPreflightDigestAfterReplacement(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ws := Workspace{ID: "alpha"}
	repo := newRepo(t)
	repo.write("README.md", "receipt fixture\n")
	sha := repo.commit()
	run := &stageRun{
		repo: repo.dir, rkey: "repo", tree: repo.git("rev-parse", "HEAD^{tree}"), sha: sha,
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

// This seeds one planner cache identity, not a release verdict. Even when
// independent Class A passes, an unknown admission envelope cannot become
// the preflight_digest of a build or hosted dispatch.
func TestStoredPreflightAdmitsOnlyCurrentReceiptSchema(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	ws := Workspace{ID: "alpha"}
	run := &stageRun{
		repo: t.TempDir(), rkey: "repo", tree: "files", sha: "first-commit",
		cfg:   &Config{Workspaces: []Workspace{ws}, Checks: []Check{{ID: "synthetic-check", Cmd: "never invoked here"}}},
		named: []string{ws.ID}, asked: []string{ws.ID},
	}
	plan, err := planChecks(run.repo, run.sha, run.cfg, run.named, false)
	if err != nil || len(plan) != 1 {
		t.Fatalf("one cache identity expected, got %v: %v", plan, err)
	}
	cachePut(plan[0].key, "check", "synthetic-check", run.sha, "", 0, "")
	if !classAPassed(run.repo, run.sha, run.cfg, run.named, false) {
		t.Fatal("fixture must have an independent Class A cache pass")
	}

	path := resultFile(run.rkey, run.tree, "preflight")
	for _, schema := range []string{"rustright.preflight/1", "rustright.preflight/0", ""} {
		doc := M{"schema": schema, "commit": run.sha, "tree": run.tree, "trunk": "", "status": "pass",
			"named": run.named, "checks": []M{{"id": "synthetic-check", "status": "pass", "cached": true,
				"reason": "", "seconds": 0, "log": ""}}, "counts": M{"pass": 1, "fail": 0, "total": 1}}
		if err := writeJSON(path, doc); err != nil {
			t.Fatal(err)
		}
		run.preflightDigest, run.preflightReceipt = "", ""
		got := run.preflightPassed()
		if schema == "rustright.preflight/1" {
			if !got || run.preflightReceipt != readText(path) || run.preflightDigest != resultDigest(run.rkey, run.tree, "preflight") {
				t.Fatal("current receipt failed to preserve its exact bytes and digest")
			}
		} else if got || run.preflightDigest != "" || run.preflightReceipt != "" {
			t.Errorf("unknown preflight schema %q was admitted despite independent cache being a separate proof", schema)
		}
	}
}
