package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// TestP104 proves on Windows a cargo.cmd first on PATH is no Cargo: the tool a step or the admission resolves is cargo.exe behind it.
// The shim is a Windows fault; elsewhere the test is not applicable.
func TestP104(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("a cargo.cmd shim is a Windows fault: not applicable here")
	}
	script, own := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(script, "cargo.cmd"), []byte("@echo off\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(own, "cargo.exe"), []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", script+string(os.PathListSeparator)+own)
	if got := realTool("cargo"); got != filepath.Join(own, "cargo.exe") {
		t.Fatalf("a cargo.cmd first on PATH was taken for Cargo: %q", got)
	}
}
