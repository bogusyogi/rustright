package main

import "testing"

func TestFirstDirtyCommitNeedsOneLocalTransition(t *testing.T) {
	const anchor = "base\troot\tHEAD@{1515151515 +0000}\tcommit: base"
	const first = "first\tbase\tHEAD@{1515151515 +0000}\tcommit: first real revision"
	const later = "later\tfirst\tHEAD@{1515151515 +0000}\tcommit: same tree, second real revision"
	const switchBack = "base\tsibling\tHEAD@{1515151515 +0000}\tcheckout: moving to main"
	tests := []struct {
		label, target string
		rows          []string
		ok            bool
	}{
		{"original transition", "first", []string{later, first, anchor}, true},
		{"later revision", "later", []string{later, first, anchor}, false},
		{"missing anchor", "first", []string{later, first}, false},
		{"ambiguous anchor", "first", []string{first, anchor, anchor}, false},
		{"checkout broke continuity", "first", []string{first, switchBack, anchor}, false},
		{"mismatched parent", "first", []string{"first\tother\tHEAD@{1515151515 +0000}\tcommit: first", anchor}, false},
	}
	for _, tc := range tests {
		t.Run(tc.label, func(t *testing.T) {
			cfg := &Config{}
			cfg.reflogOnce.Do(func() { cfg.reflog = tc.rows })
			if got := cfg.firstDirtyCommit("", tc.target, sha256Hex([]byte(anchor))); got != tc.ok {
				t.Fatalf("firstDirtyCommit = %v, want %v", got, tc.ok)
			}
		})
	}
}

func TestUnbornVerdictFollowsOnlyItsFirstRootCommit(t *testing.T) {
	const root = "root\t\tHEAD@{1515151515 +0000}\tcommit (initial): first"
	const later = "later\troot\tHEAD@{1515151515 +0000}\tcommit: unchanged files"
	const renamedRoot = "root\t\tHEAD@{1515151515 +0000}\tcheckout: unrelated branch"
	const malformedRoot = "root\tother\tHEAD@{1515151515 +0000}\tcommit (initial): not a root"
	for _, tc := range []struct {
		label, target string
		rows          []string
		ok            bool
	}{
		{"initial", "root", []string{later, root}, true},
		{"later (same second)", "later", []string{later, root}, false},
		{"pruned initial", "later", []string{later}, false},
		{"unrelated oldest checkout", "root", []string{later, renamedRoot}, false},
		{"nonempty parents", "root", []string{later, malformedRoot}, false},
		{"no evidence", "root", nil, false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			cfg := &Config{}
			cfg.reflogOnce.Do(func() { cfg.reflog = tc.rows })
			if got := cfg.firstDirtyCommit("", tc.target, "unborn"); got != tc.ok {
				t.Fatalf("firstDirtyCommit = %v, want %v", got, tc.ok)
			}
		})
	}
}
