package main

import "testing"

func TestDirtyTreeHistoryCheckCacheBindsSourceHead(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	r := newRepo(t)
	r.write("source.txt", "base one\n")
	firstHead := r.commit()
	r.write("source.txt", "same candidate\n")
	candidate, err := diskID(r.dir)
	if err != nil || candidate == firstHead {
		t.Fatalf("expected dirty tree, got %q (%v)", candidate, err)
	}

	cfg := &Config{Checks: []Check{
		{ID: "history", Cmd: "true", Dir: ".", Reads: []string{"source.txt"}, ReadsCommit: true},
		{ID: "file-only", Cmd: "true", Dir: ".", Reads: []string{"source.txt"}},
	}}
	plan := func(sha string) []*planItem {
		t.Helper()
		items, err := planChecks(r.dir, sha, cfg, nil, false)
		if err != nil || len(items) != 2 {
			t.Fatalf("expected two planned checks, got %d (%v)", len(items), err)
		}
		return items
	}

	first, committedBefore := plan(candidate), plan(firstHead)
	r.write("source.txt", "base two\n")
	secondHead := r.commit()
	r.write("source.txt", "same candidate\n")
	if again, err := diskID(r.dir); err != nil || again != candidate {
		t.Fatalf("expected identical dirty tree %q, got %q (%v)", candidate, again, err)
	}
	second, committedAfter := plan(candidate), plan(firstHead)

	if firstHead == secondHead || first[0].key == second[0].key {
		t.Fatal("same dirty tree on different actual commits must not reuse history-reading check results")
	}
	if first[1].key != second[1].key {
		t.Fatal("file-only checks must stay keyed by their file inputs")
	}
	if committedBefore[0].key != committedAfter[0].key {
		t.Fatal("an explicitly selected real commit must stay independent of checkout HEAD")
	}

	// Only the canonical local trunk moves: neither the checkout HEAD nor either selected object moves.
	ref := "refs/remotes/origin/main"
	r.git("update-ref", ref, firstHead)
	withTrunk, committedWithTrunk := plan(candidate), plan(firstHead)
	r.git("update-ref", ref, secondHead)
	movedTrunk, committedMovedTrunk := plan(candidate), plan(firstHead)
	for _, pair := range [][2][]*planItem{{second, withTrunk}, {withTrunk, movedTrunk}, {committedAfter, committedWithTrunk}, {committedWithTrunk, committedMovedTrunk}} {
		if pair[0][0].key == pair[1][0].key || pair[0][1].key != pair[1][1].key {
			t.Fatal("only history-reading keys must change when origin/main appears or moves")
		}
	}

}
