package e2e_test

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// An uncommitted tree is refused before any workflow probe. Admission checks
// the committed tree for the workflow before Class A; it reads a present
// workflow by commit but does not resolve the dispatch ref on any refusal.
func TestCIPreflightOnlyProbesWorkflowForACommit(t *testing.T) {
	j := newJourney(t)
	_, ghCalls := j.installMockGH()
	j.git("remote", "add", "origin", "https://github.com/example/app.git")
	j.write("src.txt", "committed\n")
	cfg := planOf([]map[string]any{check("ok", j.note("preflight"))}, space("ws", map[string]any{"build": []string{j.note("build")}}))
	cfg["ci"] = map[string]any{"workflow": "ci.yml"}
	j.write(".gate.toml", planTOML(t, cfg)) // writeConfig would create a workflow
	j.commit("project with CI configured but no workflow")

	for _, tc := range []struct {
		name, src, refusal string
		hasWorkflow        bool
		probes             []string
	}{
		{"uncommitted", "edited\n", "commit them first", false, []string{"commit type"}},
		{"committed_missing", "committed\n", "the CI workflow .github/workflows/ci.yml is not in this commit", false, nil},
		{"committed_invalid", "committed\n", "its run-name does not carry", true, []string{"workflow contents"}},
	} {
		j.step(tc.name, func(t *testing.T) {
			j.write("src.txt", tc.src)
			if tc.hasWorkflow {
				j.write(".github/workflows/ci.yml", "name: no request ID\n")
				j.commit("present workflow that cannot be dispatched")
			}
			for _, args := range [][]string{{"remote", "--json"}, {"ci", "--workspace", "ws", "--json"}} {
				trace := filepath.Join(t.TempDir(), "git-trace.jsonl")
				j.env["GIT_TRACE2_EVENT"] = trace
				code, doc := gateJSON(t, j.envBox, args...)
				if why, _ := doc["error"].(string); code != 2 || doc["status"] != "refused" || !strings.Contains(why, tc.refusal) {
					t.Errorf("gate %v: exit %d, %v; want refusal containing %q", args, code, doc, tc.refusal)
				}
				if got := ciPreflightGitProbes(t, trace); !slices.Equal(got, tc.probes) {
					t.Errorf("gate %v used Git probes %v; want %v", args, got, tc.probes)
				}
			}
			if j.noted() != "" || readOr(ghCalls) != "" {
				t.Errorf("refusal ran a check or contacted GitHub: ledger %q, gh %q", j.noted(), readOr(ghCalls))
			}
		})
	}
}

func ciPreflightGitProbes(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var probes []string
	scan := bufio.NewScanner(strings.NewReader(string(raw)))
	for scan.Scan() {
		var event struct {
			Event string   `json:"event"`
			Argv  []string `json:"argv"`
		}
		if err := json.Unmarshal(scan.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		if event.Event != "start" || len(event.Argv) < 5 {
			continue
		}
		switch {
		case event.Argv[3] == "worktree" && event.Argv[4] == "list":
			probes = append(probes, "native worktree list")
		case event.Argv[3] == "cat-file" && event.Argv[4] == "-t":
			probes = append(probes, "commit type")
		case event.Argv[3] == "show" && strings.HasSuffix(event.Argv[4], ":.github/workflows/ci.yml"):
			probes = append(probes, "workflow contents")
		case event.Argv[3] == "for-each-ref" && event.Argv[4] == "--points-at":
			probes = append(probes, "workflow ref")
		}
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	return probes
}
