package e2e_test

import (
	"path/filepath"
	"testing"
)

func TestL176PackagingCannotRetainAnEarlierRewrittenArchive(t *testing.T) {
	j := newJourney(t)
	j.write("src.txt", "fixture input\n")
	args := []string{"build", "--workspace", "app", "--to", "package"}
	plan := func(destination string) {
		j.plan(planOf(nil, space("app", map[string]any{
			"build": []any{makes(stepCmd("made", "app.bin", "built"), "app.bin")},
			"tests": []string{stepCmd("pass")},
			"package": []any{
				makes(stepCmd("made", "app.zip", "aaaa"), "app.zip"),
				stepCmd("made", destination, "bbbb"),
			},
		})))
	}
	plan("other.zip")
	j.commit("first package leaves the archive alone")
	j.ask(0, args...)
	if code, doc := gateJSON(t, j.envBox, "stored", "--to", "package"); code != 0 {
		t.Fatalf("control archive was not admitted: %d %v", code, doc)
	}
	plan("app.zip")
	j.commit("later package step overwrites the archive at the same size")
	code, stdout, stderr := j.gate(args...)
	target := filepath.Join(j.home, "builds", stageKey(t, j.envBox), "out", "app", "app.zip")
	if got := readText(t, target); got != "bbbb" {
		t.Fatalf("negative case did not exercise the rewrite: %q, exit %d, %s%s", got, code, stdout, stderr)
	}
	if code == 0 {
		t.Errorf("package passed after its earlier archive was rewritten: %s%s", stdout, stderr)
	}
	if code, doc := gateJSON(t, j.envBox, "stored", "--to", "package"); code == 0 {
		t.Errorf("stored still admits the rewritten package: %v", doc)
	}
}
