// simple-gate: a small gate and broker, in one program.
//
// The gate holds no rules. Each repository's steps are declared in a step
// list, and the gate orders, caches and reports them. The broker runs one
// workspace build at a time. Standard library only.
//
// The same program, when Cargo runs it under the name gate-rustc, is the
// compiler stand-in (see standin.go).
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
	if isNativeTool(name) {
		os.Exit(nativeMain(name, os.Args[1:]))
	}
	os.Exit(cliMain(os.Args[1:]))
}
