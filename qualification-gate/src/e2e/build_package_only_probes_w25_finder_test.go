package e2e_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// An ordinary build does not need package admission. Packaging still rejects
// a raw tree; for an explicit commit it reuses Git's successful ^{commit}
// proof instead of asking again. Trace real Git invocation boundaries.
func TestBuildDoesNotRunPackageOnlyCommitProbe(t *testing.T) {
	j := newJourney(t)
	j.plan(planOf(nil, space("app", map[string]any{
		"build":   []any{makes(stepCmd("made", "bin", "built"), "bin")},
		"tests":   []string{j.note("tested")},
		"package": []any{makes(stepCmd("made", "archive", "packed"), "archive")},
	})))
	sha := j.commit("selected fixture")
	tree := j.git("rev-parse", sha+"^{tree}")
	for _, tc := range []struct {
		name, route, revision string
		probe                 bool
	}{
		{"ordinary", "build", sha, false},
		{"explicit committed package", "package", sha, false},
		{"raw tree is not a release", "package", tree, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace := filepath.Join(t.TempDir(), "git.jsonl")
			j.env["GIT_TRACE2_EVENT"] = trace
			defer delete(j.env, "GIT_TRACE2_EVENT")
			args := []string{"build", "--commit", tc.revision, "--workspace", "app", "--to", tc.route}
			if tc.probe {
				code, doc := gateJSON(t, j.envBox, append(args, "--json")...)
				if why, _ := doc["error"].(string); code != 2 || !strings.Contains(why, "commit them first") {
					t.Fatalf("raw tree was not refused at package admission: %d %v", code, doc)
				}
			} else {
				j.ask(0, args...)
			}
			probes := ciPreflightGitProbes(t, trace)
			if got := slices.Contains(probes, "commit type"); got != tc.probe {
				t.Fatalf("%s commit-type probe = %v; want %v (%v)", tc.name, got, tc.probe, probes)
			}
		})
	}
}
