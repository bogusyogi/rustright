package e2e_test

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

// A normal native test runner is Cargo's launch contract, even if the
// executable itself would pass without the runner.
func TestConfiguredCargoRunnerFailureCannotPassStageThree(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("an explicitly failing native runner cannot give a passing verdict", func(t *testing.T) {
		j.clear()
		j.write("Cargo.toml", crate("jrn_runner_failure")+release)
		j.write("rust-toolchain.toml", pin)
		j.write("src/lib.rs", "#[test] fn passes_when_run_directly() {}\n")
		cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
		const test = "cargo test --release --locked --offline --lib"
		j.plan(planOf(nil, space("app", map[string]any{
			"kind": "cargo", "reads": []string{"Cargo.toml", "Cargo.lock", "src"},
			"b": []string{test + " --no-run"}, "tests": []string{test},
		})))
		j.commit("ordinary retained binary with the default runner")
		good := j.ask(0, "build", "--workspace", "app")
		if got := at(good, "test", "outcomes", 0, "status"); got != "pass" {
			t.Fatalf("default runner control did not pass: %v", good)
		}

		// JSON encodes this string array using TOML-compatible quoting,
		// preserving spaces and Windows backslashes in the absolute path.
		runner, err := json.Marshal([]string{filepath.ToSlash(testStepBin), "fail", "17"})
		if err != nil {
			t.Fatal(err)
		}
		j.write(".cargo/config.toml", "[target.'cfg(all())']\nrunner = "+string(runner)+"\n")
		j.commit("configure a native runner that intentionally fails")
		code, doc := gateJSON(t, j.envBox, "build", "--workspace", "app", "--json")
		if code == 0 || at(doc, "test", "outcomes", 0, "status") == "pass" {
			t.Errorf("ignored the configured runner's failure and qualified the retained test: exit %d, %v", code, doc)
		}
	})
}
