package e2e_test

import (
	"os"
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
	b.startServices()
	_, reply := b.runJSON("check")
	checks, _ := classA(reply)
	status := map[string]string{}
	var tail string
	for _, c := range checks {
		status[c["id"].(string)] = c["status"].(string)
		if c["id"] == "builds" {
			tail, _ = c["tail"].(string)
		}
	}
	if status["builds"] != "fail" || !strings.Contains(tail, "preflight compiles no Rust") || status["metadata"] != "pass" || status["version"] != "pass" {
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
	stale := "# simple-gate: begin (added by `gate standin block`)\n[build]\nrustc-wrapper = \"" + filepath.Join(b.tmp, "gone", "gate-rustc") + "\"\n# simple-gate: end\n"
	if err := os.WriteFile(filepath.Join(b.cargoHome, "config.toml"), []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "app", "dir": ".", "reads": []string{"src", "Cargo.toml", "Cargo.lock"},
			"b": []string{"cargo build --release --locked --offline"}}},
	})
	b.commit("a crate, and a stale wrapper block in Cargo's config")
	b.startServices()
	_, reply := b.runJSON("b", "--workspace", "app")
	if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("a stale wrapper stopped the build: %d %v", code, results)
	}
	if code, out, _ := b.gate("standin", "unblock"); code != 0 || !strings.Contains(out, "removed") {
		t.Fatalf("gate standin unblock: %d %s", code, out)
	}
	if raw, _ := os.ReadFile(filepath.Join(b.cargoHome, "config.toml")); strings.Contains(string(raw), "rustc-wrapper") {
		t.Fatalf("the block is still there: %s", raw)
	}
}
