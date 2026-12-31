package e2e_test

import (
	"strings"
	"testing"
)

// The normal dependency API is always present, but its runtime result records
// whether the dependency was compiled with extra. A neighbor's feature must
// not make the consumer's test silently green.
func TestJourneyGCA18RuntimeFeatureBoundary(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	base, consumer, enabler := j.ownCrate("runtime_base"), j.ownCrate("runtime_consumer"), j.ownCrate("runtime_enabler")
	j.write("runtime_base/Cargo.toml", crate(base)+"\n[features]\nextra = []\n")
	j.write("runtime_base/src/lib.rs", "pub fn compiled_with_extra() -> bool {\n    cfg!(feature = \"extra\")\n}\n")
	j.write("runtime_consumer/Cargo.toml", crate(consumer, base+" = { path = \"../runtime_base\" }"))
	j.write("runtime_consumer/src/lib.rs", "#[test]\nfn runtime_feature_is_not_widened() {\n    let observed = "+base+"::compiled_with_extra();\n    assert!(observed, \"GC-A18 runtime feature panic\");\n}\n")
	j.write("runtime_enabler/Cargo.toml", crate(enabler, base+" = { path = \"../runtime_base\", features = [\"extra\"] }"))
	j.write("runtime_enabler/src/lib.rs", "pub fn enables() -> bool {\n    "+base+"::compiled_with_extra()\n}\n")
	j.write("Cargo.toml", "[workspace]\nresolver = \"3\"\nmembers = [\"runtime_base\", \"runtime_consumer\", \"runtime_enabler\"]\n"+release)
	j.write("rust-toolchain.toml", pin)
	j.write(".gate.toml", "parallel_tests = true\n")
	j.write(".gitignore", "target/\n")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	sha := j.commit("keep runtime feature results within the owning consumer")

	check := func(t *testing.T, members ...string) {
		t.Helper()
		freshHome := t.TempDir()
		previous := j.env["GATE_HOME"]
		j.env["GATE_HOME"] = freshHome
		defer func() { j.env["GATE_HOME"] = previous }()
		args := []string{"build", "--commit", sha}
		for _, member := range members {
			args = append(args, "--workspace", member)
		}
		code, doc := gateJSON(t, j.envBox, args...)
		if code == 0 || at(doc, "status") == "pass" {
			t.Fatalf("GC-A18: runtime feature boundary became aggregate green: exit %d, status %v", code, at(doc, "status"))
		}
		rows, _ := at(doc, "test", "outcomes").([]any)
		found := false
		for _, row := range rows {
			if at(row, "workspace") != consumer {
				continue
			}
			found = true
			path, _ := at(row, "log").(string)
			log := readOr(path)
			if code != 1 || at(row, "status") != "fail" || !strings.Contains(log, "GC-A18 runtime feature panic") {
				t.Fatalf("GC-A18: runtime feature failure was not attributed with panic log: exit %d, outcome %v, log %q", code, at(row, "status"), log)
			}
		}
		if !found {
			t.Fatalf("no test outcome for runtime consumer %s", consumer)
		}
		storedCode, receipt := gateJSON(t, j.envBox, "stored", "--commit", sha, "--to", "build", "--workspace", consumer)
		if storedCode == 0 || at(receipt, "tests_status") == "pass" {
			t.Fatalf("GC-A18: runtime panic acquired green stored receipt: exit %d, %v", storedCode, receipt)
		}
	}
	j.step("isolated runtime panic", func(t *testing.T) { check(t, consumer) })
	j.step("joint runtime panic", func(t *testing.T) { check(t, consumer, enabler) })
}
