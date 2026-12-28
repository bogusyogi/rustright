package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJourneyWatchedCompletionRequiresAConclusion(t *testing.T) {
	for _, c := range []struct {
		name, conclusion, why string
		wrongCommit, warning  bool
	}{
		{name: "exact_commit_without_conclusion", why: "no conclusion"},
		{name: "exact_commit_with_stderr_but_no_conclusion", why: "no conclusion", warning: true},
		{name: "exact_commit_with_success_and_stderr", conclusion: "success", warning: true},
		{name: "wrong_commit_without_conclusion", why: "it says nothing about this commit", wrongCommit: true},
		{name: "wrong_commit_with_success", conclusion: "success", why: "it says nothing about this commit", wrongCommit: true},
		{name: "exact_commit_with_success", conclusion: "success"},
	} {
		t.Run(c.name, func(t *testing.T) {
			j := newJourney(t)
			gh, callLog := j.installMockGH()
			j.git("remote", "add", "origin", "https://github.com/example/app.git")
			j.write("src.txt", "x\n")
			j.writeConfig(map[string]any{"checks": []map[string]any{check("ok", stepCmd("pass"))},
				"workspaces": []map[string]any{space("ws", map[string]any{"build": []string{stepCmd("pass")}, "tests": []string{stepCmd("pass")}})},
				"ci":         map[string]any{"workflow": "ci.yml"}})
			j.write(".github/workflows/ci.yml", startableWorkflow)
			sha := j.commit("a project with CI")
			reported := sha
			if c.wrongCommit {
				reported = strings.Repeat("a", 40)
			}
			if err := os.WriteFile(filepath.Join(gh, "gh-run"), []byte("completed "+reported+" "+c.conclusion+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			if c.warning {
				if err := os.WriteFile(filepath.Join(gh, "gh-run-stderr"), []byte("warning: local CLI diagnostic\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			code, doc := gateJSON(t, j.envBox, "remote", "--json")
			const id = 27100000001
			const url = "https://github.com/example/app/actions/runs/27100000001"
			if at(doc, "ci", "workflow_run_id") != float64(id) || at(doc, "ci", "url") != url {
				t.Errorf("the watched run lost its identity: %v", doc)
			}
			if calls := readOr(callLog); strings.Count(calls, "/dispatches") != 1 || strings.Count(calls, "/actions/runs/") != 1 {
				t.Errorf("expected one mock dispatch and one watch read: %s", calls)
			}
			dir, name := stageDir(t, j.envBox, sha), "ci-"+sha
			if c.why != "" {
				why := fmt.Sprint(at(doc, "ci", "error"))
				if code != 2 || doc["status"] != "refused" || at(doc, "ci", "status") != "refused" || !strings.Contains(why, c.why) {
					t.Errorf("expected a clean refusal about %q, got exit %d: %v", c.why, code, doc)
				}
				if c.wrongCommit && (!strings.Contains(why, reported) || !strings.Contains(why, sha)) {
					t.Errorf("the wrong-commit refusal must name both commits: %s", why)
				}
				if _, err := os.Stat(filepath.Join(dir, name+".json")); !os.IsNotExist(err) {
					t.Errorf("expected no CI receipt after refusal, stat returned %v", err)
				}
				return
			}
			if code != 0 || doc["status"] != "pass" || at(doc, "ci", "conclusion") != "success" {
				t.Errorf("expected exact-commit success, got exit %d: %v", code, doc)
			}
			if receipt := readResult(t, dir, name); receipt["schema"] != "rustright.ci/1" || receipt["status"] != "completed" ||
				receipt["commit"] != sha || receipt["conclusion"] != "success" || receipt["workflow_run_id"] != float64(id) || receipt["url"] != url {
				t.Errorf("unexpected CI receipt: %v", receipt)
			}
		})
	}
}
