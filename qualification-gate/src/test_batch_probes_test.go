package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBatchProbeKeySharesOnlyEquivalentNativeConfigurations(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, ".cargo", "config.toml")
	if err := os.MkdirAll(filepath.Dir(config), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("[build]\njobs = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := Env{"PATH": "/tools", "CARGO_HOME": filepath.Join(root, "cargo-home")}
	a := cargoTest{sel: []string{"--release", "--package", "first"}}
	b := cargoTest{sel: []string{"--release", "--package", "second"}}
	key := func(c cargoTest, e Env) string {
		k, err := batchProbeKey(c, root, e, "", "rustc --print target-libdir")
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	original := key(a, env)
	if original != key(b, env) {
		t.Fatal("package names prevented sharing an equivalent probe")
	}
	if original != key(b, env.with("GATE_WORKSPACE", "second", "GATE_TARGET_DIR", "/second", "CARGO_TARGET_DIR", "/second")) {
		t.Fatal("native output routing prevented sharing an equivalent probe")
	}
	wrapped := env.with("RUSTC", "/custom/rustc")
	if key(a, wrapped) == key(b, wrapped.with("GATE_WORKSPACE", "second")) {
		t.Fatal("custom compiler could inspect a changed workspace")
	}
	if original == key(a, env.with("PATH", "/other-tools")) {
		t.Fatal("different PATH reused the probe")
	}
	if original == key(cargoTest{sel: []string{"--features", "extra", "--package", "first"}}, env) {
		t.Fatal("different selection flags reused the probe")
	}
	if err := os.WriteFile(config, []byte("[build]\njobs = 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if original == key(a, env) {
		t.Fatal("changed Cargo configuration reused the probe")
	}
}
