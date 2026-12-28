package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A stale branch blocks Stage 4 before any local qualification work, even
// if GitHub still has the requested commit. A valid branch must still run it.
func TestGateProvesHostedBranchBeforeLocalQualification(t *testing.T) {
	for _, route := range []string{"remote", "ci"} {
		for _, live := range []string{"matches", "advanced", "missing"} {
			t.Run(route+"/"+live, func(t *testing.T) {
				j := newJourney(t)
				gh, log := j.installMockGH()
				j.env["GH_HOST"] = "enterprise.invalid"
				j.git("remote", "add", "origin", "https://github.com/example/app.git")
				j.write("src.txt", "selected source\n")
				j.writeConfig(map[string]any{
					"checks": []map[string]any{check("ok", j.note("preflight"))},
					"workspaces": []map[string]any{space("app", map[string]any{
						"build": []string{j.note("build")}, "tests": []string{j.note("test")},
					})},
					"ci": map[string]any{"workflow": "ci.yml", "ref": "main"},
				})
				j.write(".github/workflows/ci.yml", startableWorkflow)
				requested := j.commit("requested")
				j.write("src.txt", "later source\n")
				newer := j.commit("later")
				j.git("checkout", "--detach", requested)
				j.git("update-ref", "refs/remotes/origin/main", requested)
				head := map[string]string{"matches": requested, "advanced": newer, "missing": "missing"}[live]
				for name, data := range map[string]string{"gh-main-head": head, "gh-run": "completed " + requested + " success"} {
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
				posts := strings.Count(calls, "/dispatches")
				for _, call := range strings.Split(strings.TrimSpace(calls), "\n") {
					if !strings.HasPrefix(call, "api ") || !strings.Contains(call, " --hostname github.com") {
						t.Errorf("public provider was not explicitly bound in mock call %q", call)
					}
				}
				if !strings.Contains(calls, "/git/ref/heads/main") {
					t.Fatalf("did not exercise live branch admission: %d %v\n%s", code, doc, calls)
				}
				if live == "matches" {
					want := "preflight"
					if route == "ci" {
						want = "preflight,build,test"
					}
					if code != 0 || posts != 1 || j.noted() != want || at(doc, "ci", "commit") != requested {
						t.Fatalf("matching branch lost qualification: %d %v, ran %q\n%s", code, doc, j.noted(), calls)
					}
				} else if code != 2 || j.noted() != "" || posts != 0 {
					t.Errorf("%s branch did not refuse before work: %d %v, ran %q\n%s", live, code, doc, j.noted(), calls)
				}
			})
		}
	}
}
