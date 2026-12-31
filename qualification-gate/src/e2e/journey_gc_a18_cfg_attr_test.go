package e2e_test

import (
	"strings"
	"testing"
)

// A neighbor enabling extra must not make an otherwise mandatory
// failing test become ignored. Require the actual panic in both runs.
func TestJourneyGCA18CfgAttrIgnoreRunsInIsolationAndJointly(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	quiet, loud := j.ownCrate("quiet"), j.ownCrate("loud")
	j.write("Cargo.toml", "[workspace]\nresolver = \"3\"\nmembers = [\"quiet\", \"loud\"]\n"+release)
	j.write("rust-toolchain.toml", pin)
	j.write(".gate.toml", "parallel_tests = true\n")
	j.write(".gitignore", "target/\n")
	j.write("quiet/Cargo.toml", crate(quiet)+"\n[features]\nextra = []\n")
	j.write("quiet/src/lib.rs", "#[cfg(test)]\nmod tests {\n    #[test]\n    #[cfg_attr(feature = \"extra\", ignore)]\n    fn fails_without_extra() {\n        panic!(\"GC-A18 quiet failure was executed\");\n    }\n\n    #[test]\n    fn always_passes() {}\n}\n")
	j.write("loud/Cargo.toml", crate(loud, quiet+" = { path = \"../quiet\", features = [\"extra\"] }"))
	j.write("loud/src/lib.rs", "pub fn loud() -> u32 {\n    1\n}\n\n#[test]\nfn loud_passes() {\n    assert_eq!(loud(), 1);\n}\n")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	sha := j.commit("exercise cfg_attr ignored test in resolver-3 joint cohort")
	check := func(t *testing.T, members ...string) {
		t.Helper()
		// A previously compiled isolated test binary would mask a bad joint
		// selection. Share only the real machine's compiler cache.
		j.env["GATE_HOME"] = t.TempDir()
		args := []string{"build", "--commit", sha}
		for _, name := range members {
			args = append(args, "--workspace", name)
		}
		code, doc := gateJSON(t, j.envBox, args...)
		rows, _ := at(doc, "test", "outcomes").([]any)
		found := 0
		for _, row := range rows {
			if at(row, "workspace") != quiet {
				continue
			}
			found++
			path, _ := at(row, "log").(string)
			log := readOr(path)
			if code != 1 || at(row, "status") != "fail" || !strings.Contains(log, "fails_without_extra") || !strings.Contains(log, "GC-A18 quiet failure was executed") {
				t.Errorf("GC-A18: cfg_attr hid required failure for %s, exit %d, outcome %v", quiet, code, at(row, "status"))
			}
		}
		if found != 1 {
			t.Errorf("GC-A18: expected one test outcome for %s, got %d", quiet, found)
		}
		code, receipt := gateJSON(t, j.envBox, "stored", "--commit", sha, "--to", "build", "--workspace", quiet)
		if code == 0 || at(receipt, "tests_status") == "pass" {
			t.Errorf("GC-A18: a cfg_attr-hidden failure was stored as passing")
		}
	}
	j.step("isolated panic", func(t *testing.T) { check(t, quiet) })
	j.step("same panic with feature enabler", func(t *testing.T) { check(t, quiet, loud) })
}
