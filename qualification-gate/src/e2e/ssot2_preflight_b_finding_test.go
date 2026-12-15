//go:build openfailure

// This file holds tests that FAIL at this commit, on purpose: the failure they replay still happens, and what the
// gate should do instead has not been decided. They are compiled and run only with `-tags openfailure`
// (go test -tags openfailure -run '^TestL155' ./e2e), so the ordinary suite stays usable. Nothing reads their
// absence from an ordinary run as a pass.

package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ssot2PreflightBHostLibraryApp is a Cargo workspace whose sys-style crate (`gdk_sys`) needs a system library.
// Its build script says the library is missing when `missing` is set, as pkg-config does for GTK. A second crate
// it depends on (`deps_first`) stands for the hundreds of crates that compile first: its build script leaves a
// marker file, so "work was scheduled and done before the library was reported" is a file, not an opinion.
func ssot2PreflightBHostLibraryApp(b *envBox, missing bool) string {
	b.t.Helper()
	marker := filepath.Join(b.tmp, "deps-first-built")
	_ = os.Remove(marker)
	b.write("Cargo.toml", "[workspace]\nmembers = [\"deps_first\", \"gdk_sys\"]\nresolver = \"2\"\n")
	b.write("deps_first/Cargo.toml", "[package]\nname = \"deps_first\"\nversion = \"0.1.0\"\nedition = \"2021\"\nbuild = \"build.rs\"\n")
	b.write("deps_first/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	b.write("deps_first/build.rs", "// arm: "+fmt.Sprint(missing)+"\nfn main() {\n    std::fs::write("+q(marker)+", \"built\").unwrap();\n}\n")
	// Build scripts can race normal dependencies. The failing script must
	// depend on deps_first itself, so the marker always precedes its exit.
	b.write("gdk_sys/Cargo.toml", "[package]\nname = \"gdk_sys\"\nversion = \"0.1.0\"\nedition = \"2021\"\nbuild = \"build.rs\"\n\n[dependencies]\ndeps_first = { path = \"../deps_first\" }\n\n[build-dependencies]\ndeps_first = { path = \"../deps_first\" }\n")
	b.write("gdk_sys/src/lib.rs", "pub fn two() -> u32 {\n    deps_first::one() + 1\n}\n")
	script := "fn main() {\n    println!(\"cargo:rerun-if-changed=build.rs\");\n}\n"
	if missing {
		script = "fn main() {\n    eprintln!(\"The system library `gtk+-3.0` required by crate `gdk-sys` was not found.\");\n    std::process::exit(1);\n}\n"
	}
	b.write("gdk_sys/build.rs", script)
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass"), "reads": []string{"deps_first", "gdk_sys", "Cargo.toml", "Cargo.lock"}}},
		"workspaces": []map[string]any{{"id": "main", "dir": ".", "reads": []string{"deps_first", "gdk_sys", "Cargo.toml", "Cargo.lock"}, "b": []string{"cargo check --workspace --locked --release"}}},
	})
	b.commit("a sys crate whose system library is " + map[bool]string{true: "missing", false: "present"}[missing])
	return marker
}

