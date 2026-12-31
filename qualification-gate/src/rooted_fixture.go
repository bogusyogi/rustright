//go:build gate_rooted_fixture

package main

import (
	"os"
	"path/filepath"
)

// Only the one-folder journey puts its Linux-built helper beside a temporary workspace.
func init() {
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	reposRoot = filepath.Join(filepath.Dir(exe), "workspace")
}
