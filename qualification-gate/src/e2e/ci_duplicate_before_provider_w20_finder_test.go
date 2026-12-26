package e2e_test

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHostedDuplicateRefusesBeforeAnyProviderRequest(t *testing.T) {
	for _, route := range []string{"remote", "ci"} {
		t.Run(route, func(t *testing.T) {
			j := newJourney(t)
			// Share the real fixture's repository and Gate home, not its
			// mutex, process counters, environment map or provider executable.
			duplicate := &envBox{t: j.t, tmp: filepath.Join(j.tmp, "duplicate-provider"), home: j.home, cargoHome: j.cargoHome,
				repo: j.repo, ledger: j.ledger, bin: j.bin, env: maps.Clone(j.env)}
			firstGH, firstCalls := j.installMockGH()
			secondGH, secondCalls := duplicate.installMockGH()
			j.git("remote", "add", "origin", "https://github.com/example/app.git")
			j.write("src.txt", "source\n")
			j.writeConfig(map[string]any{
				"checks": []map[string]any{check("ok", j.note("preflight"))},
				"workspaces": []map[string]any{space("app", map[string]any{
					"build": []string{j.note("build")}, "tests": []string{j.note("test")},
				})},
				"ci": map[string]any{"workflow": "ci.yml", "ref": "main"},
			})
			j.write(".github/workflows/ci.yml", startableWorkflow)
			sha := j.commit("one live hosted candidate")
			give := func(name, value string) {
				t.Helper()
				tmp := name + ".new"
				if err := os.WriteFile(tmp, []byte(value+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				until(t, "the fake provider update is visible", func() bool { return os.Rename(tmp, name) == nil })
			}
			for _, gh := range []string{firstGH, secondGH} {
				give(filepath.Join(gh, "gh-main-head"), sha)
			}
			give(filepath.Join(firstGH, "gh-run"), "in_progress "+sha)
			give(filepath.Join(secondGH, "gh-run"), "completed "+sha+" success")
			args := []string{route, "--json"}
			if route == "ci" {
				args = append(args, "--workspace", "app")
			}
			going := j.start(j.repo, args...)
			going.reaches("first request reaches the hosted watcher", func() bool {
				return strings.Contains(readOr(firstCalls), "/actions/runs/27100000001")
			})

			code, reply := gateJSON(t, duplicate, args...)
			calls := readOr(secondCalls)
			why, _ := reply["error"].(string)
			if code != 2 || !strings.Contains(why, "same-build") || calls != "" {
				t.Errorf("known duplicate reached the provider or did not name the existing run: %d %v\n%s", code, reply, calls)
			}

			give(filepath.Join(firstGH, "gh-run"), "completed "+sha+" success")
			going.passes("the original request")
			flag := filepath.Join(secondGH, "gh-private")
			give(flag, "private")
			code, reply = gateJSON(t, duplicate, args...)
			why, _ = reply["error"].(string)
			if code != 2 || !strings.Contains(why, "private repository") || !strings.Contains(readOr(secondCalls), "--jq .private") {
				t.Fatalf("after the original ended, provider refusal should be reachable: %d %v", code, reply)
			}
			if err := os.Remove(flag); err != nil {
				t.Fatal(err)
			}
			code, reply = gateJSON(t, duplicate, args...)
			if after := readOr(secondCalls); code != 0 || at(reply, "ci", "commit") != sha || strings.Count(after, "/dispatches") != 1 {
				t.Fatalf("the same scope should become admissible when the original ends: %d %v\n%s", code, reply, after)
			}
		})
	}
}
