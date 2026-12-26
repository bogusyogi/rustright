package main

import "testing"

// TestP076 proves a vendored registry is P3 unless the repository's own .gate.toml lists its folder as allow_vendor.
func TestP076(t *testing.T) {
	for _, row := range []struct{ when, allow, want string }{
		{"a vendored registry with no allowlist", "", "[P3]"},
		{"a vendored registry the repository allowlists", "allow_vendor = [\"vendor\"]\n", "[]"},
	} {
		row := row
		t.Run(row.when, func(t *testing.T) {
			r := stdApp(t)
			r.write(".cargo/config.toml", "[source.crates-io]\nreplace-with = \"vendored\"\n\n[source.vendored]\ndirectory = \"vendor\"\n")
			r.write(".gate.toml", row.allow+"[workspace.app]\ndir = \"app\"\n"+
				"b = ['cargo clippy --workspace --locked --release', 'cargo test --workspace --locked --release --no-run']\n"+
				"build = ['cargo build --workspace --locked --release']\ntests = ['cargo test --workspace --locked --release']\n")
			stdExpect(t, r, row.want, row.when)
		})
	}
}
