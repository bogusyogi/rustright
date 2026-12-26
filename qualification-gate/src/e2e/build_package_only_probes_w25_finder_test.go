package e2e_test

import (
	"path/filepath"
	"slices"
	"testing"
)

// The ordinary selected build does not need package commit admission. Trace
// actual Git launches (not mocks) and use packaging as the positive control.
func TestBuildDoesNotRunPackageOnlyCommitProbe(t *testing.T) {
	j := newJourney(t)
	j.plan(planOf(nil, space("app", map[string]any{
		"build":   []any{makes(stepCmd("made", "bin", "built"), "bin")},
		"tests":   []string{j.note("tested")},
		"package": []any{makes(stepCmd("made", "archive", "packed"), "archive")},
	})))
	sha := j.commit("selected fixture")
	for _, tc := range []struct {
		route string
		probe bool
	}{
		{"build", false}, {"package", true},
	} {
		t.Run(tc.route, func(t *testing.T) {
			trace := filepath.Join(t.TempDir(), "git.jsonl")
			j.env["GIT_TRACE2_EVENT"] = trace
			defer delete(j.env, "GIT_TRACE2_EVENT")
			j.ask(0, "build", "--commit", sha, "--workspace", "app", "--to", tc.route)
			probes := ciPreflightGitProbes(t, trace)
			if got := slices.Contains(probes, "commit type"); got != tc.probe {
				t.Fatalf("%s commit-type probe = %v; want %v (%v)", tc.route, got, tc.probe, probes)
			}
		})
	}
}
