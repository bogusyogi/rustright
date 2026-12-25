package e2e_test

import (
	"path/filepath"
	"testing"
)

func TestL176TestCannotChangeTheArtifactBeforeItIsPackaged(t *testing.T) {
	for _, tc := range []struct {
		name, testOutput string
		code             int
	}{
		{"separate test output", "test.txt", 0},
		{"test rewrites producer output", "artifact", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := newJourney(t)
			j.write("src.txt", "fixture input\n")
			target := filepath.Join(j.home, "builds", stageKey(t, j.envBox), "out", "app")
			j.plan(planOf(nil, space("app", map[string]any{
				"build":   []any{makes(stepCmd("made", "artifact", "aaaa"), "artifact")},
				"tests":   []string{j.note("tested") + " && " + stepCmd("made", tc.testOutput, "bbbb")},
				"package": []any{makes(j.note("packed")+" && "+stepCmd("made-from", "archive", filepath.Join(target, "artifact")), "archive")},
			})))
			j.commit("test and package a declared build artifact")
			code, stdout, stderr := j.gate("build", "--workspace", "app", "--to", "package")
			if tc.code == 0 {
				if code != 0 || j.noted() != "tested,packed" || readText(t, filepath.Join(target, "archive")) != "aaaa" {
					t.Fatalf("unmodified control did not package the producer output: exit %d, steps %s, %s%s", code, j.noted(), stdout, stderr)
				}
				return
			}
			if got := readText(t, filepath.Join(target, "artifact")); got != "bbbb" {
				t.Fatalf("test did not exercise the same-size rewrite: %q", got)
			}
			if code != tc.code || j.noted() != "tested" {
				t.Errorf("package should stop after a test rewrites the verified producer output: exit %d, steps %s, %s%s", code, j.noted(), stdout, stderr)
			}
		})
	}
}
