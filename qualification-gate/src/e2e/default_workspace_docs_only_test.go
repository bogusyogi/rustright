package e2e_test

import "testing"

func TestVirtualWorkspaceSelectsDefaultDoctestOnlyMember(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("only the default member's enabled doctest must run", func(t *testing.T) {
		j.clear()
		j.write("rust-toolchain.toml", pin)
		j.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"selected\", \"other\"]\ndefault-members = [\"selected\"]\n"+release)
		for _, member := range []string{"selected", "other"} {
			j.write(member+"/Cargo.toml", crate("jrn_doc_"+member)+"\n[lib]\ntest = false\ndoctest = true\n")
		}
		j.write("other/src/lib.rs", "//! ```\n//! panic!(\"nondefault member ran\");\n//! ```\n")
		j.write("selected/src/lib.rs", "//! ```\n//! assert_eq!(2+2,4);\n//! ```\n")
		const command = "cargo test --locked --offline --release"
		j.plan(planOf(nil, space("app", map[string]any{
			"kind": "cargo", "reads": []string{"Cargo.toml", "Cargo.lock", "selected", "other"},
			"b": []string{command + " --no-run"}, "tests": []string{command},
		})))
		cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
		j.commit("passing default member")
		j.ask(0, "build", "--workspace", "app")
		j.write("selected/src/lib.rs", "//! ```\n//! panic!(\"default member ran\");\n//! ```\n")
		j.commit("failing default member")
		contains(t, "default doctest failure", j.say(1, "build", "--workspace", "app"), "the doctests failed", "default member ran")
		const named = command + " -p jrn_doc_other@0.1.0"
		j.plan(planOf(nil, space("app", map[string]any{
			"kind": "cargo", "reads": []string{"Cargo.toml", "Cargo.lock", "selected", "other"},
			"b": []string{named + " --no-run"}, "tests": []string{named},
		})))
		j.commit("select the other doctest-only package by name")
		contains(t, "named doctest failure", j.say(1, "build", "--workspace", "app"), "the doctests failed", "nondefault member ran")
	})
}
