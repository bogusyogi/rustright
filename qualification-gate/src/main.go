// simple-gate orders, caches and reports repository steps and brokers one build per workspace.
// The same executable also serves as the compiler stand-in.
package main

import (
	"os"
	"path/filepath"
	"strings"
)

func main() {
	raiseFileLimit()
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(os.Args[0])), ".exe")
	if strings.HasPrefix(name, "gate-rustc") {
		os.Exit(standinMain(os.Args[1:]))
	}
	if strings.HasPrefix(name, "gate-gotool") {
		os.Exit(gotoolMain(os.Args[1:]))
	}
	if isNativeTool(name) || name == "rustc" {
		os.Exit(nativeMain(name, os.Args[1:]))
	}
	os.Exit(cliMain(os.Args[1:]))
}
