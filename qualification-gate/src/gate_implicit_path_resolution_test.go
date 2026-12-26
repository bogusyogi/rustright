package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNativeToolSelectionRequiresANamedDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	const tool = "gate-resolution-fixture"
	name := tool + exeSuffix
	if err := os.Mkdir("tools", 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{name, filepath.Join("tools", name)} {
		if err := os.WriteFile(p, []byte("inert resolver fixture"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sep := string(os.PathListSeparator)
	t.Run("no current-directory fallback", func(t *testing.T) {
		for _, path := range []string{"", "missing" + sep + sep + "absent", "."} {
			t.Setenv("PATH", path)
			if got := realTool(tool); got != "" {
				t.Errorf("PATH %q selected the current directory: %q", path, got)
			}
		}
	})
	t.Run("named relative directory", func(t *testing.T) {
		want, err := filepath.Abs(filepath.Join("tools", name))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"tools", "./tools", "missing" + sep + sep + "tools", "." + sep + "tools"} {
			t.Setenv("PATH", path)
			if got := realTool(tool); got != want {
				t.Errorf("PATH %q: got %q, want named directory %q", path, got, want)
			}
		}
	})
}