// L155 (open finding): the Linux host lacked GTK and the build failed in `gdk-sys` after 432 crates. Two halves:
// the missing library must be reported before any native work is scheduled, and the job's outcome must say the
// machine (infrastructure), not the code. Today the gate does neither: a step list has no way to name a host
// library (gate.json has no such field, preflight only looks programs up), every failed build step is
// `code-failure`, and the crates before the sys crate are compiled first.
func TestL155AMissingHostLibraryIsReportedAsTheMachinesBeforeAnyNativeWorkIsScheduled(t *testing.T) {
	b := newBox(t)
	b.env["RUSTUP_AUTO_INSTALL"] = "0"

	// Good arm: with the library present the crates compile (the marker proves the work ran) and the job passes.
	marker := ssot2PreflightBHostLibraryApp(b, false)
	if code, reply := b.ciJSON("b"); code != 0 || reply["final"] != "pass" {
		t.Fatalf("the sys crate with its library present: %d %v", code, reply)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the good arm did not compile the first crate: %v", err)
	}

	// Defect arm: the library is missing.
	marker = ssot2PreflightBHostLibraryApp(b, true)
	code, reply := b.ciJSON("b")
	results, _ := reply["results"].([]any)
	if code != 0 && len(results) == 0 && fmt.Sprint(reply["jobs"]) == "[]" &&
		strings.Contains(fmt.Sprint(reply), "gtk+-3.0") && fmt.Sprint(reply["outcome"]) == "infrastructure" {
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("unexpected dependency work before refusal: %v", err)
		}
		return
	}
	if code == 0 || len(results) != 1 {
		t.Fatalf("the sys crate with its library missing: %d %v", code, reply)
	}
	result := results[0].(map[string]any)
	if step := lastStep(result); !strings.Contains(step["tail"].(string), "was not found") {
		t.Fatalf("the build did not stop for the missing library: %v", step)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("native work was scheduled and run (the crate compiled before it) before the missing library was reported")
	}
	if result["outcome"] != "infrastructure" {
		t.Errorf("the missing host library ends as the outcome %q, a failure of the code; it is the machine's (infrastructure)", result["outcome"])
	}
}

// L175 (open finding): the same Node-wrapped Cargo, asked to clean the build folder or to compile into a folder of
// its own choosing. A step LINE that does either is refused before anything runs (TestL175EveryCommand...), and the
// profile is held at the compiler for a script, but the two other rules of the policy are not held inside a script:
// `cargo clean` through the script runs (and wipes the gate's target folder, so the step fails afterwards with a
// persistence error and not the policy's words), and `--target-dir <folder>` through the script passes and compiles
// into that folder.
func TestL175ANodeWrappedCargoCannotCleanTheBuildFolderOrCompileIntoAFolderOfItsOwn(t *testing.T) {
	b := newBox(t)
	b.env["RUSTUP_AUTO_INSTALL"] = "0"
	outside := filepath.Join(b.tmp, "outside-target")

	// Good arm: the release check through the script compiles in the gate's folder.
	ssot2PreflightBNodeApp(b, "tools/cargo.mjs check --workspace --locked --release")
	b.commit("a node-wrapped release check")
	if code, reply := b.ciJSON("b"); code != 0 || reply["final"] != "pass" {
		t.Fatalf("the wrapped release check: %d %v", code, reply)
	}

	// Defect arm 1: the script cleans.
	ssot2PreflightBNodeApp(b, "tools/cargo.mjs clean")
	b.write("core/src/lib.rs", "pub fn two() -> u32 {\n    21\n}\n")
	b.commit("a node-wrapped cargo clean")
	code, reply := b.ciJSON("b")
	results, _ := reply["results"].([]any)
	if code != 1 || len(results) != 1 {
		t.Fatalf("the wrapped clean: %d %v", code, reply)
	}
	tail := fmt.Sprint(lastStep(results[0].(map[string]any))["tail"])
	if !strings.Contains(tail, "must not clean") && !strings.Contains(tail, "refused") {
		t.Errorf("a script's `cargo clean` ran before anything refused it; the step ended with: %s", tail)
	}

	// Defect arm 2: the script compiles into a folder of its own.
	ssot2PreflightBNodeApp(b, "tools/cargo.mjs check --workspace --locked --release --target-dir "+outside)
	b.write("core/src/lib.rs", "pub fn two() -> u32 {\n    22\n}\n")
	b.commit("a node-wrapped compile into its own target folder")
	code, reply = b.ciJSON("b")
	if _, err := os.Stat(outside); err == nil {
		t.Errorf("a script's --target-dir made a build folder outside the gate's (%s); the request ended %d %v", outside, code, reply["final"])
	}
}
