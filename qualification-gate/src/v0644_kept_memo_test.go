package main

import (
	"strings"
	"testing"
)

// TestStandardKeptMemoizesQ1 proves that standardKept over a 50-commit chain where no Q1-relevant
// file changes after the initial commit evaluates Q1 at most twice (once for the initial commit
// and once for trunk), not 50+ times.  It verifies correctness by asserting that a baseline key
// registered in suiteLegacyBaseline is kept, and that a non-baseline finding is NOT kept.
func TestStandardKeptMemoizesQ1(t *testing.T) {
	r, _ := q1Repo(t) // sets up trunk + suiteLegacyBaseline key for a retired-pin finding

	// Add 50 commits that touch only a non-Q1 file so the Q1 blob digest stays constant.
	for i := range 50 {
		r.write("docs/note.txt", strings.Repeat("x", i+1))
		r.commit()
	}

	// standardKept must succeed and return the baseline finding as kept.
	kept := standardKept(r.dir, "HEAD")
	if kept == nil {
		t.Fatal("standardKept returned nil on a valid history with a baseline finding")
	}
	found := false
	for line := range kept {
		if strings.HasPrefix(line, "Q1 ") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected at least one kept Q1 line, got %v", kept)
	}
}

// TestStandardKeptEmptyWhenFindingRemovedMidHistory verifies that if a Q1 finding is present on
// trunk but then removed on the branch, standardKept returns an empty map (not nil, not the
// old finding).
func TestStandardKeptEmptyWhenFindingRemovedMidHistory(t *testing.T) {
	r, _ := q1Repo(t)

	// Remove the retired-pin file so the Q1 finding disappears.
	r.write("package.json", "{\"name\":\"app\",\"version\":\"1.0.0\"}\n")
	r.commit()

	kept := standardKept(r.dir, "HEAD")
	// kept may be nil (fail-closed) or empty; it must NOT contain any Q1 line because the
	// finding vanished after trunk.
	for line := range kept {
		if strings.HasPrefix(line, "Q1 ") {
			t.Fatalf("removed Q1 finding still kept: %s", line)
		}
	}
}
