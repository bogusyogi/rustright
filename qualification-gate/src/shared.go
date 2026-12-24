package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// sharedRoot is fixedRoot. The unit tests, which build nothing, put an empty folder here; no build of the gate can.
var sharedRoot = fixedRoot

// The machine's compile lane, build folder and registry.
func sharedPath(parts ...string) string {
	dir, err := sharedRoot()
	if err != nil {
		// Shared operations refuse before using this value. An omitted check still cannot turn missing account identity into a shared /tmp store.
		dir = filepath.Join(os.DevNull, "RustRight")
	}
	return filepath.Join(append([]string{dir}, parts...)...)
}

// fixedRoot is the machine's one build folder, fixed here: no variable, profile, record or flag names another (Adrian, 22 December
// 2026: "there is one build gate, and it hardcodes the dir"). A hosted runner has no such disk, and uses its account's own folder.
func fixedRoot() (string, error) {
	at := map[string][2]string{"darwin": {"/Volumes/D", "RustRight/cache"}, "windows": {`D:\`, "RustRightGate/cache"}}[runtime.GOOS]
	return rootOn(at[0], at[1])
}

// rootOn is the build folder on a disk; disk is "" on a system that has none of its own for builds. A disk that is away is no reason to build
// elsewhere: that was a second build folder, line and registry beside the machine's own. The tests' own programs also run on hosted runners.
func rootOn(disk, folder string) (string, error) {
	if at, err := os.Stat(disk); disk != "" && err == nil && at.IsDir() {
		return filepath.Join(disk, filepath.FromSlash(folder)), nil
	}
	if disk != "" && !onGitHub() && reposRoot == "" {
		return "", fmt.Errorf("no-build-disk: %s is not there, and this machine builds only in %s on it. Attach the disk and run the gate again", disk, folder)
	}
	if user := accountHome(); user != "" {
		return filepath.Join(user, ".cache", "RustRight"), nil
	}
	return "", fmt.Errorf("the account has no absolute home directory; cannot choose its shared compiler directory")
}
