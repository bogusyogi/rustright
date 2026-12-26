package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func goReadinessPATHFixture(t *testing.T, relative bool) {
	t.Helper()
	root := t.TempDir()
	bin, cwd := filepath.Join(root, "tools"), filepath.Join(root, "consumer")
	for _, dir := range []string{bin, cwd} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "go"+exeSuffix), raw, 0o755); err != nil {
		t.Fatal(err)
	}
	trace, settings := filepath.Join(root, "native-trace"), filepath.Join(root, "settings.json")
	if err := writeJSON(settings, M{"trace": trace}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	t.Setenv("FINDER_STAGED_NATIVE", settings)
	t.Setenv("PATH", either(relative, "tools", bin))
	env := stepEnv([]string{"FINDER_STAGED_NATIVE"}).with("GOENV", "off", "GOWORK", "off", "GOTOOLCHAIN", "local")
	if why := goReady(&Workspace{ID: "consumer", Toolchain: "go1.27.5"}, cwd, env, 30); why != "" {
		t.Fatalf("the native selection did not survive the contextual cwd: %s (queries %q)", why, readText(trace))
	}
	if got := strings.Fields(readText(trace)); !slices.Equal(got, []string{"selection", "workspace"}) {
		t.Fatalf("the chosen executable did not run in both actual locations: %v", got)
	}
	parts := filepath.SplitList(env["PATH"])
	if len(parts) == 0 || filepath.Clean(parts[0]) != filepath.Clean(bin) {
		t.Fatalf("the actual workspace PATH did not pin the same absolute directory: %q", env["PATH"])
	}
}

func TestGoReadinessKeepsTheSelectedAbsolutePath(t *testing.T) {
	goReadinessPATHFixture(t, false)
}
