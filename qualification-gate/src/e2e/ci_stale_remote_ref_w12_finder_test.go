package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A locally remembered origin branch and the continued existence of a commit
// do not show that GitHub would dispatch the selected commit.
func TestGateDoesNotDispatchStaleOrMissingUpstreamBranch(t *testing.T) {
	for _, state := range []string{"matches", "advanced", "missing"} {
		t.Run(state, func(t *testing.T) {
			j := newJourney(t)
			gh, log := j.installMockGH()
			j.git("remote", "add", "origin", "https://github.com/example/app.git")
			j.write("src.txt", "requested\n")
			j.writeConfig(map[string]any{
				"checks":     []map[string]any{check("ok", stepCmd("pass"))},
				"workspaces": []map[string]any{space("app", map[string]any{"build": []string{stepCmd("pass")}})},
				"ci":         map[string]any{"workflow": "ci.yml", "ref": "main"},
			})
			j.write(".github/workflows/ci.yml", startableWorkflow)
			requested := j.commit("selected commit")
			j.write("src.txt", "newer upstream contents\n")
			newer := j.commit("next commit")
			j.git("checkout", "--detach", requested)
			j.git("update-ref", "refs/remotes/origin/main", requested)

			head := requested
			if state == "advanced" {
				head = newer
			} else if state == "missing" {
				head = "missing"
			}
			for file, value := range map[string]string{"gh-main-head": head, "gh-run": "completed " + head + " success"} {
				if err := os.WriteFile(filepath.Join(gh, file), []byte(value+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			code, result := gateJSON(t, j.envBox, "remote", "--json")
			calls := readOr(log)
			if !strings.Contains(calls, "repos/example/app/git/ref/heads/main") || state != "matches" && !strings.Contains(calls, "repos/example/app/commits/"+requested) {
				t.Fatalf("fixture did not check the branch and distinguish commit existence on refusal: %s", calls)
			}
			if state == "matches" {
				if code != 0 || at(result, "ci", "commit") != requested || strings.Count(calls, "/dispatches") != 1 {
					t.Fatalf("matching upstream branch must dispatch exactly once: exit=%d reply=%v calls=%s", code, result, calls)
				}
				return
			}
			if code != 2 || strings.Contains(calls, "/dispatches") || strings.Contains(calls, "/actions/runs/") {
				t.Fatalf("%s upstream branch must refuse before POST, not discover the wrong revision in the watcher: exit=%d reply=%v calls=%s", state, code, result, calls)
			}
		})
	}
}
