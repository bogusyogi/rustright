package main

import "testing"

// Upgrading Gate does not turn an intact pre-run-ID receipt into eligible
// unnamed-workspace evidence. The legacy workspace must qualify again, after
// which the current, digest-linked pair may carry it at the same commit.
func TestKeepEarlierReceiptMigration(t *testing.T) {
	for _, legacy := range []bool{true, false} {
		t.Run(either(legacy, "missing released run identity", "run-bound receipt shape"), func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			const prior, requested = "previous", "requested"
			cfg := &Config{Workspaces: []Workspace{
				{ID: prior, Tests: []Step{{Cmd: "test-prior"}}},
				{ID: requested, Tests: []Step{{Cmd: "test-requested"}}},
			}}
			r := stageRun{rkey: "migration", sha: "unchanged-commit", tree: "unchanged-tree", cfg: cfg}
			store := func(kind string, receipt M) {
				t.Helper()
				if err := writeJSON(resultFile(r.rkey, r.tree, kind), receipt); err != nil {
					t.Fatal(err)
				}
			}
			preamble := M{"schema": "rustright.preflight/1", "commit": r.sha, "tree": r.tree, "status": "pass", "named": []string{prior, requested}}
			store("preflight", preamble)
			r.preflightReceipt = readText(resultFile(r.rkey, r.tree, "preflight"))
			r.preflightDigest = sha256Hex([]byte(r.preflightReceipt))
			produce := func(id string) (M, M) {
				results := map[string]M{id: {"status": "pass", "steps": []M{{"name": "test:1", "status": "pass", "key": id + "-inputs"}}}}
				selected := []*Workspace{cfg.workspace(id)}
				return r.buildDoc(selected, results), r.testDoc(selected, results)
			}
			donorBuild, donorTest := produce(prior)
			if legacy {
				delete(donorBuild, "run_id")
			}
			store("build", donorBuild)
			// Recompute the exact paired digest for both variants. The only
			// reason to reject the isolated legacy variant is missing run ID.
			donorTest["build_digest"] = resultDigest(r.rkey, r.tree, "build")
			if got := linkedTestsStatus(donorTest, r.tree, str(donorTest, "build_digest"), map[string]string{prior + "\x00test:1": prior + "-inputs"}); got != "pass" {
				t.Fatalf("fixture did not produce a valid named Stage 3 outcome: %v", donorTest)
			}
			store("test", donorTest)
			build, test := produce(requested)
			r.keepEarlier(build, test)

			spaces := build["workspaces"].(M)
			outcomes := objs(test["outcomes"])
			_, carried := spaces[prior]
			want := either(legacy, 1, 2)
			if carried == legacy || len(spaces) != want || len(outcomes) != want ||
				str(outcomes[0], "workspace") != requested || str(spaces[requested].(M), "status") != "pass" {
				t.Fatalf("unexpected migration: build=%v test=%v", build, test)
			}
			if !legacy && (str(outcomes[1], "workspace") != prior || str(outcomes[1], "status") != "pass") {
				t.Fatalf("current linked donor outcome did not carry: %v", outcomes)
			}
		})
	}
}
