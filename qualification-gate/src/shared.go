package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// The compile lane, intermediate files and their ownership records have the
// same account-wide scope. Changing GATE_HOME cannot choose a second copy.
func sharedPath(parts ...string) string {
	dir, err := sharedCacheRoot()
	if err != nil {
		// Shared operations refuse before using this value. An omitted check
		// still cannot turn missing account identity into a shared /tmp store.
		dir = os.DevNull
	}
	return filepath.Join(append([]string{dir, "RustRight"}, parts...)...)
}

func sharedCacheRoot() (string, error) {
	dir, err := os.UserCacheDir()
	if err == nil && filepath.IsAbs(dir) {
		return dir, nil
	}
	if user, homeErr := os.UserHomeDir(); homeErr == nil && filepath.IsAbs(user) {
		return filepath.Join(user, ".cache"), nil
	}
	return "", fmt.Errorf("the account has no absolute cache or home directory; cannot choose its shared compiler directory")
}
