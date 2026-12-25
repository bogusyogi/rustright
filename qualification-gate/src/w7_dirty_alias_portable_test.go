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
