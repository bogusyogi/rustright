//go:build !gate_managed

// This baseline runs Cargo before any gate controls it. Standalone qualification
// runs the full test. Managed Go QA forbids ambient native compilation.
package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStandInBlockingWorksThroughCargoConfigAloneAndCanBeUndone(t *testing.T) {
	s := newStandinBox(t)
	if _, set := s.env["RUSTUP_HOME"]; !set {
		home, _ := os.UserHomeDir()
		s.env["RUSTUP_HOME"] = filepath.Join(home, ".rustup")
	}
	config := func() string {
		raw, _ := os.ReadFile(filepath.Join(s.cargoHome, "config.toml"))
		return string(raw)
	}
	if code, _, errOut := s.cargo(nil, "build", "--offline"); code != 0 {
		t.Fatalf("cargo build before anything is blocked: %d %s", code, errOut)
	}
	if code, out, errOut := s.gate("standin", "block"); code != 0 || !strings.Contains(config(), "rustc-wrapper") {
		t.Fatalf("gate standin block: %d %s%s\n%s", code, out, errOut, config())
	}
	s.write("core/src/lib.rs", "pub fn two() -> u32 {\n    1 + 1\n}\n")
	if code, _, errOut := s.cargo(nil, "build", "--offline"); code == 0 || !strings.Contains(errOut, "only allowed inside the gate") {
		t.Fatalf("cargo build once blocked: %d %s", code, errOut)
	}
	if code, out, errOut := s.gate("standin", "unblock"); code != 0 || strings.Contains(config(), "rustc-wrapper") {
		t.Fatalf("gate standin unblock: %d %s%s\n%s", code, out, errOut, config())
	}
	if code, _, errOut := s.cargo(nil, "build", "--offline"); code != 0 {
		t.Fatalf("cargo build once unblocked: %d %s", code, errOut)
	}
}
