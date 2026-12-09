//go:build !windows

package main

import (
	"os"
	"testing"
)

// holdUnreadable makes path a link to a folder, which no read can take as a
// file and which is not missing, until release links it back to the file.
// Both swaps are one rename, so no read ever finds the path absent.
func holdUnreadable(t *testing.T, path string) (release func()) {
	swap := func(to string) {
		if err := os.Symlink(to, path+".link"); err != nil {
			t.Error(err)
		} else if err := os.Rename(path+".link", path); err != nil {
			t.Error(err)
		}
	}
	if err := os.Rename(path, path+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path+".dir", 0o755); err != nil {
		t.Fatal(err)
	}
	swap(path + ".dir")
	return func() { swap(path + ".real") }
}
