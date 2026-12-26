package main

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestWarmGoToolchainAvoidsUnneededCacheRootProbes(t *testing.T) {
	const pin = "go1.27.5"
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	native := filepath.Join(t.TempDir(), "native")
	if err := copyFile(exe, filepath.Join(native, "go"+exeSuffix)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", native+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, tc := range []struct {
		name    string
		cacheAt int
		want    []string
	}{
		{"warm configured", 0, []string{"native version", "candidate version"}},
		{"effective cache fallback", 1, []string{"native version", "effective root", "candidate version"}},
		{"default cache fallback", 2, []string{"native version", "effective root", "default root", "candidate version"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			roots := []string{t.TempDir(), t.TempDir(), t.TempDir()}
			trace := filepath.Join(t.TempDir(), "go trace")
			expect := filepath.Join(roots[tc.cacheAt], "golang.org", "toolchain@v0.0.1-"+pin+"."+runtime.GOOS+"-"+runtime.GOARCH, "bin", "go"+exeSuffix)
			if err := copyFile(exe, expect); err != nil {
				t.Fatal(err)
			}
			env := Env{"GOMODCACHE": roots[0], "FINDER_GO_LAZY_TRACE": trace, "FINDER_GO_LAZY_EFFECTIVE": roots[1], "FINDER_GO_LAZY_DEFAULT": roots[2], "SystemRoot": os.Getenv("SystemRoot")}
			got, why := fetchGoBin(pin, env, now()+30)
			if got != expect || why != "" {
				t.Fatalf("must verify and use the exact warm binary %q, got %q: %s", expect, got, why)
			}
			if got := strings.Split(strings.TrimSpace(readText(trace)), "\n"); !slices.Equal(got, tc.want) {
				t.Fatalf("unexpected/misordered subprocess probes: %q, want %q", got, tc.want)
			}
		})
	}
}
