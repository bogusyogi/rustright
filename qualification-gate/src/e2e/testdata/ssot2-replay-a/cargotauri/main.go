//go:build ignore

// A stand-in for the Tauri command line, found by `cargo tauri build` as the program cargo-tauri: what a Tauri
// build does first is `cargo build --release` of the app (the app's build scripts and the whole dependency
// tree, with the feature Tauri turns on for a release (custom-protocol), so that is all this does. The compile it
// starts is real Cargo and the real compiler.
package main

import (
	"fmt"
	"os"
	"os/exec"
)

func main() {
	if len(os.Args) < 3 || os.Args[1] != "tauri" || os.Args[2] != "build" {
		fmt.Fprintln(os.Stderr, "usage: cargo tauri build")
		os.Exit(2)
	}
	c := exec.Command("cargo", "build", "--release", "--locked", "--offline", "--features", "custom-protocol")
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "cargo tauri build: the app's build failed:", err)
		os.Exit(1)
	}
}
