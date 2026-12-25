package main

import "testing"

// Upgrading Gate does not turn an intact pre-run-ID receipt into eligible
// unnamed-workspace evidence. The legacy workspace must qualify again, after
// which the current, digest-linked pair may carry it at the same commit.
func TestKeepEarlierReceiptMigration(t *testing.T) {
	for _, legacy := range []bool{true, false} {
		t.Run(either(legacy, "released receipt shape", "run-bound receipt shape"), func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			const prior, requested = "previous", "requested"
			r := stageRun{
				rkey: "migration", sha: "unchanged-commit", tree: "unchanged-tree",
				cfg: &Config{Workspaces: []Workspace{{ID: prior}, {ID: requested}}},
			}
			store := func(kind string, receipt M) {
				t.Helper()
				if err := writeJSON(resultFile(r.rkey, r.tree, kind), receipt); err != nil {
					t.Fatal(err)
				}
			}
			store("preflight", M{"commit": r.sha, "tree": r.tree, "status": "pass"})
			donor := M{
				"schema": "rustright.build/1", "commit": r.sha, "tree": r.tree, "status": "pass",
				"preflight_digest": resultDigest(r.rkey, r.tree, "preflight"),
				"workspaces":       M{prior: M{"status": "pass"}},
			}
			if !legacy {
				donor["run_id"] = newID()
			}
			store("build", donor)
			// The digest is recomputed even for the legacy receipt: rejection
			// must be due to missing run identity, not a stale digest.
			store("test", M{
				"schema": "rustright.test/1", "commit": r.sha, "tree": r.tree, "status": "pass",
				"build_digest": resultDigest(r.rkey, r.tree, "build"),
				"outcomes":     []M{{"workspace": prior, "status": "pass"}},
			})
			build := M{"status": "pass", "workspaces": M{requested: M{"status": "pass"}}}
			test := M{"status": "pass", "outcomes": []M{{"workspace": requested, "status": "pass"}}}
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
