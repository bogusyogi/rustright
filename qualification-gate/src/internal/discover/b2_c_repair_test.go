package discover

import (
	"slices"
	"testing"
)

// TestP020 (26 December 2026) is a guard. A library is built by a plain cargo build beside its tests, though the tests compile it too: they
// compile it with the features its dev-dependencies ask for, and a library that needs those compiles there and nowhere else. An attack
// found that the same day the plain build had been saved.
func TestP020(t *testing.T) {
	const build = "cargo build -p one --locked --release"
	for when, source := range map[string]string{"a library with tests": "#[test]\nfn t() {}\n", "a library without": "pub fn f() {}\n"} {
		doc, _, _ := run(t, kv("Cargo.toml", named("one"), "Cargo.lock", "\n", "src/lib.rs", source))
		if got := strs(workspace(t, doc, "root")["build"]); !slices.Contains(got, build) {
			t.Errorf("%s is not built by itself: build = %v", when, got)
		}
	}
}
