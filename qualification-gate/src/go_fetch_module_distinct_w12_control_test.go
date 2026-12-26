package main

import "testing"

func TestGoFetchIdentitySeparatesExactToolchainAndDisablesGoLockReuse(t *testing.T) {
	deadline := now() + 30
	seen := map[string]string{}
	first := &Workspace{ID: "a", Kind: "go", Dir: "tool", Toolchain: "go1.27.5"}
	second := &Workspace{ID: "b", Kind: "go", Dir: "tool", Toolchain: "go1.27.6"}
	before, reason := lockOf("", "", "fetch", first, deadline, seen)
	after, otherReason := lockOf("", "", "fetch", second, deadline, seen)
	if before == "" || after == "" || before == after || reason != "" || otherReason != "" {
		t.Errorf("distinct requested Go toolchains must not reuse a download: %q/%q, %q/%q", before, reason, after, otherReason)
	}
	if lock, why := lockOf("", "", "lock", first, deadline, seen); lock != "" || why != "" {
		t.Errorf("gate lock must keep reporting Go as using no Cargo lock: %q, %q", lock, why)
	}
}
