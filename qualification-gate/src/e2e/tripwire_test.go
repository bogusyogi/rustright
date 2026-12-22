package e2e_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Stage 1 compiles nothing: a check row that builds is stopped by the tripwire, and one that only asks the toolchain
// questions (cargo metadata, rustc -vV) passes.
func TestTripwireRefusesCompileInPreflight(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	b.write("Cargo.toml", "[package]\nname = \"trip\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	reads := []string{"src", "Cargo.toml", "Cargo.lock"}
	b.writeConfig(map[string]any{"checks": []map[string]any{
		{"id": "builds", "cmd": "cargo build --release --locked --offline", "reads": reads},
		{"id": "metadata", "cmd": "cargo metadata --locked --offline --format-version 1", "reads": reads},
		{"id": "version", "cmd": "rustc -vV", "reads": reads},
	}})
	b.commit("checks that build and checks that ask")
	code, doc := gateJSON(t, b, "preflight", "--json")
	status, tail := map[string]string{}, ""
	for _, c := range doc["checks"].([]any) {
		row := c.(map[string]any)
		status[row["id"].(string)] = row["status"].(string)
		if row["id"] == "builds" {
			tail = readText(t, row["log"].(string))
		}
	}
	if code != 1 || status["builds"] != "fail" || !strings.Contains(tail, "preflight compiles no Rust") || status["metadata"] != "pass" || status["version"] != "pass" {
		t.Fatalf("the tripwire: %v\n%s", status, tail)
	}
}

// Stage 2 sets an empty RUSTC_WRAPPER: a wrapper block an earlier gate left in Cargo's config does not stop a build.
func TestTripwireStageTwoBypassesAStaleCargoWrapper(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	b.write("Cargo.toml", "[package]\nname = \"trip\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	stale := "# simple-gate: begin (added by `gate standin block`)\n[build]\nrustc-wrapper = \"" + filepath.ToSlash(filepath.Join(b.tmp, "gone", "gate-rustc")) + "\"\n# simple-gate: end\n"
	if err := os.WriteFile(filepath.Join(b.cargoHome, "config.toml"), []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src", "Cargo.toml", "Cargo.lock"},
			"b": []string{"cargo build --release --locked --offline", "cargo test --release --locked --offline --no-run"}}},
	})
	b.commit("a crate, and a stale wrapper block in Cargo's config")
	if code, doc := gateJSON(t, b, "build", "--workspace", "app", "--json"); code != 0 || doc["status"] != "pass" {
		t.Fatalf("a stale wrapper stopped the build: %d %v", code, doc)
	}
	if code, out, _ := b.gate("standin", "unblock"); code != 0 || !strings.Contains(out, "removed") {
		t.Fatalf("gate standin unblock: %d %s", code, out)
	}
	if raw, _ := os.ReadFile(filepath.Join(b.cargoHome, "config.toml")); strings.Contains(string(raw), "rustc-wrapper") {
		t.Fatalf("the block is still there: %s", raw)
	}
}

// L295: anything that compiles Rust outside Gate fails, wherever it would have put it; Gate's own build does not.
func TestACompileOutsideGateIsRefusedOnTheWholeMachine(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	b.write("Cargo.toml", "[package]\nname = \"stray\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.writeConfig(map[string]any{"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src", "Cargo.toml", "Cargo.lock"},
		"b": []string{"cargo build --release --locked --offline", "cargo test --release --locked --offline --no-run"}}}})
	b.commit("a crate")
	if err := os.WriteFile(filepath.Join(b.cargoHome, "config.toml"), []byte("[net]\nretry = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // again changes nothing
		if code, out, errOut := b.gate("standin", "block", b.cargoHome); code != 0 {
			t.Fatalf("gate standin block: %d %s %s", code, out, errOut)
		}
	}
	raw := readText(t, filepath.Join(b.cargoHome, "config.toml"))
	if strings.Count(raw, "rustc-wrapper") != 1 || !strings.Contains(raw, "retry = 1") {
		t.Fatalf("the block in Cargo's config: %s", raw)
	}
	if _, out, _ := b.gate("doctor"); !strings.Contains(out, "ok    compiles outside Gate are refused") {
		t.Fatalf("gate doctor does not say it: %s", out)
	}
	for _, args := range [][]string{{"build", "--offline"}, {"check", "--offline"}, {"test", "--offline", "--no-run"}, {"build", "--offline", "--target-dir", filepath.Join(b.tmp, "elsewhere")}} {
		c := exec.Command("cargo", args...)
		c.Dir = b.repo
		for _, pair := range b.envList() { // a plain shell: no wrapper of Gate's
			if !strings.HasPrefix(pair, "RUSTC_W") && !strings.HasPrefix(pair, "GATE_") {
				c.Env = append(c.Env, pair)
			}
		}
		if out, err := c.CombinedOutput(); err == nil || !strings.Contains(string(out), "started outside Gate and is refused") {
			t.Errorf("cargo %v outside Gate: %v\n%s", args, err, out)
		}
	}
	if code, out, errOut := b.gate("build", "--workspace", "app"); code != 0 {
		t.Fatalf("Gate's own build beside the block: %d %s %s", code, out, errOut)
	}
}
