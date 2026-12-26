package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The repository visible at initial admission must still be the same one
// when the watcher dispatches the checked commit after local preflight.
func TestGateRefusesDispatchWhenOriginChangesAfterAdmission(t *testing.T) {
	for name, replacement := range map[string]string{"origin stayed put": "", "same repository spelling": "Example/Original", "different repository": "example/replacement"} {
		t.Run(name, func(t *testing.T) {
			j := newJourney(t)
			gh, callLog := j.installMockGH()
			const original = "example/original"
			j.git("remote", "add", "origin", "https://github.com/"+original+".git")
			j.write("src.txt", "fixture input\n")
			hold := j.held(filepath.Join(j.tmp, "hold-check"))
			j.writeConfig(map[string]any{
				"checks":     []map[string]any{check("hold", stepCmd("hold", hold))},
				"workspaces": []map[string]any{space("app", map[string]any{"build": []string{stepCmd("pass")}})},
				"ci":         map[string]any{"workflow": "ci.yml"},
			})
			j.write(".github/workflows/ci.yml", startableWorkflow)
			sha := j.commit("synthetic workflow fixture")
			for name, value := range map[string]string{"gh-run": "completed " + sha + " success", "gh-main-head": sha} {
				if err := os.WriteFile(filepath.Join(gh, name), []byte(value+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			going := j.start(j.repo, "remote", "--json")
			until(t, "the local check is running after admission", func() bool { return readOr(hold+".pid") != "" })
			if calls := readOr(callLog); !strings.Contains(calls, "repos/"+original+"/git/ref/heads/main") || strings.Contains(calls, "/dispatches") {
				t.Fatalf("hold did not occur between original admission and dispatch: %s", calls)
			}
			if replacement != "" {
				j.git("remote", "set-url", "origin", "https://github.com/"+replacement+".git")
			}
			letGo(t, hold)
			exit := going.ends()
			calls := readOr(callLog)
			if replacement == "" || strings.EqualFold(original, replacement) {
				if exit != 0 || strings.Count(calls, "repos/"+original+"/actions/workflows/ci.yml/dispatches") != 1 {
					t.Fatalf("stable origin control: exit %d, calls:\n%s\n%s%s", exit, calls, going.out(), going.err())
				}
				return
			}
			if !strings.Contains(calls, "repos/"+replacement+"/git/ref/heads/main") {
				t.Fatalf("no second branch/visibility check of the changed origin: %s\n%s%s", calls, going.out(), going.err())
			}
			if exit != 2 || strings.Contains(calls, "/dispatches") {
				t.Errorf("origin drift should refuse without dispatch: exit %d, calls:\n%s\n%s%s", exit, calls, going.out(), going.err())
			}
		})
	}
}
