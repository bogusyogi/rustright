package sourcecheck

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The checker reads this candidate's source/catalog and needs no subprocess. One fixture then changes the
// source and the declared test independently, so either weakening of catalog validation is observable.
func TestPrebuiltCheckNeedsNoToolsAndRejectsDrift(t *testing.T) {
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
	write("selfcheck/mutations.json", `[{"name":"value","file":"main.go","changes":[{"old":"func value() int { return 1 }","new":"func value() int { return 2 }"}],"where":"unit","tests":["TestValue"]}]`)
	t.Setenv("PATH", t.TempDir())
	var out bytes.Buffer
	if !Check(dir, &out) {
		t.Fatalf("prebuilt checker needs a tool: %s", &out)
	}
	write("main.go", strings.Replace(good, "return 1", "return 3", 1))
	out.Reset()
	if Check(dir, &out) || !strings.Contains(out.String(), "mutations  FAIL") {
		t.Fatalf("stale source passed: %s", &out)
	}
	write("main.go", good)
	write("main_test.go", "package app\n")
	out.Reset()
	if Check(dir, &out) || !strings.Contains(out.String(), "mutations  FAIL") {
		t.Fatalf("missing test passed: %s", &out)
	}
}
