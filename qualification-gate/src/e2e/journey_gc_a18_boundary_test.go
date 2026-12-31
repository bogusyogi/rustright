package e2e_test

import "testing"

// --lib verification cannot protect a bin-only consumer. Its tests ask for
// extra legitimately, while its production binary relies on an undeclared API.
func TestJourneyGCA18BinaryFeatureBoundary(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	shared, binary, enabler := j.ownCrate("boundary_shared"), j.ownCrate("boundary_binary"), j.ownCrate("boundary_enabler")
	plain := shared + " = { path = \"../shared\" }"
	extra := shared + " = { path = \"../shared\", features = [\"extra\"] }"
	j.write("shared/Cargo.toml", crate(shared)+"\n[features]\nextra = []\n")
	j.write("shared/src/lib.rs", "#[cfg(feature = \"extra\")]\npub fn extra() -> u32 {\n    7\n}\n")
	j.write("binary/Cargo.toml", crate(binary, plain)+"\n[dev-dependencies]\n"+extra+"\n")
	j.write("binary/src/main.rs", "fn main() {\n    println!(\"{}\", "+shared+"::extra());\n}\n")
	j.write("enabler/Cargo.toml", crate(enabler, extra))
	j.write("enabler/src/lib.rs", "pub fn enabled() -> u32 {\n    "+shared+"::extra()\n}\n")
	j.write("Cargo.toml", "[workspace]\nresolver = \"3\"\nmembers = [\"shared\", \"binary\", \"enabler\"]\n"+release)
	j.write("rust-toolchain.toml", pin)
	j.write(".gate.toml", "parallel_tests = true\n")
	j.write(".gitignore", "target/\n")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	sha := j.commit("a binary uses an undeclared production feature")
	code, doc := gateJSON(t, j.envBox, "build", "--commit", sha, "--workspace", enabler, "--workspace", binary)
	for id, want := range map[string]string{binary: "fail", enabler: "pass"} {
		steps, _ := at(doc, "build", "workspaces", id, "steps").([]any)
		var got any
		for _, step := range steps {
			if at(step, "name") == "build:1" {
				got = at(step, "status")
			}
		}
		// A production failure ends the compile lane. A later clean
		// package can still be pending, but cannot inherit the failure.
		if id == enabler && got == "not-run" {
			continue
		}
		if code != 1 || got != want {
			t.Errorf("GC-A18: binary boundary %s build:1 = %v, exit %d, want %s & exit 1", id, got, code, want)
		}
	}
	j.ask(0, "build", "--commit", sha, "--workspace", enabler)
	j.ask(0, "stored", "--commit", sha, "--to", "build", "--workspace", enabler)
	code, doc = gateJSON(t, j.envBox, "stored", "--commit", sha, "--to", "build", "--workspace", binary)
	if code == 0 || at(doc, "workspaces", binary, "build_status") == "pass" {
		t.Errorf("GC-A18: invalid binary acquired a pass after a clean sibling build")
	}
}
