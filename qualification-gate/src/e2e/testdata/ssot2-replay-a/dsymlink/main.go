//go:build ignore

// What Cargo leaves on macOS for split debug info, made on any Unix: the bundle in deps, and beside the binaries a
// link to it, made again (a new link, the same target) by every cargo command that comes after. Where a link is
// already there (on macOS Cargo has made its own, to the bundle in its build folder) it is made again to the same
// target: a link to somewhere else would be a different product, which no cargo command makes (15 December 2026: on
// macOS this helper pointed Cargo's link at its own bundle, so the build step that made the link read as rewritten).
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
	link := filepath.Join(release, os.Args[1]+".dSYM")
	to, err := os.Readlink(link)
	if err != nil {
		to = filepath.Join("deps", os.Args[1]+"-0123456789abcdef.dSYM")
		bundle := filepath.Join(release, to, "Contents")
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
	}
	_ = os.Remove(link)
	time.Sleep(30 * time.Millisecond)
	if err := os.Symlink(to, link); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
