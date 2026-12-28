package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Cargo's default targets respect test=false. Explicit --lib / --bins select
// their target classes independently of that default. A default library from
// one package cannot prove that every selected workspace library ran.
func TestDefaultRetentionDoesNotCertifyMissingExplicitWorkspaceTargets(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ kind, flag, path, target string }{
		{"lib", "--lib", "src/lib.rs", "[lib]\ntest = false\n"},
		{"bin", "--bins", "src/main.rs", "[[bin]]\nname = \"fails\"\ntest = false\n"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			dir := t.TempDir()
			put := func(path, body string) {
				t.Helper()
				file := filepath.Join(dir, filepath.FromSlash(path))
				if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			put("Cargo.toml", "[workspace]\nresolver = \"3\"\nmembers = [\"passes\", \"fails\"]\n")
			put("passes/Cargo.toml", "[package]\nname = \"passes\"\nversion = \"0.1.0\"\nedition = \"2024\"\n")
			put("passes/src/lib.rs", "#[test] fn pass() {}\n")
			put("fails/Cargo.toml", "[package]\nname = \"fails\"\nversion = \"0.1.0\"\nedition = \"2024\"\n"+tc.target)
			put("fails/"+tc.path, "fn main() {}\n#[test] fn fail() { panic!(\"should run explicitly\"); }\n")

			producer, ok := parseCargoTest("cargo test --workspace --release --no-run")
			if !ok {
				t.Fatal("unrecognized fixture producer")
			}
			consumer := "cargo test --workspace --release " + tc.flag
			explicit, ok := parseCargoTest(consumer + " --no-run")
			if !ok {
				t.Fatal("unrecognized explicit fixture producer")
			}
			yes, no := true, false
			passing := testExe{Name: "passes", Kind: "lib", Test: &yes, Exe: self, Dir: "passes", Pkg: "passes"}
			disabled := testExe{Name: "fails", Kind: tc.kind, Test: &no, Exe: self, Dir: "fails", Pkg: "fails"}
			all := map[string]testSet{producer.key(): {Exes: []testExe{passing}}}
			store := func() {
				t.Helper()
				if err := writeJSON(testExesFile(dir), all); err != nil {
					t.Fatal(err)
				}
			}
			store()
			if code, log := runW3CargoFixture(t, dir, "cargo test --workspace --release"); code != 0 || !strings.Contains(log, "test number") {
				t.Fatalf("default same-scope control must execute and pass: exit %d\n%s", code, log)
			}
			if code, log := runW3CargoFixture(t, dir, consumer); code == 0 {
				t.Errorf("partial default evidence passed explicit %s without the second target: exit %d\n%s", tc.flag, code, log)
			}
			targets := []testExe{disabled}
			if tc.kind == "lib" {
				targets = append([]testExe{passing}, targets...)
			}
			all[explicit.key()] = testSet{Exes: targets}
			store()
			if code, log := runW3CargoFixture(t, dir, consumer); code != 101 || !strings.Contains(log, "the shop is shut") {
				t.Fatalf("exact-scope control must execute the added target and fail: exit %d\n%s", code, log)
			}
		})
	}
}
