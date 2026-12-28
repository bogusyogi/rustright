//go:build !windows

package e2e_test

import (
	"path/filepath"
	"testing"
)

func TestPackageCannotChangeSealedProducerExecutability(t *testing.T) {
	for _, mode := range []string{"retain", "change"} {
		t.Run(mode, func(t *testing.T) {
			j := newJourney(t)
			target := filepath.Join(j.home, "builds", stageKey(t, j.envBox), "out", "app")
			product, archive := filepath.Join(target, "artifact"), filepath.Join(target, "archive")
			j.plan(planOf(nil, space("app", map[string]any{
				"build":   []any{makes(stepCmd("made", "artifact", "same bytes"), "artifact")},
				"tests":   []string{stepCmd("pass")},
				"package": []any{makes(j.note("pack")+" && "+stepCmd("pack-mode", mode), "archive")},
			})))
			j.commit("declare a producer and package its executable status")
			args := []string{"build", "--workspace", "app", "--to", "package"}
			code, result := gateJSON(t, j.envBox, args...)
			if j.noted() != "pack" || readText(t, product) != "same bytes" ||
				readText(t, archive) != map[string]string{"retain": "false", "change": "true"}[mode] {
				t.Fatalf("package did not reach the mode-only witness: %v", result)
			}
			stored, receipt := gateJSON(t, j.envBox, "stored", "--workspace", "app", "--to", "package")
			if mode == "retain" {
				j.ask(0, args...)
				if code != 0 || stored != 0 || j.noted() != "pack" {
					t.Fatalf("unchanged producer did not qualify and reuse: %v, %v", result, receipt)
				}
			} else if code == 0 || stored == 0 {
				t.Fatalf("package qualified after changing a sealed producer's executable mode: %v, %v", result, receipt)
			}
		})
	}
}
