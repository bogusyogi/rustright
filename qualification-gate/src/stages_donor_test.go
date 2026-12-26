package main

import "testing"

func TestKeepEarlierRequiresLinkedDonor(t *testing.T) {
	for _, tc := range []struct {
		name, commit, badSchema, malformedRow                  string
		torn, foreign, missing, unbound, stamped, schemaAbsent bool
	}{
		{name: "same commit", commit: "earlier"},
		{name: "same tree different commit", commit: "later"},
		{name: "same tree but commit-sensitive step", commit: "later", stamped: true},
		{name: "interrupted replacement", commit: "earlier", torn: true},
		{name: "different donor commits", commit: "earlier", foreign: true},
		{name: "test missing", commit: "earlier", missing: true},
		{name: "test not linked", commit: "earlier", unbound: true},
		{name: "future test schema", commit: "earlier", badSchema: "rustright.test/2"},
		{name: "untagged test schema", commit: "earlier", schemaAbsent: true},
		{name: "valid v1 donor mixed with a scalar row", commit: "earlier", malformedRow: "scalar"},
		{name: "valid v1 donor mixed with an unidentified row", commit: "earlier", malformedRow: "unidentified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			alpha := Workspace{ID: "alpha", Tests: []Step{{Cmd: "test-alpha"}}}
			if tc.stamped {
				alpha.Build = []Step{{Cmd: "print-version $GATE_COMMIT"}}
			}
			beta := Workspace{ID: "beta", Tests: []Step{{Cmd: "test-beta"}}}
			cfg := &Config{Workspaces: []Workspace{alpha, beta}}
			donor := stageRun{rkey: "repo", tree: "files", sha: "earlier", cfg: cfg}
			current := stageRun{rkey: donor.rkey, tree: donor.tree, sha: tc.commit, cfg: cfg}
			receipt := func(ws Workspace) map[string]M {
				return map[string]M{ws.ID: {"status": "pass", "steps": []M{{"name": "test:1", "status": "pass"}}}}
			}
			store := func(kind string, doc M) {
				t.Helper()
				if err := writeJSON(resultFile(donor.rkey, donor.tree, kind), doc); err != nil {
					t.Fatal(err)
				}
			}
			store("preflight", M{"schema": "rustright.preflight/1", "commit": donor.sha, "tree": donor.tree, "status": "pass", "named": []string{alpha.ID, beta.ID}})
			donor.preflightDigest = resultDigest(donor.rkey, donor.tree, "preflight")
			current.preflightDigest = donor.preflightDigest
			donorBuild, donorTest := donor.buildDoc([]*Workspace{&alpha}, receipt(alpha)), donor.testDoc([]*Workspace{&alpha}, receipt(alpha))
			store("build", donorBuild)
			donorTest["build_digest"] = resultDigest(donor.rkey, donor.tree, "build")
			if tc.torn {
				// Model an interruption between writes, even when both builds would otherwise produce identical documents.
				store("build", donor.buildDoc([]*Workspace{&alpha}, receipt(alpha)))
			}
			if tc.foreign {
				donorTest["commit"] = "unrelated"
			}
			if tc.unbound {
				delete(donorTest, "build_digest")
			}
			if tc.badSchema != "" {
				donorTest["schema"] = tc.badSchema
			} else if tc.schemaAbsent {
				delete(donorTest, "schema")
			}
			if tc.malformedRow != "" {
				real := donorTest["outcomes"].([]M)[0]
				donorTest["outcomes"] = []any{real, either[any](tc.malformedRow == "scalar", false, M{"status": "pass"})}
			}
			if !tc.missing {
				store("test", donorTest)
			}
			build, test := current.buildDoc([]*Workspace{&beta}, receipt(beta)), current.testDoc([]*Workspace{&beta}, receipt(beta))
			current.keepEarlier(build, test)
			// Merging unnamed rows must not relabel their commit provenance.
			// Standalone evidence or cache reuse for identical trees is governed
			// separately by the rules for that evidence; it is not a donor merge.
			want := tc.commit == donor.sha && !tc.torn && !tc.foreign && !tc.missing && !tc.unbound && tc.badSchema == "" && !tc.schemaAbsent && tc.malformedRow == ""
			_, carried := build["workspaces"].(M)[alpha.ID]
			if carried != want || len(objs(test["outcomes"])) != either(want, 2, 1) {
				t.Fatalf("carry = %v, want %v; outcomes = %v", carried, want, test["outcomes"])
			}
		})
	}
}

func TestKeepEarlierDoesNotPromoteIncompleteDonorWorkspaces(t *testing.T) {
	for _, tc := range []struct {
		name, flaw string
		noTests    bool
		wantCarry  bool
		wantCount  int
	}{
		{"complete donor", "", false, true, 2},
		{"properly declared no tests", "", true, true, 1},
		{"a complete record of an unrun test", "not-run", false, true, 2},
		{"missing required outcome", "missing", false, false, 1},
		{"duplicate required outcome", "duplicate", false, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, alpha, beta := donorFinderFixture(t)
			if tc.noTests {
				alpha.Tests = nil
			}
			results := donorFinderPassingResult(alpha)
			r.preflightDigest = "present-fixture-proof"
			donorBuild, donorTest := r.buildDoc([]*Workspace{alpha}, results), r.testDoc([]*Workspace{alpha}, results)
			writeDonorFinderDocument(t, r, "build", donorBuild)
			donorTest["build_digest"] = resultDigest(r.rkey, r.tree, "build")
			rows := donorTest["outcomes"].([]M)
			switch tc.flaw {
			case "missing":
				donorTest["outcomes"] = []M{}
			case "duplicate":
				donorTest["outcomes"] = append(rows, rows[0])
			case "not-run":
				rows[0]["status"] = "not-run"
			}
			writeDonorFinderDocument(t, r, "test", donorTest)
			newResults := donorFinderPassingResult(beta)
			build, tests := r.buildDoc([]*Workspace{beta}, newResults), r.testDoc([]*Workspace{beta}, newResults)
			r.keepEarlier(build, tests)
			if _, carried := build["workspaces"].(M)[alpha.ID]; carried != tc.wantCarry || len(objs(tests["outcomes"])) != tc.wantCount {
				t.Errorf("carry = %v want %v, emitted %v", carried, tc.wantCarry, tests)
			}
		})
	}
}
