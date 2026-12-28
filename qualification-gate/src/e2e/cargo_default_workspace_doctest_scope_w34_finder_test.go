package e2e_test

import "testing"

func TestDefaultCargoWorkspaceRunsOnlyEnabledDoctests(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("one member's enabled doctests cannot schedule another member's explicitly disabled doctests", func(t *testing.T) {
		j.clear()
		j.write("rust-toolchain.toml", pin)
		j.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"enabled\", \"other\"]\n"+release)
		j.write("enabled/Cargo.toml", crate("jrn_ws_enabled_doc")+"\n[lib]\ndoctest = true\n")
		j.write("enabled/src/lib.rs", "//! ```\n//! assert_eq!(2 + 2, 4);\n//! ```\npub fn fixture() {}\n")
		const marker = "the other member's doctest ran"
		j.write("other/src/lib.rs", "//! ```\n//! panic!(\""+marker+"\");\n//! ```\npub fn fixture() {}\n")
		const command = "cargo test --workspace --locked --offline --release"
		j.plan(planOf(nil, space("app", map[string]any{
			"kind": "cargo", "reads": []string{"Cargo.toml", "Cargo.lock", "enabled", "other"},
			"b": []string{command + " --no-run"}, "tests": []string{command},
		})))
		for _, flag := range []string{"false", "true"} {
			j.write("other/Cargo.toml", crate("jrn_ws_other_doc")+"\n[lib]\ndoctest = "+flag+"\n")
			cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
			j.commit("other member doctest=" + flag)
			if flag == "false" {
				j.ask(0, "build", "--workspace", "app")
				continue
			}
			contains(t, "the newly enabled doctest was run by default selection", j.say(1, "build", "--workspace", "app"), "the doctests failed", marker)
		}
	})
}
