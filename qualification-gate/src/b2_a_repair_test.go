package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestP208 (26 December 2026): an unknown Gate file has no digest, so the standard row is refused and never keyed on "".
// It uses ownDigestOf, the seam that takes the path and the error handed on by os.Executable.
func TestP208GateDigestIsRefusedWhenUnknown(t *testing.T) {
	if got, err := ownDigestOf("", errors.New("no executable path")); err == nil || got != "" {
		t.Fatalf("an unknown executable gave digest %q and error %v", got, err)
	}
	if got, err := ownDigestOf(filepath.Join(t.TempDir(), "gate"), nil); err == nil || got != "" {
		t.Fatalf("a missing executable gave digest %q and error %v", got, err)
	}
	file := filepath.Join(t.TempDir(), "gate")
	if err := os.WriteFile(file, []byte("gate"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := ownDigestOf(file, nil); err != nil || got == "" {
		t.Fatalf("a readable executable gave digest %q and error %v", got, err)
	}
}
