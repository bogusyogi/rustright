package main

import "testing"

func TestKeepEarlierRejectsDuplicateRosterWithoutDroppingIndependentDonor(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		t.Run(either(duplicate, "duplicate Alpha only", "both donors complete"), func(t *testing.T) {
			r, _, _ := donorFinderFixture(t)
			r.cfg.Workspaces = append(r.cfg.Workspaces, Workspace{ID: "gamma", Tests: []Step{{Cmd: "test-gamma"}}})
			alpha, beta, gamma := r.cfg.workspace("alpha"), r.cfg.workspace("beta"), r.cfg.workspace("gamma")
			writeDonorFinderDocument(t, r, "preflight", M{"schema": "rustright.preflight/1", "commit": r.sha, "tree": r.tree,
				"status": "pass", "named": []string{alpha.ID, beta.ID, gamma.ID}})
			r.preflightReceipt = readText(resultFile(r.rkey, r.tree, "preflight"))
			r.preflightDigest = sha256Hex([]byte(r.preflightReceipt))
			earlier := []*Workspace{alpha, gamma}
			results := donorFinderPassingResult(alpha)
			results[gamma.ID] = donorFinderPassingResult(gamma)[gamma.ID]
			priorBuild, priorTest := r.buildDoc(earlier, results), r.testDoc(earlier, results)
			writeDonorFinderDocument(t, r, "build", priorBuild)
			priorTest["build_digest"] = resultDigest(r.rkey, r.tree, "build")
			if duplicate {
				rows := priorTest["outcomes"].([]M)
				priorTest["outcomes"] = append(rows, rows[0])
			}
			writeDonorFinderDocument(t, r, "test", priorTest)
			current := []*Workspace{beta}
			proof := donorFinderPassingResult(beta)
			build, test := r.buildDoc(current, proof), r.testDoc(current, proof)
			r.keepEarlier(build, test)
			spaces, rows := build["workspaces"].(M), objs(test["outcomes"])
			count := either(duplicate, 2, 3)
			if (spaces[alpha.ID] == nil) != duplicate || spaces[gamma.ID] == nil || len(rows) != count ||
				str(rows[0], "workspace") != beta.ID || str(rows[count-1], "workspace") != gamma.ID ||
				test["counts"].(M)["pass"] != count || test["status"] != "pass" {
				t.Fatalf("invalid independent roster projection: %v %v", spaces, test)
			}
		})
	}
}
