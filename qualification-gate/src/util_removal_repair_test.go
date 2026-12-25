//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestP170 a removal that fails with a permission error is not repeated 20 times: it returns at once (P170, 26 December 2026).
func TestP170(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "kept")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil { // the file cannot be removed from here
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	began := time.Now()
	err := settled(func() error { return os.Remove(file) })
	if err != nil && time.Since(began) > 200*time.Millisecond {
		t.Errorf("a permission error was repeated for %v: %v", time.Since(began), err)
	}
}
