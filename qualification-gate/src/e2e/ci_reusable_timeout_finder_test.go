package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCIAdmissionRequiresBoundedNativeJobsInCommittedReusableWorkflow(t *testing.T) {
	const caller = `run-name: ci ${{ inputs.request_id }}
on:
  workflow_dispatch:
    inputs:
      expected_sha:
        required: true
        type: string
      expected_tree:
        required: true
        type: string
      request_id:
        required: true
        type: string
jobs:
  call:
    uses: ./.github/workflows/child.yml
`
	const child = `on:
  workflow_call:
jobs:
  native-verification:
    runs-on: ubuntu-latest
%s    steps:
      - run: echo qualification
`
	for _, c := range []struct {
		name, timeout, reason string
		dispatch              bool
	}{
		{"missing_limit", "", "timeout-minutes", false},
		{"over_an_hour", "    timeout-minutes: 61\n", "timeout-minutes", false},
		{"an_hour", "    timeout-minutes: 60\n", "", true},
		{"cycle", "", "cycle", false},
		{"missing_child", "", "not in this commit", false},
		{"transitive_over_an_hour", "    timeout-minutes: 61\n", "timeout-minutes", false},
		{"transitive_an_hour", "    timeout-minutes: 60\n", "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			j := newJourney(t)
			gh, callLog := j.installMockGH()
			j.git("remote", "add", "origin", "https://github.com/example/app.git")
			j.write("src.txt", "fixture\n")
			j.writeConfig(map[string]any{
				"checks": []map[string]any{check("class-a", j.note("class-a"))},
				"workspaces": []map[string]any{space("ws", map[string]any{
					"build": []string{stepCmd("pass")}, "tests": []string{stepCmd("pass")},
				})},
				"ci": map[string]any{"workflow": "ci.yml"},
			})
			j.write(".github/workflows/ci.yml", caller)
			switch c.name {
			case "cycle":
				j.write(".github/workflows/child.yml", "on:\n  workflow_call:\njobs:\n  circle:\n    uses: ./.github/workflows/child.yml\n")
			case "missing_child":
				// The caller names a workflow that is absent from the commit.
			case "transitive_over_an_hour", "transitive_an_hour":
				j.write(".github/workflows/child.yml", "on:\n  workflow_call:\njobs:\n  next:\n    uses: ./.github/workflows/leaf.yml\n")
				j.write(".github/workflows/leaf.yml", fmt.Sprintf(child, c.timeout))
			default:
				j.write(".github/workflows/child.yml", fmt.Sprintf(child, c.timeout))
			}
			sha := j.commit("manual workflow calling a native reusable job")
			if err := os.WriteFile(filepath.Join(gh, "gh-run"), []byte("completed "+sha+" success\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			code, doc := gateJSON(t, j.envBox, "remote", "--json")
			sent := strings.Count(readOr(callLog), "/dispatches")
			if c.dispatch {
				if code != 0 || doc["status"] != "pass" || sent != 1 || j.noted() != "class-a" {
					t.Fatalf("a genuinely bounded delegated native job should qualify: exit=%d doc=%v preflight=%q dispatches=%d", code, doc, j.noted(), sent)
				}
				return
			}
			why := fmt.Sprint(doc["error"])
			if code != 2 || doc["status"] != "refused" || !strings.Contains(why, "child.yml") ||
				!strings.Contains(why, c.reason) || sent != 0 || j.noted() != "" {
				t.Fatalf("refuse the child's bad native job limit before Class A or dispatch: exit=%d doc=%v preflight=%q dispatches=%d", code, doc, j.noted(), sent)
			}
		})
	}
}
