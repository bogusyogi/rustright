package main

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// Git supports an opt-in alternate local history. Gate's exact revision and
// immutable cache must still read the committed object by its own identity.
func TestGateSelectedCommitIsUnaffectedByLocalGitReplacement(t *testing.T) {
	r := newRepo(t)
	const selected = "selected dependency settings\n"
	const alternate = "alternate local history settings\n"
	r.write(".npmrc", selected)
	first := r.commit()
	firstTree := r.git("--no-replace-objects", "rev-parse", first+"^{tree}")
	r.write(".npmrc", alternate)
	second := r.commit()
	r.git("replace", first, second)

	// Verify the test's local replacement view without inheriting Gate's
	// policy from the process running this suite.
	raw := exec.Command("git", "-C", r.dir, "-c", "core.useReplaceRefs=true", "show", first+":.npmrc")
	raw.Env = slices.DeleteFunc(os.Environ(), func(s string) bool {
		key, _, _ := strings.Cut(s, "=")
		return strings.EqualFold(key, "GIT_NO_REPLACE_OBJECTS") || strings.EqualFold(key, "GIT_REPLACE_REF_BASE")
	})
	if out, err := raw.Output(); err != nil || string(out) != alternate {
		t.Fatalf("ordinary Git must see the local alternate view: %q %v", out, err)
	}

	if text, ok := readCommitFile(r.dir, first, ".npmrc"); !ok || text != selected {
		t.Fatalf("Gate's exact first-revision read must use selected bytes, got %q, known=%v", text, ok)
	}
	if tree, err := treeOf(r.dir, first); err != nil || tree != firstTree {
		t.Fatalf("Gate selected-tree identity changed with an unrelated local view: %q, %v", tree, err)
	}
	if text, ok := readCommitFile(r.dir, second, ".npmrc"); !ok || text != alternate {
		t.Fatalf("control: the same bytes must remain eligible from their own selected revision: %q, %v", text, ok)
	}
	step := shellCommand("git show " + first + ":.npmrc")
	step.Dir, step.Env = r.dir, stepEnv(nil).list()
	if out, err := step.Output(); err != nil || string(out) != selected {
		t.Fatalf("a shell launched with the Gate build environment must see the same selected bytes: %q %v", out, err)
	}

	if got := r.git("rev-parse", "refs/replace/"+first); got != second {
		t.Fatalf("Gate must not delete or rewrite the user's replacement ref, got %q", got)
	}
}
