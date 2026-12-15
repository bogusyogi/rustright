//go:build ignore

// A stand-in rustc whose installation of a toolchain can be cut short. A call that rustup may install in
// (RUSTUP_AUTO_INSTALL not 0) first leaves rustc.partial, as a half-downloaded component, then, while rustc.hang
// exists, notes its own and its parent's process ids in rustc.hanging and waits to be killed. A call that finds a
// partial file left by an earlier call removes it and says so in rustc.recovered, as rustup repairs a cut-short
// install, then completes. Every call is noted in rustc.calls ("auto=<allowed|0>").
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	self, _ := os.Executable()
	dir := filepath.Dir(self)
	auto := os.Getenv("RUSTUP_AUTO_INSTALL")
	if auto == "" {
		auto = "allowed"
	}
	if f, err := os.OpenFile(filepath.Join(dir, "rustc.calls"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		fmt.Fprintf(f, "auto=%s\n", auto)
		_ = f.Close()
	}
	version := "1.0.0"
	if raw, err := os.ReadFile(filepath.Join(dir, "rustc.version")); err == nil {
		version = strings.TrimSpace(string(raw))
	}
	if auto == "allowed" {
		partial := filepath.Join(dir, "rustc.partial")
		if _, err := os.Stat(partial); err == nil {
			_ = os.WriteFile(filepath.Join(dir, "rustc.recovered"), []byte("recovered\n"), 0o644)
			_ = os.Remove(partial)
		} else {
			_ = os.WriteFile(partial, []byte("half\n"), 0o644)
			if _, err := os.Stat(filepath.Join(dir, "rustc.hang")); err == nil {
				_ = os.WriteFile(filepath.Join(dir, "rustc.hanging"), []byte(fmt.Sprintf("%d %d\n", os.Getpid(), os.Getppid())), 0o644)
				time.Sleep(10 * time.Minute)
			}
			_ = os.Remove(partial)
		}
		time.Sleep(300 * time.Millisecond)
	}
	fmt.Printf("rustc %s (fake)\nbinary: rustc\nrelease: %s\n", version, version)
}
