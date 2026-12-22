package e2e_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func requireCargo(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Fatal("cargo is not installed: a failure on the SSOT list would go untested")
	}
}

func cargoIn(b *envBox, dir string, args ...string) {
	b.t.Helper()
	c := exec.Command("cargo", args...)
	c.Dir, c.Env = dir, b.envList()
	if out, err := c.CombinedOutput(); err != nil {
		b.t.Fatalf("cargo %v in %s: %v\n%s", args, dir, err, out)
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

func unitsOf(b *envBox, pkg string) []string {
	found, _ := filepath.Glob(filepath.Join(b.buildDir(), "release", "build", pkg, "*"))
	return found
}
