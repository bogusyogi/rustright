//go:build !gate_managed

// This baseline runs Cargo before any gate controls it. Standalone qualification
// runs the full test. Managed Go QA forbids ambient native compilation.
package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// RR-01 (c), Revision 3 of 12 December 2026: cargo#12516 and #17312. Two sources of one local package (the same
// name, version and path from the workspace's root) with different results, built in one shared build folder. Raw
// Cargo's behaviour is recorded as found; the gate must refuse the second source rather than let it take the
// first one's units.
func TestRR01TwoSourcesOfOneLocalPackageAreNotMixedInTheSharedBuildFolder(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	source := func(dir, says string) {
		_ = os.MkdirAll(filepath.Join(dir, "src"), 0o755)
		for rel, text := range map[string]string{
			"Cargo.toml":  "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
			"src/main.rs": "fn main() {\n    println!(\"" + says + "\");\n}\n",
		} {
			if err := os.WriteFile(filepath.Join(dir, rel), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		cargoIn(b, dir, "generate-lockfile", "--offline")
	}
	run := func(exe string) string {
		out, _ := exec.Command(exe).Output()
		return strings.TrimSpace(string(out))
	}

	// Raw Cargo, outside the gate: one build folder, two outputs folders.
	shared := filepath.Join(b.tmp, "raw-build")
	for _, side := range []string{"one", "two"} {
		dir := filepath.Join(b.tmp, "raw", side)
		source(dir, side)
		c := exec.Command("cargo", "build", "--release", "--offline", "--locked")
		c.Dir, c.Env = dir, append(b.envList(), "CARGO_BUILD_BUILD_DIR="+shared, "CARGO_TARGET_DIR="+filepath.Join(dir, "out"))
		raw, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("raw cargo in %s: %v\n%s", side, err, raw)
		}
		t.Logf("raw cargo, %s: %s", side, strings.Join(strings.Fields(string(raw)), " "))
	}
	got := run(filepath.Join(b.tmp, "raw", "two", "out", "release", "app"+exeExt))
	t.Logf("RR-01 (c) raw Cargo: the second source's program says %q (its own source says \"two\")", got)
	units, _ := filepath.Glob(filepath.Join(shared, "release", "build", "app", "*"))
	t.Logf("RR-01 (c) raw Cargo: %d unit folders of app in the shared build folder: %v", len(units), units)

	// Through the gate: two repositories, each the package at its root.
	repos := []string{filepath.Join(b.tmp, "r-one"), filepath.Join(b.tmp, "r-two")}
	for i, dir := range repos {
		_ = os.MkdirAll(dir, 0o755)
		b.gitIn(dir, "init", "-q")
		b.gitIn(dir, "config", "user.email", "e2e@orthic.local")
		b.gitIn(dir, "config", "user.name", "E2E")
		b.gitIn(dir, "config", "core.autocrlf", "false")
		b.gitIn(dir, "config", "commit.gpgsign", "false")
		source(dir, []string{"one", "two"}[i])
		cfg, _ := json.Marshal(withStandard(map[string]any{
			"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
			"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src", "Cargo.toml", "Cargo.lock"}, "b": []string{"cargo build --release --locked --offline"}}},
		}))
		_ = os.WriteFile(filepath.Join(dir, "gate.json"), cfg, 0o644)
		_ = os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("target/\n"), 0o644)
		b.gitIn(dir, "add", "-A")
		b.gitIn(dir, "commit", "-q", "-m", "app")
	}
	b.startServices()
	result := func(dir string) map[string]any {
		reply := askIn(t, b, dir, "b")
		ids := jobIDs(reply)
		if len(ids) != 1 {
			t.Fatalf("the request in %s: %v", dir, reply)
		}
		_, _, _ = b.gate(append([]string{"wait", "--timeout", "300"}, ids...)...)
		return jobResult(b, ids[0])
	}
	if first := result(repos[0]); first["status"] != "pass" {
		t.Fatalf("the first source: %v", first)
	}
	second := result(repos[1])
	refused := false
	for _, s := range second["steps"].([]any) {
		step := s.(map[string]any)
		refused = refused || (step["name"] == "identity" && step["reason"] == "local-identity")
	}
	if second["status"] != "fail" || !refused {
		t.Fatalf("the second source of app 0.1.0 at the root was not refused: %v", second)
	}
	t.Logf("RR-01 (c) gate: %s", fmt.Sprint(second["steps"]))
}
