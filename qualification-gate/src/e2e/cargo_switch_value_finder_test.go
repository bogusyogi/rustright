package e2e_test

import "testing"

func TestMalformedCargoSwitchCannotPassWithRetainedExecutable(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("a bare target flag runs a retained test but the same flag with a value cannot pass", func(t *testing.T) {
		j.clear()
		j.write("Cargo.toml", crate("jrn_switch_value")+release)
		j.write("rust-toolchain.toml", pin)
		j.write("src/lib.rs", "#[test] fn witness() {}\n")
		cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
		const valid = "cargo test --release --locked --offline --lib"
		plan := func(consumer string) {
			j.plan(planOf(nil, space("app", map[string]any{
				"kind": "cargo", "reads": []string{"Cargo.toml", "Cargo.lock", "src"},
				"b": []string{valid + " --no-run"}, "tests": []string{consumer},
			})))
		}
		plan(valid)
		j.commit("prepare the valid retained library test")
		good := j.ask(0, "build", "--workspace", "app")
		if actual := at(good, "test", "outcomes", 0, "status"); actual != "pass" {
			t.Fatalf("bare Cargo library selector did not run: %v", good)
		}
		plan(valid + "=no")
		j.commit("add a value to a Cargo switch that takes none")
		code, doc := gateJSON(t, j.envBox, "build", "--workspace", "app", "--json")
		if code == 0 || at(doc, "test", "outcomes", 0, "status") == "pass" {
			t.Errorf("invalid --lib=no inherited a usable executable from --lib: exit %d, %v", code, doc)
		}
	})
}
