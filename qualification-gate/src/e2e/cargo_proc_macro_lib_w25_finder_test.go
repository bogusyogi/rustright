package e2e_test

import (
	"os"
	"strings"
	"testing"
)

func TestRetainedCargoLibIncludesProcMacroLibrary(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	j.step("a broader producer lends its proc-macro library but not its unrelated integration executable", func(t *testing.T) {
		j.clear()
		j.write("Cargo.toml", crate("jrn_proc_macro_lib")+release+"\n[lib]\nproc-macro = true\ndoctest = false\n")
		j.write("rust-toolchain.toml", pin)
		const marker = "proc-macro library ran"
		j.write("src/lib.rs", "#[test] fn selected() { println!(\""+marker+"\"); }\n")
		j.write("tests/unrelated.rs", "#[test] fn not_selected() { panic!(\"unrelated integration executable ran\"); }\n")
		cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
		const command = "cargo test --locked --offline --release"
		for _, producer := range []string{"--lib", "--all-targets"} {
			j.plan(planOf(nil, space("app", map[string]any{
				"kind": "cargo", "reads": []string{"Cargo.toml", "Cargo.lock", "src", "tests"},
				"b": []string{command + " " + producer + " --no-run"}, "tests": []string{command + " --lib -- --nocapture"},
			})))
			j.commit("native proc-macro library consumer uses producer " + producer)
			code, doc := gateJSON(t, j.envBox, "build", "--workspace", "app", "--json")
			path, _ := at(doc, "test", "outcomes", 0, "log").(string)
			raw, err := os.ReadFile(path)
			if code != 0 || err != nil || !strings.Contains(string(raw), marker) || strings.Contains(string(raw), "unrelated integration executable ran") {
				t.Fatalf("%s must qualify the actual proc-macro library only: exit %d, log %v %q, %v", producer, code, err, raw, doc)
			}
		}
	})
}
