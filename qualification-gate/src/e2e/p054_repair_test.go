package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// P054 (26 December 2026): GitHub starts the run and answers 502; Gate finds that run by its request id and watches it, and sends no second run.
func TestP054(t *testing.T) {
	j := newJourney(t)
	gh, callLog := j.installMockGH()
	j.git("remote", "add", "origin", "https://github.com/example/app.git")
	j.write("src.txt", "x\n")
	j.writeConfig(map[string]any{"checks": []map[string]any{check("ok", stepCmd("pass"))},
		"workspaces": []map[string]any{space("ws", map[string]any{"build": []string{stepCmd("pass")}, "tests": []string{stepCmd("pass")}})}, "ci": map[string]any{"workflow": "ci.yml"}})
	j.write(".github/workflows/ci.yml", startableWorkflow)
	sha := j.commit("a project with CI")
	// The stand-in names its first started run 27100000001 and answers 502 for the dispatch that started it; the run completes with success.
	_ = os.WriteFile(filepath.Join(gh, "gh-run-27100000001"), []byte("completed "+sha+" success"), 0o644)
	_ = os.WriteFile(filepath.Join(gh, "gh-dispatch-started-502"), nil, 0o644)
	code, doc := gateJSON(t, j.envBox, "remote", "--json")
	if code != 0 || doc["status"] != "pass" {
		t.Errorf("a dispatch answered 502 whose run GitHub started: exit %d, %v", code, doc)
	}
	if sent := strings.Count(readOr(callLog), "/dispatches"); sent != 1 {
		t.Errorf("the commit was sent %d times, want once", sent)
	}
	if receipt := readResult(t, stageDir(t, j.envBox, sha), "ci-"+sha); receipt["workflow_run_id"] != float64(27100000001) {
		t.Errorf("the receipt names run %v, want 27100000001", receipt["workflow_run_id"])
	}
}
