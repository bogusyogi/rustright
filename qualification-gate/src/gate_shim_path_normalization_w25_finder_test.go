package main

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// The gate must not hand off to another Gate's shim merely because the same
// PATH entry was written with a trailing separator, dot, or Windows case.
func TestGateToolsOmitEquivalentNativeShimPaths(t *testing.T) {
	base := t.TempDir()
	shims := filepath.Join(base, "other-home", "bin", "native")
	actual := filepath.Join(base, "tool-home", "bin", "native-tools")
	for _, dir := range []string{shims, actual} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cargo"+exeSuffix), []byte("fixture only, never execute"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sep := string(os.PathSeparator)
	tests := map[string]string{"normal": shims, "trailing": shims + sep, "dot": shims + sep + "."}
	if runtime.GOOS == "windows" {
		tests["Windows mixed case"] = filepath.Join(base, "other-home", "BIN", "Native")
	}
	for name, entry := range tests {
		t.Run(name, func(t *testing.T) {
			t.Setenv("PATH", entry+string(os.PathListSeparator)+actual)
			if got := realTool("cargo"); got != filepath.Join(actual, "cargo"+exeSuffix) {
				t.Errorf("tool discovery selected a Gate shim over the actual tool: %q", got)
			}
			if got := filepath.SplitList(stepEnv(nil)["PATH"]); !slices.Equal(got, []string{actual}) {
				t.Errorf("execution environment should retain ordinary paths and remove only the Gate shim: %v", got)
			}
		})
	}
}
