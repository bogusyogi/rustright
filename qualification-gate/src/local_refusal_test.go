//go:build !gate_hosted

package main

import (
	"fmt"
	"os"
)

// Hosted unit fixtures relaunch this program with an empty environment.
// Check the build here and the runner in native.py, before starting the suite.
func init() {
	fmt.Fprintln(os.Stderr, "Gate unit tests require hosted CI. Use gate remote")
	os.Exit(2)
}
