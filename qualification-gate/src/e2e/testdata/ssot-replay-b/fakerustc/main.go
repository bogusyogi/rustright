// fakerustc stands in for the machine's rustc: it says which version it is (the first line of rustc.version beside
// it), notes each call and whether rustup was allowed to install (RUSTUP_AUTO_INSTALL) in rustc.calls, and takes
// its time over a call that may install.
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
	if auto == "allowed" {
		time.Sleep(1500 * time.Millisecond) // an installation takes a while: the other asker arrives meanwhile
	}
	version := "1.0.0"
	if raw, err := os.ReadFile(filepath.Join(dir, "rustc.version")); err == nil {
		version = strings.TrimSpace(string(raw))
	}
	fmt.Printf("rustc %s (fake)\nbinary: rustc\nrelease: %s\n", version, version)
}
