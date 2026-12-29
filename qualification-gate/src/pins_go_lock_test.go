package main

import (
	"archive/zip"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveGoPinsStagesNativeSumsWithoutTouchingCheckout(t *testing.T) {
	root := t.TempDir()
	repo, work, proxy := filepath.Join(root, "app"), filepath.Join(root, "stage"), filepath.Join(root, "proxy")
	write := func(name, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const dep = "example.com/dependency"
	const oldMod = "module example.com/app\n\ngo 1.21\n\nrequire example.com/dependency v0.1.0\n"
	const newMod = "module example.com/app\n\ngo 1.21\n\nrequire example.com/dependency v0.2.0\n"
	write(filepath.Join(repo, "qa", "go.mod"), oldMod)
	write(filepath.Join(repo, "qa", "main.go"), "package main\nimport _ \"example.com/dependency\"\nfunc main() {}\n")
	write(filepath.Join(work, "go.mod"), newMod)
	prefix := filepath.Join(proxy, "example.com", "dependency", "@v")
	const depMod = "module example.com/dependency\n\ngo 1.21\n"
	write(filepath.Join(prefix, "v0.2.0.mod"), depMod)
	write(filepath.Join(prefix, "v0.2.0.info"), `{"Version":"v0.2.0","Time":"2026-12-28T00:00:00Z"}`)
	zf, err := os.Create(filepath.Join(prefix, "v0.2.0.zip"))
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	for name, content := range map[string]string{"go.mod": depMod, "dep.go": "package dependency\n"} {
		w, err := zw.Create(dep + "@v0.2.0/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprint(w, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zf.Close(); err != nil {
		t.Fatal(err)
	}
	proxyURL := (&url.URL{Scheme: "file", Path: "/" + strings.TrimLeft(filepath.ToSlash(proxy), "/")}).String()
	t.Setenv("GOPROXY", proxyURL)
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOPRIVATE", "none")
	t.Setenv("GONOPROXY", "none")
	cache := filepath.Join(root, "module-cache")
	t.Setenv("GOMODCACHE", cache)
	// The real module downloader makes packages read-only. Only this test's
	// private cache is made writable for TempDir cleanup.
	t.Cleanup(func() {
		err := filepath.Walk(cache, func(name string, info os.FileInfo, err error) error {
			if os.IsNotExist(err) {
				return nil
			}
			if err != nil || info.Mode()&os.ModeSymlink != 0 {
				return err
			}
			if info.IsDir() {
				return os.Chmod(name, 0o700)
			}
			return os.Chmod(name, 0o600)
		})
		if err != nil {
			t.Error(err)
		}
	})
	t.Setenv("GOCACHE", filepath.Join(root, "build-cache"))
	t.Setenv("GOWORK", "auto")
	t.Setenv("GOTOOLCHAIN", "local")
	log := filepath.Join(root, "logs", "resolve.log")
	if err := resolveGoPins(repo, "qa/go.mod", work, log, &Config{}, now()+60); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := read(filepath.Join(work, "go.sum")); !strings.Contains(got, dep+" v0.2.0 h1:") || !strings.Contains(got, dep+" v0.2.0/go.mod h1:") {
		t.Fatalf("native sum missing from staged module: %q", got)
	}
	if got := read(filepath.Join(work, "go.mod")); got != newMod {
		t.Fatalf("staged module changed unexpectedly: %q", got)
	}
	if got := read(filepath.Join(repo, "qa", "go.mod")); got != oldMod {
		t.Fatalf("live go.mod changed: %q", got)
	}
	if _, err := os.Stat(filepath.Join(repo, "qa", "go.sum")); !os.IsNotExist(err) {
		t.Fatalf("live go.sum created: %v", err)
	}
	if got := read(log); !strings.Contains(got, "go mod tidy") {
		t.Fatalf("native resolver command not logged: %q", got)
	}
}

func TestResolveGoPinsRejectsUnsafePaths(t *testing.T) {
	root := t.TempDir()
	repo, work := filepath.Join(root, "app"), filepath.Join(root, "stage")
	for _, dir := range []string{repo, work} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/app\n\ngo 1.21\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ file, stage string }{
		{"../app/go.mod", work},
		{"qa/../go.mod", work},
		{filepath.Join(repo, "go.mod"), work},
		{"go.mod", repo},
	} {
		if err := resolveGoPins(repo, tc.file, tc.stage, filepath.Join(root, "resolve.log"), &Config{}, now()+30); err == nil {
			t.Errorf("accepted unsafe file %q, stage %q", tc.file, tc.stage)
		}
	}
}
