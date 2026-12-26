package e2e_test

import "testing"

func TestCargoBuildProofIncludesIntermediateCWDConfig(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("Cargo's intermediate cwd ancestor changes the retained executable even outside ordinary workspace reads", func(t *testing.T) {
		j.clear()
		j.write("rust-toolchain.toml", pin)
		const project = "nested/project"
		const cfgPath = "nested/.cargo/config.toml"
		j.write(project+"/Cargo.toml", crate("jrn_ancestor_cargo_cfg")+release)
		j.write(project+"/src/lib.rs", "pub fn fixture() {}\n")
		const marker = "intermediate Cargo config reached the test binary"
		j.write(project+"/tests/native.rs", "#[test] fn witness() { if env!(\"JRN_ANCESTOR_CARGO_CFG\") == \"failing\" { panic!(\""+marker+"\"); } }\n")
		setConfig := func(value string) {
			j.write(cfgPath, "[env]\nJRN_ANCESTOR_CARGO_CFG = { value = \""+value+"\", force = true }\n")
		}
		setConfig("passing")
		cargoIn(j.envBox, j.repo+"/"+project, "generate-lockfile", "--offline")
		const command = "cargo test --locked --offline --release --test native"
		j.plan(planOf(nil, space("app", map[string]any{
			"kind": "cargo", "dir": project, "reads": []string{project},
			"b": []string{command + " --no-run"}, "tests": []string{command},
		})))
		j.commit("native retained test sees its ancestor configuration")
		j.ask(0, "build", "--workspace", "app")
		setConfig("failing")
		j.commit("change only intermediate ancestor Cargo config outside declared reads")
		contains(t, "changed Cargo config reached the retained rerun", j.say(1, "build", "--workspace", "app"), marker)
	})
}
