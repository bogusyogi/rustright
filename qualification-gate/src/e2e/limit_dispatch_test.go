package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A start GitHub limits with its secondary limit (a 403 that names the limit and a Retry-After) is waited out and sent again,
// as its reads are (stages.go); a 403 for want of a right is still a refusal at once (26 December 2026).
func limitedJourney(t *testing.T) (*journey, string, string, string) {
	t.Helper()
	j := newJourney(t)
	gh, callLog := j.installMockGH()
	j.git("remote", "add", "origin", "https://github.com/example/app.git")
	j.write("src.txt", "x\n")
	j.writeConfig(map[string]any{"checks": []map[string]any{check("ok", stepCmd("pass"))},
		"workspaces": []map[string]any{space("ws", map[string]any{"build": []string{stepCmd("pass")}, "tests": []string{stepCmd("pass")}})}, "ci": map[string]any{"workflow": "ci.yml"}})
	j.write(".github/workflows/ci.yml", startableWorkflow)
	sha := j.commit("a project with CI")
	return j, gh, callLog, sha
}

func TestDispatchWaitsOutASecondaryLimit(t *testing.T) {
	j, gh, callLog, sha := limitedJourney(t)
	_ = os.WriteFile(filepath.Join(gh, "gh-dispatch-limited-once"), nil, 0o644) // the first dispatch is limited, with a Retry-After of one second
	_ = os.WriteFile(filepath.Join(gh, "gh-run"), []byte("completed "+sha+" success\n"), 0o644)
	began := time.Now()
	code, doc := gateJSON(t, j.envBox, "remote", "--json")
	if dispatches := strings.Count(readOr(callLog), "/dispatches"); dispatches != 2 {
		t.Errorf("the dispatch was sent %d times: a limited dispatch is sent again once", dispatches)
	}
	if code != 0 || doc["status"] == "refused" {
		t.Errorf("a limit GitHub lifts was taken for a refusal: exit %d, %v", code, doc)
	}
	if elapsed := time.Since(began); elapsed < time.Second {
		t.Errorf("the Retry-After of one second was not waited: %s", elapsed)
	}
}

func TestDispatchRefusesAPermissionAtOnce(t *testing.T) {
	j, gh, callLog, _ := limitedJourney(t)
	_ = os.WriteFile(filepath.Join(gh, "gh-dispatch-403"), nil, 0o644) // a 403 for want of a right: no wait helps it
	code, doc := gateJSON(t, j.envBox, "remote", "--json")
	if code != 2 || doc["status"] != "refused" {
		t.Errorf("a permission refused by GitHub: exit %d, %v", code, doc)
	}
	if dispatches := strings.Count(readOr(callLog), "/dispatches"); dispatches != 1 {
		t.Errorf("the refused dispatch was sent %d times", dispatches)
	}
}
