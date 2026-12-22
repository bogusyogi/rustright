package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// The machine's compile lane, build folder and registry: GATE_CACHE_DIR, else the cache recorded beside the home, else RustRight in the account cache folder.
func sharedPath(parts ...string) string {
	dir, err := sharedRoot()
	if err != nil {
		// Shared operations refuse before using this value. An omitted check still cannot turn missing account identity into a shared /tmp store.
		dir = filepath.Join(os.DevNull, "RustRight")
	}
	return filepath.Join(append([]string{dir}, parts...)...)
}

func sharedRoot() (string, error) {
	if dir := either(os.Getenv("GATE_CACHE_DIR") != "", os.Getenv("GATE_CACHE_DIR"), recorded("cache")); dir != "" {
		return filepath.Clean(dir), either(filepath.IsAbs(dir), nil, fmt.Errorf("GATE_CACHE_DIR %q is not an absolute path", dir))
	}
	if dir, err := os.UserCacheDir(); err == nil && filepath.IsAbs(dir) {
		return filepath.Join(dir, "RustRight"), nil
	}
	if user, homeErr := os.UserHomeDir(); homeErr == nil && filepath.IsAbs(user) {
		return filepath.Join(user, ".cache", "RustRight"), nil
	}
	return "", fmt.Errorf("the account has no absolute cache or home directory; cannot choose its shared compiler directory")
}
