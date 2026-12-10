package main

import "testing"

func TestIncompleteTestingMarkersHoldTheirLaneWithoutFabricatingResults(t *testing.T) {
	for _, id := range []string{"lane-owner", "mismatched-id"} {
		t.Run(id, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			ensureHome()
			const laneOwner = "lane-owner"
			const ready = "ready"
			marker := M{"id": id}
			if id != laneOwner {
				marker["repo_key"], marker["workspace"] = "repo", "app"
			}
			if err := writeJSON(testingPath(laneOwner), marker); err != nil {
				t.Fatal(err)
			}
			queue := p("queue", ready+".json")
			if err := writeJSON(queue, M{"id": ready, "repo": "fixture", "repo_key": "repo",
				"commit": "fixture", "workspace": "other", "to": "build"}); err != nil {
				t.Fatal(err)
			}
			if got := nextJob(nil); got != "" {
				t.Fatalf("admitted %q while a testing marker lacked a verified identity", got)
			}
			if !exists(testingPath(laneOwner)) || exists(p("jobs", id, "result.json")) {
				t.Fatal("incomplete evidence was discarded or converted into a terminal result")
			}
			if err := writeJSON(testingPath(laneOwner), M{"id": laneOwner,
				"repo_key": "repo", "workspace": "app"}); err != nil {
				t.Fatal(err)
			}
			if got := nextJob(nil); got != queue {
				t.Fatalf("independent work did not resume after marker recovery: %q", got)
			}
		})
	}
}
