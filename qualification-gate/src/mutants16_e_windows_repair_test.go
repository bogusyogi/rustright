//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Break 70 (cli.go:407): doctor names a cargo script first on PATH as a FAIL line, not as ok. Windows only: cargoShim is empty
// elsewhere, so no other system reaches the line.
func TestMutants16EDoctorFailsOnACargoScript(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	script := t.TempDir()
	if err := os.WriteFile(filepath.Join(script, "cargo.cmd"), []byte("@echo off\r\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", script)
	out := captureStdout(t, func() { cmdDoctor(nil) })
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "cargo on this PATH is") {
			if !strings.HasPrefix(line, "FAIL") {
				t.Errorf("doctor reads a cargo script on PATH as ok: %q", line)
			}
			return
		}
	}
	t.Errorf("doctor did not name the cargo script on PATH: %s", out)
}
