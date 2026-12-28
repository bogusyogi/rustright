package e2e_test

import "testing"

func TestDefaultRustDoctestRetainedWithoutNativeUnitHarness(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("a library may select doctests but opt out of native unit harnesses", func(t *testing.T) {
		j.clear()
		j.write("rust-toolchain.toml", pin)
		const marker = "native doctest without unit harness ran"
		j.write("src/lib.rs", "//! Example:\n//! ```\n//! panic!(\""+marker+"\");\n//! ```\npub fn fixture() {}\n")
		const command = "cargo test --locked --offline --release"
		j.plan(planOf(nil, space("app", map[string]any{
			"kind": "cargo", "reads": []string{"Cargo.toml", "Cargo.lock", "src"},
			"b": []string{command + " --no-run"}, "tests": []string{command},
		})))
		for _, flag := range []string{"false", "true"} {
			j.write("Cargo.toml", crate("jrn_docs_only_library")+release+"\n[lib]\ntest = false\ndoctest = "+flag+"\n")
			cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
			j.commit("library without native unit harness, doctest=" + flag)
			if flag == "false" {
				j.ask(0, "build", "--workspace", "app")
				continue
			}
			contains(t, "the sole selected doctest failed", j.say(1, "build", "--workspace", "app"), "the doctests failed", marker)
		}
	})
}
