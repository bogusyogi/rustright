package main

import (
	"strings"
	"testing"
)

func TestGitImmutableMemoDoesNotPinAHexPrefixBranch(t *testing.T) {
	r := newRepo(t)
	r.write(".npmrc", "first selected dependency setting\n")
	first := r.commit()
	r.write(".npmrc", "second selected dependency setting\n")
	second := r.commit()
	branch := strings.Repeat("a", 40) + "-moving"
	r.git("update-ref", "refs/heads/"+branch, first)

	read := func(rev, want string) {
		t.Helper()
		if id, err := filesAsked(r.dir, rev, now()+10); err != nil || id != want {
			t.Fatalf("selection %q: got %q %v, want %q", rev, id, err, want)
		}
	}
	read(first, first) // full-ID control warms the immutable cache
	read(branch, first)
	r.git("update-ref", "refs/heads/"+branch, second)
	read(branch, second)
	read(first, first) // moving the branch must not change the explicit SHA
}

func TestGitImmutableMemoAcceptsOnlySingleExactObjectSelectors(t *testing.T) {
	sha1, sha256 := strings.Repeat("a", 40), strings.Repeat("b", 64)
	for _, tc := range []struct {
		args  []string
		fixed bool
	}{
		{[]string{"ls-tree", "-r", sha1}, true},
		{[]string{"show", sha256 + ":pnpm-lock.yaml"}, true},
		{[]string{"rev-parse", "--verify", sha1 + "^{tree}"}, true},
		{[]string{"rev-parse", "--verify", sha256 + "^{commit}"}, true},
		{[]string{"rev-parse", "--verify", sha1 + "~1"}, false},
		{[]string{"rev-parse", "--verify", sha1 + "-moving^{commit}"}, false},
		{[]string{"ls-tree", "-r", "HEAD", "--", sha1}, false},
		{[]string{"show", sha1, "HEAD"}, false},
	} {
		if got := fixed(nil, "", tc.args); got != tc.fixed {
			t.Errorf("immutable cache classification %q = %v, want %v", tc.args, got, tc.fixed)
		}
	}
}
