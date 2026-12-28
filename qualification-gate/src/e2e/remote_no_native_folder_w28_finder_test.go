package e2e_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The remote route performs Class A and observes hosted qualification, but
// never asks whether this worktree is allowed to compile locally.
func TestRemoteDoesNotProbeNativeCheckoutPolicy(t *testing.T) {
	j := newJourney(t)
	gh, log := j.installMockGH()
	j.git("remote", "add", "origin", "https://github.com/example/app.git")
	j.writeConfig(map[string]any{
		"checks": []map[string]any{check("ok", j.note("preflight"))},
		"workspaces": []map[string]any{space("app", map[string]any{
			"build": []string{j.note("build")}, "tests": []string{j.note("test")},
		})},
		"ci": map[string]any{"workflow": "ci.yml", "ref": "main"},
	})
	j.write(".github/workflows/ci.yml", startableWorkflow)
	sha := j.commit("selected fixture")
	j.git("update-ref", "refs/remotes/origin/main", sha)
	linked := filepath.Join(t.TempDir(), "linked")
	j.git("worktree", "add", "-q", "--detach", linked, sha)
	if err := os.WriteFile(filepath.Join(gh, "gh-run"), []byte("completed "+sha+" success\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, route := range []string{"ci", "remote"} {
		t.Run(route, func(t *testing.T) {
			trace := filepath.Join(t.TempDir(), "git.jsonl")
			j.env["GIT_TRACE2_EVENT"] = trace
			defer delete(j.env, "GIT_TRACE2_EVENT")
			args := []string{route, "--json"}
			if route == "ci" {
				args = append(args, "--workspace", "app")
			}
			code, doc := gateJSONIn(t, j.envBox, linked, args...)
			got := slices.Contains(ciPreflightGitProbes(t, trace), "native worktree list")
			if route == "ci" {
				why, _ := doc["error"].(string)
				if !got || code != 2 || !strings.Contains(why, "worktree:") || j.noted() != "" || readOr(log) != "" {
					t.Fatalf("local CI did not refuse the worktree before work: probe=%v exit=%d answer=%v", got, code, doc)
				}
			} else if got || code != 0 || j.noted() != "preflight" || strings.Count(readOr(log), "/dispatches") != 1 {
				t.Fatalf("remote used native checkout admission or failed fake hosted qualification: probe=%v exit=%d answer=%v", got, code, doc)
			}
		})
	}
}
