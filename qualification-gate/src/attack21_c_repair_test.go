package main

import "testing"

// TestAttack21RustcVariablesRefusedC proves a step that sets a rustc variable before cargo is refused, in each of its three shapes,
// and a step that sets none is not.
func TestAttack21RustcVariablesRefusedC(t *testing.T) {
	for _, cmd := range []string{
		"RUSTFLAGS=-Ctarget-cpu=native cargo build --release --locked",
		"RUSTC_BOOTSTRAP=1 cargo build --release --locked",
		"RUSTC=/tmp/rustc cargo build --release --locked",
		"RUSTC_WRAPPER= cargo build --release --locked",
		"env RUSTFLAGS=-Dwarnings cargo build --release --locked",
		"set RUSTFLAGS=-Dwarnings&& cargo build --release --locked",
	} {
		if why := cargoProblem(cmd, "build"); why == "" {
			t.Errorf("%q is not refused", cmd)
		}
	}
	if why := cargoProblem("cargo build --release --locked", "build"); why != "" {
		t.Errorf("a plain release build is refused: %s", why)
	}
}

// TestAttack21AllowWarningsCfgAttrC proves a crate that allows every warning is named under cfg_attr and with a space after #!,
// and that a named lint is not.
func TestAttack21AllowWarningsCfgAttrC(t *testing.T) {
	for _, row := range []struct{ when, source, want string }{
		{"a named lint", "#![allow(clippy::needless_return)]\n", "[]"},
		{"allow(warnings) under cfg_attr", "#![cfg_attr(not(test), allow(warnings))]\n", "[R6]"},
		{"allow(warnings) with a space after #!", "#! [allow(warnings)]\n", "[R6]"},
	} {
		t.Run(row.when, func(t *testing.T) {
			r := stdApp(t)
			r.write(".gate.toml", "[workspace.app]\ndir = \"app\"\n"+
				"b = ['cargo clippy --workspace --locked --release', 'cargo test --workspace --locked --release --no-run']\n"+
				"build = ['cargo build --workspace --locked --release']\ntests = ['cargo test --workspace --locked --release']\n")
			r.write("app/src/lib.rs", row.source)
			stdExpect(t, r, row.want, row.when)
		})
	}
}
