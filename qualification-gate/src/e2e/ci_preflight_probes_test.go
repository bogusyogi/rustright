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

// An uncommitted tree is refused before any workflow probe. A committed tree
// still reaches the workflow probe and refuses a missing workflow before Class A.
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
		probes             []string
	}{
		{"uncommitted", "edited\n", "commit them first", []string{"commit type"}},
		{"committed", "committed\n", "the CI workflow .github/workflows/ci.yml is not in this commit", []string{"workflow ref"}},
	} {
		j.step(tc.name, func(t *testing.T) {
			j.write("src.txt", tc.src)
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
		case event.Argv[3] == "cat-file" && event.Argv[4] == "-t":
			probes = append(probes, "commit type")
		case event.Argv[3] == "for-each-ref" && event.Argv[4] == "--points-at":
			probes = append(probes, "workflow ref")
		}
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	return probes
}
