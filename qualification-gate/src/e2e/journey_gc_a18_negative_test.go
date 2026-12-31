package e2e_test

import (
	"fmt"
	"testing"
)

// Mirror both L349 controls with resolver 3 and the production parallel planner.
// The frozen resolver 2 journey remains independently runnable.
func TestJourneyGCA18StandaloneNegatives(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	names := []string{"own_library", "own_asks", "own_uses", "own_quiet", "own_loud"}
	id := map[string]string{}
	list := ""
	for _, name := range names {
		id[name] = j.ownCrate(name)
		list += ", \"" + name + "\""
	}
	on := func(name, features string) string {
		return id[name] + " = { path = \"../" + name + "\"" + features + " }\n"
	}
	const extra = ", features = [\"extra\"]"
	// Each has a test of its own, as a crate that is compiled with others had.
	const tested = "\n#[cfg(test)]\nmod its {\n    #[test]\n    fn own() {\n        assert_ne!(module_path!(), \"\");\n    }\n}\n"
	feature := "\n[features]\nextra = []\n"
	j.write("own_library/Cargo.toml", crate(id["own_library"])+feature)
	j.write("own_library/src/lib.rs", "#[cfg(feature = \"extra\")]\npub fn extra() -> u32 {\n    9\n}\n"+tested)
	j.write("own_asks/Cargo.toml", crate(id["own_asks"])+"\n[dependencies]\n"+on("own_library", extra))
	j.write("own_asks/src/lib.rs", "pub fn asks() -> u32 {\n    "+id["own_library"]+"::extra()\n}\n"+tested)
	// The feature is asked for by its tests alone, so its lint, which reads the tests too, is clean and its build is not.
	j.write("own_uses/Cargo.toml", crate(id["own_uses"])+"\n[dependencies]\n"+on("own_library", "")+"\n[dev-dependencies]\n"+on("own_library", extra))
	j.write("own_uses/src/lib.rs", "pub fn uses() -> u32 {\n    "+id["own_library"]+"::extra()\n}\n"+tested)
	j.write("own_quiet/Cargo.toml", crate(id["own_quiet"])+feature)
	j.write("own_quiet/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n\n#[cfg(all(test, not(feature = \"extra\")))]\nmod tests {\n    #[test]\n    fn without_the_feature() {\n        assert_eq!(super::one(), 2);\n    }\n}\n"+tested)
	j.write("own_loud/Cargo.toml", crate(id["own_loud"])+"\n[dependencies]\n"+on("own_quiet", extra))
	j.write("own_loud/src/lib.rs", "pub fn loud() -> u32 {\n    "+id["own_quiet"]+"::one()\n}\n"+tested)
	j.write("Cargo.toml", "[workspace]\nresolver = \"3\"\nmembers = ["+list[2:]+"]\n"+release)
	j.write("rust-toolchain.toml", pin)
	j.write(".gate.toml", "parallel_tests = true\n")
	j.write(".gitignore", "target/\n")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	// failed is the first failed step of each crate of a build of these.
	failed := func(t *testing.T, crates ...string) map[string]string {
		t.Helper()
		asked := []string{"build"}
		for _, name := range crates {
			asked = append(asked, "--workspace", id[name])
		}
		doc, out := j.ask(1, asked...), map[string]string{}
		for _, name := range crates {
			steps, _ := at(doc, "build", "workspaces", id[name], "steps").([]any)
			for _, step := range steps {
				if at(step, "status") == "fail" && out[name] == "" {
					out[name] = fmt.Sprint(at(step, "name"))
				}
			}
			rows, _ := at(doc, "test", "outcomes").([]any)
			for _, row := range rows {
				if at(row, "workspace") == id[name] && at(row, "status") == "fail" && out[name] == "" {
					out[name] = "test"
				}
			}
		}
		return out
	}
	j.step("a feature its tests alone ask for does not build it", func(t *testing.T) {
		if got := failed(t, "own_library", "own_asks", "own_uses"); len(got) != 1 || got["own_uses"] != "build:1" {
			t.Errorf("the failed steps: %v, want build:1 of own_uses", got)
		}
	})
	j.step("a test that another crate's feature would leave out is run", func(t *testing.T) {
		if got := failed(t, "own_quiet", "own_loud"); len(got) != 1 || got["own_quiet"] != "test" {
			t.Errorf("the failed steps: %v, want the test of own_quiet", got)
		}
	})
}
