package e2e_test

import "testing"

func TestInvalidCargoMessageFormatCannotQualifyRetainedTest(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("an invalid Cargo message format cannot inherit a passing retained executable", func(t *testing.T) {
		j.clear()
		j.write("Cargo.toml", crate("jrn_bad_message_format")+release)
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
		j.commit("prepare passing retained test")
		good := j.ask(0, "build", "--workspace", "app")
		if at(good, "test", "outcomes", 0, "status") != "pass" {
			t.Fatalf("control did not qualify the retained test: %v", good)
		}
		plan(valid + " --message-format=not-a-cargo-message-format")
		j.commit("supply an invalid format on Stage 3 only")
		code, doc := gateJSON(t, j.envBox, "build", "--workspace", "app", "--json")
		if code == 0 || at(doc, "test", "outcomes", 0, "status") == "pass" {
			t.Errorf("invalid Cargo output format passed: exit %d, %v", code, doc)
		}
	})
}
