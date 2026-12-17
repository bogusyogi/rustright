package sourcecheck

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The checker reads this candidate's source and needs no subprocess: a formatted tree passes with no tool on PATH,
// and an unformatted file fails by name.
func TestPrebuiltCheckNeedsNoToolsAndRejectsUnformattedSource(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
	}
	good := "package app\n\nfunc value() int { return 1 }\n"
	write("main.go", good)
	write("main_test.go", "package app\n\nimport \"testing\"\n\nfunc TestValue(t *testing.T) {}\n")
	t.Setenv("PATH", t.TempDir())
	var out bytes.Buffer
	if !Check(dir, &out) {
		t.Fatalf("prebuilt checker needs a tool: %s", &out)
	}
	write("main.go", strings.Replace(good, "func value() int { return 1 }", "func value() int {return 1}", 1))
	out.Reset()
	if Check(dir, &out) || !strings.Contains(out.String(), "gofmt      FAIL") {
		t.Fatalf("unformatted source passed: %s", &out)
	}
	if names, err := DeclaredTests(filepath.Join(dir, "*_test.go")); err != nil || !names["TestValue"] || len(names) != 1 {
		t.Fatalf("declared tests: %v %v", names, err)
	}
}
