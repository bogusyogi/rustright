package e2e_test

import "testing"

func TestStageThreeCannotPassWithOnlyNoRun(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("a real failing library test cannot be replaced by a compile-only Stage 3 step", func(t *testing.T) {
		j.clear()
		j.write("Cargo.toml", crate("jrn_norun_test_stage")+release)
		j.write("rust-toolchain.toml", pin)
		j.write("src/lib.rs", "#[test] fn witness() { panic!(\"real test failed\"); }\n")
		cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
		const test = "cargo test --release --locked --offline --lib"
		const compiled = test + " --no-run"
		plan := func(consumer string) {
			j.plan(planOf(nil, space("app", map[string]any{
				"kind": "cargo", "reads": []string{"Cargo.toml", "Cargo.lock", "src"},
				"b": []string{compiled}, "tests": []string{consumer},
			})))
		}
		plan(test)
		j.commit("prepare a passing compile and a failing test")
		bad := j.ask(1, "build", "--workspace", "app")
		if at(bad, "build", "workspaces", "app", "steps", 0, "status") != "pass" || at(bad, "test", "outcomes", 0, "status") != "fail" {
			t.Fatalf("control did not compile successfully and then report a failing test: %v", bad)
		}
		plan(compiled)
		j.commit("change only Stage 3 to compile-only")
		code, doc := gateJSON(t, j.envBox, "build", "--workspace", "app", "--json")
		if code == 0 || at(doc, "test", "outcomes", 0, "status") == "pass" {
			t.Errorf("compile-only command qualified a known failing test: exit %d, %v", code, doc)
		}
	})
}
