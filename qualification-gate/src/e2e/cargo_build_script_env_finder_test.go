package e2e_test

import "testing"

// Cargo's build-script rustc-env values are propagated when the same Cargo
// test command launches the executable, not just when it compiles.
func TestCargoBuildScriptRuntimeEnvironmentReachesRetainedTest(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("a retained test sees the runtime environment selected by its own Cargo build script", func(t *testing.T) {
		j.clear()
		j.write("Cargo.toml", crate("jrn_build_script_env")+release)
		j.write("rust-toolchain.toml", pin)
		j.write("build.rs", "fn main() {}\n")
		j.write("src/lib.rs", "#[test] fn runs_under_default_environment() {}\n")
		cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
		const check = "cargo test --release --locked --offline --lib"
		j.plan(planOf(nil, space("app", map[string]any{
			"kind": "cargo", "reads": []string{"Cargo.toml", "Cargo.lock", "build.rs", "src"},
			"b": []string{check + " --no-run"}, "tests": []string{check},
		})))
		j.commit("default Cargo runtime environment")
		if have := at(j.ask(0, "build", "--workspace", "app"), "test", "outcomes", 0, "status"); have != "pass" {
			t.Fatalf("default Cargo runtime control did not pass: %v", have)
		}
		j.write("build.rs", "fn main() { println!(\"cargo:rustc-env=RIGHTKIT_SYNTHETIC_BUILD_ENV=from-build-script\"); }\n")
		j.write("src/lib.rs", `#[test]
fn sees_build_script_value_at_runtime() {
    assert_eq!(env!("RIGHTKIT_SYNTHETIC_BUILD_ENV"), "from-build-script");
    assert_eq!(
        std::env::var("RIGHTKIT_SYNTHETIC_BUILD_ENV").as_deref(),
        Ok("from-build-script"),
        "retained launcher dropped the build script runtime value"
    );
}
`)
		j.commit("require Cargo's build script value in the launched test")
		code, doc := gateJSON(t, j.envBox, "build", "--workspace", "app", "--json")
		if code != 0 || at(doc, "test", "outcomes", 0, "status") != "pass" {
			t.Errorf("retained test lost the build script environment: exit %d, %v", code, doc)
		}
	})
}
