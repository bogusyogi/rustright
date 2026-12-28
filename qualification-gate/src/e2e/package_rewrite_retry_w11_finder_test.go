package e2e_test

import (
	"path/filepath"
	"testing"
)

// An archive made by a run that broke its producer's seal cannot qualify
// later just because its producer is successfully restored to those bytes.
func TestRejectedPackageCannotPassFromCacheAfterProducerRepair(t *testing.T) {
	for _, tc := range []struct {
		name    string
		rewrite bool
	}{
		{"an unchanged valid package still reuses its pass", false},
		{"archive made after a rewrite never qualifies on the retry", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := newJourney(t)
			j.write("src.txt", "fixture input\n")
			target := filepath.Join(j.home, "builds", stageKey(t, j.envBox), "out", "app")
			product := filepath.Join(target, "artifact")
			archive := filepath.Join(target, "archive")
			pack := j.note("pack") + " && " + stepCmd("made-from", "archive", product)
			if tc.rewrite {
				pack = stepCmd("made", "artifact", "oops") + " && " + pack
			}
			j.plan(planOf(nil, space("app", map[string]any{
				"build":   []any{makes(stepCmd("made", "artifact", "good"), "artifact")},
				"tests":   []string{stepCmd("pass")},
				"package": []any{makes(pack, "archive")},
			})))
			sha := j.commit("declare artifact and archive")
			args := []string{"build", "--workspace", "app", "--to", "package"}
			first := j.ask(map[bool]int{false: 0, true: 1}[tc.rewrite], args...)
			if !tc.rewrite {
				j.ask(0, args...)
				if j.noted() != "pack" || readText(t, archive) != "good" {
					t.Fatalf("control package did not preserve its valid archive and reuse: %q", j.noted())
				}
				return
			}
			if first["commit"] != sha || j.noted() != "pack" || readText(t, product) != "oops" {
				t.Fatalf("first negative did not reach the package's rewrite: %v, %q", first, j.noted())
			}
			code, again := gateJSON(t, j.envBox, args...)
			if code == 0 && readText(t, archive) != "good" {
				t.Errorf("retry passed using archive made by rejected package, note %q, receipt %v", j.noted(), again)
			}
		})
	}
}
