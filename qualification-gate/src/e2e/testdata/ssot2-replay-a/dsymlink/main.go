//go:build ignore

// What Cargo leaves on macOS for split debug info, made on any Unix: the bundle in deps, and beside the binaries a
// link to it, made again (a new link, the same target) by every cargo command that comes after.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: dsymlink <name>")
		os.Exit(2)
	}
	release := filepath.Join(os.Getenv("CARGO_TARGET_DIR"), "release")
	bundle := filepath.Join(release, "deps", os.Args[1]+"-0123456789abcdef.dSYM", "Contents")
	if err := os.MkdirAll(bundle, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if _, err := os.Stat(filepath.Join(bundle, "Info.plist")); err != nil {
		if err := os.WriteFile(filepath.Join(bundle, "Info.plist"), []byte("plist"), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	link := filepath.Join(release, os.Args[1]+".dSYM")
	_ = os.Remove(link)
	time.Sleep(30 * time.Millisecond)
	if err := os.Symlink(filepath.Join("deps", os.Args[1]+"-0123456789abcdef.dSYM"), link); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
