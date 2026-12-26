package e2e_test

import (
	"path/filepath"
	"testing"
)

// A stable producer and stable package command do not prove that an
// archive is independent of the revision passed to its packager.
func TestPackageReceiptCannotReuseAnArchiveOfAnotherCommit(t *testing.T) {
	j := newJourney(t)
	j.write("src.txt", "fixture input\n")
	target := filepath.Join(j.home, "builds", stageKey(t, j.envBox), "out", "app")
	archive := filepath.Join(target, "archive")
	j.plan(planOf(nil, space("app", map[string]any{
		"build": []any{makes(j.note("built")+" && "+stepCmd("made", "artifact", "same producer bytes"), "artifact")},
		"tests": []string{j.note("tested")},
		// Like a real packager's environment lookup, the helper takes the revision
		// through GATE_COMMIT and emits it as part of the produced product.
		"package": []any{makes(j.note("packed")+" && "+stepCmd("wants", "artifact", "same producer bytes")+" && "+
			stepCmd("env", archive, "GATE_COMMIT"), "archive")},
	})))
	first := j.commit("seal the first package")
	args := []string{"build", "--workspace", "app", "--to", "package"}
	j.ask(0, args...)
	j.ask(0, args...)
	if got := readText(t, archive); got != first || j.noted() != "built,tested,packed" {
		t.Fatalf("same-commit control should reuse a valid package, not do extra work: archive %q, steps %q", got, j.noted())
	}
	if code, doc := gateJSON(t, j.envBox, "stored", "--workspace", "app", "--to", "package"); code != 0 {
		t.Fatalf("the exact first package is not stored: %d %v", code, doc)
	}

	j.git("commit", "-q", "--allow-empty", "-m", "new revision of exactly the same source tree")
	next := j.git("rev-parse", "HEAD")
	if next == first || j.git("rev-parse", first+"^{tree}") != j.git("rev-parse", next+"^{tree}") {
		t.Fatal("fixture did not isolate a revision-only change")
	}
	j.ask(0, "build", "--workspace", "app")
	if got := j.noted(); got != "built,tested,packed,tested" {
		t.Fatalf("new revision must reuse producer bytes but run its own test: %q", got)
	}
	if code, doc := gateJSON(t, j.envBox, "stored", "--workspace", "app", "--to", "package"); code == 0 {
		t.Errorf("new test verdict certified an archive containing old revision %s: %v", first, doc)
	}
	result := j.ask(0, args...)
	if got := readText(t, archive); got != next || result["commit"] != next || j.noted() != "built,tested,packed,tested,packed" {
		t.Errorf("qualified new revision %s with archive %q and steps %q: %v", next, got, j.noted(), result)
	}
}
