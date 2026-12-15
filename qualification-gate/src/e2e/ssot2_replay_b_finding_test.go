//go:build openfailure

// This file holds tests that FAIL at this commit, on purpose: each replays a recorded failure that still happens.
// They are compiled and run only with `-tags openfailure`, so the ordinary suite stays usable, and the failure
// tracker shows each one as failing until the gate is changed.

package e2e_test

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// FINDING L191: the engine records a workflow's critical path (bound_minutes) but does not refuse a workflow whose
// chain of jobs, each within 60 minutes, adds up to more than the 60 minutes one request may take (G16, RR-04). The
// register's observation is "an admitted critical path within the request policy". This test asks for what the
// register requires and fails today.
func TestL191AWorkflowWhoseChainOfJobLimitsPassesSixtyMinutesIsRefusedBeforeAnythingRuns(t *testing.T) {
	b := newBox(t)
	_, ghLog := b.installMockGH()
	b.write("app/a.txt", "1\n")
	b.git("remote", "add", "origin", "https://github.com/example/app.git")
	// plan 40 then build 40: each job is within 60 minutes, and the chain is 80.
	b.write(".github/workflows/ci.yml", ssotReplayBWorkflow("  plan:\n    runs-on: ubuntu-latest\n    timeout-minutes: 40\n    steps: []\n  build:\n    needs: [plan]\n    runs-on: ubuntu-latest\n    timeout-minutes: 40\n    steps: []\n"))
	b.writeConfig(map[string]any{
		"ci":         map[string]any{"workflow": "ci.yml"},
		"checks":     []map[string]any{{"id": "c1", "cmd": stepCmd("step", b.ledger, "c1", "app/a.txt", "0"), "reads": []string{"app"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("step", b.ledger, "main-b", "a.txt", "0")}}},
	})
	b.commit("a chain of two 40-minute jobs")
	code, reply := b.ciJSON("ci")
	raw, _ := os.ReadFile(ghLog)
	dispatches := strings.Count(string(raw), "/dispatches")
	if code == 0 || reply["final"] == "dispatched" || dispatches != 0 || !strings.Contains(fmt.Sprint(reply["error"]), "60") {
		t.Fatalf("a workflow whose critical path is 80 minutes was started: exit %d, reply %v, %d dispatches", code, reply, dispatches)
	}
}
