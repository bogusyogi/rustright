package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHostedWorkflowMustExistOnDefaultBranchBeforeLocalWork(t *testing.T) {
	for _, route := range []string{"remote", "ci"} {
		for _, present := range []bool{true, false} {
			t.Run(route+map[bool]string{true: "/registered", false: "/feature-only"}[present], func(t *testing.T) {
				j := newJourney(t)
				gh, log := j.installMockGH()
				j.git("remote", "add", "origin", "https://github.com/example/app.git")
				j.write("src.txt", "default branch source\n")
				j.commit("base without workflow")
				j.git("switch", "-c", "feature")
				j.writeConfig(map[string]any{
					"checks": []map[string]any{check("ok", j.note("preflight"))},
					"workspaces": []map[string]any{space("app", map[string]any{
						"build": []string{j.note("build")}, "tests": []string{j.note("test")},
					})},
					"ci": map[string]any{"workflow": "ci.yml", "ref": "main"},
				})
				j.write(".github/workflows/ci.yml", startableWorkflow)
				feature := j.commit("workflow in the selected revision")
				j.git("update-ref", "refs/remotes/origin/feature", feature)
				answers := map[string]string{"gh-feature-head": feature, "gh-run": "completed " + feature + " success"}
				if !present {
					answers["gh-no-default-workflow"] = ""
				}
				for name, data := range answers {
					if err := os.WriteFile(filepath.Join(gh, name), []byte(data+"\n"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				args := []string{route, "--json"}
				if route == "ci" {
					args = append(args, "--workspace", "app")
				}
				code, doc := gateJSON(t, j.envBox, args...)
				calls := readOr(log)
				if !strings.Contains(calls, "/git/ref/heads/feature") {
					t.Fatalf("fixture did not select the live feature commit: %d %v\n%s", code, doc, calls)
				}
				if present {
					want := "preflight"
					if route == "ci" {
						want = "preflight,build,test"
					}
					if code != 0 || strings.Count(calls, "/dispatches") != 1 || j.noted() != want {
						t.Fatalf("available hosted workflow no longer runs: %d %v, ran %q\n%s", code, doc, j.noted(), calls)
					}
				} else if code != 2 || j.noted() != "" || !strings.Contains(calls, "/contents/.github/workflows/ci.yml") || strings.Contains(calls, "/dispatches") {
					t.Errorf("feature-only workflow was not rejected before work/dispatch: %d %v, ran %q\n%s", code, doc, j.noted(), calls)
				}
			})
		}
	}
}
