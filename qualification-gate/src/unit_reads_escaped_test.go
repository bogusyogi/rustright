package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnitReadsEscapedPrerequisites(t *testing.T) {
	old := filepath.Join(t.TempDir(), "Old Builds", "My App")
	lib := filepath.Join(old, "src", "lib.rs")
	escaped := strings.ReplaceAll(lib, " ", `\ `)
	for _, tc := range []struct {
		name, dir, dep string
		reads, known   bool
	}{
		{"retired local source", old, "unit.d: " + escaped + "\n\nlibunit.rlib: " + escaped + "\n\n" + escaped + ":\n", true, true},
		{"later prerequisite", old, "unit.d: relative.rs \\\r\n  " + escaped + "\r\n", true, true},
		{"Windows drive", `D:\Claude Projects\My App`, `D:\Build\unit.d: D:\Claude\ Projects\My\ App\src\lib.rs`, true, true},
		{"macOS drive", "/Volumes/Work Space/App", `out.d: /Volumes/Work\ Space/App/src/lib.rs`, true, true},
		{"registry copy", old, `unit.d: /Users/A\ B/.cargo/registry/src/app/src/lib.rs`, false, true},
		{"different root", "/src/app", "unit.d: /tmp/src/app/lib.rs\n", false, true},
		{"sibling", "/src/app", "unit.d: /src/app-old/lib.rs\n", false, true},
		{"output and phony only", old, escaped + ": src/lib.rs\n\n" + escaped + ":\n", false, false},
		{"env and relative only", "/src/app", "unit.d: src/lib.rs\n# env-dep:K=prefix: /src/app/lib.rs\n", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := t.TempDir()
			if err := os.WriteFile(filepath.Join(u, "unit.d"), []byte(tc.dep), 0600); err != nil {
				t.Fatal(err)
			}
			if reads, known := unitReads(u, tc.dir); reads != tc.reads || known != tc.known {
				t.Fatalf("unitReads(%q, %q) = (%t, %t), want (%t, %t)", tc.dep, tc.dir, reads, known, tc.reads, tc.known)
			}
		})
	}
}
