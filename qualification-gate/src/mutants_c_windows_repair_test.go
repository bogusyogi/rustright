//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMutantCargoShim proves on Windows a real cargo.exe first on PATH is not named as a script, and a cargo.cmd is. This file runs on
// Windows only: cargoShim is empty elsewhere, so no other system reaches the branch.
func TestMutantCargoShim(t *testing.T) {
	exe := t.TempDir()
	writeFakeTool(t, exe, "cargo", "", "")
	t.Setenv("PATH", exe)
	if got := cargoShim(); got != "" {
		t.Errorf("a real cargo.exe is named as a script: %s", got)
	}
	script := t.TempDir()
	if err := os.WriteFile(filepath.Join(script, "cargo.cmd"), []byte("@echo off\r\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", script)
	if got := cargoShim(); got == "" {
		t.Error("a cargo.cmd first on PATH is not named")
	}
}
