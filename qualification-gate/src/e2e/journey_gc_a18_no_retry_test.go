package e2e_test

import (
	"strings"
	"testing"
)

// The dev dependency makes Clippy pass. A neighbor supplies the same
// feature for the joint release. The production-only check must reject the
// consumer, without building the package a second time to get the same error.
func TestJourneyGCA18NoRecompileAfterFeatureError(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	lib, bad, good := j.ownCrate("extra_lib"), j.ownCrate("extra_bad"), j.ownCrate("extra_good")
	dep := lib + " = { path = \"../lib\" }"
	enabled := lib + " = { path = \"../lib\", features = [\"extra\"] }"
	j.write("Cargo.toml", "[workspace]\nresolver = \"3\"\nmembers = [\"lib\", \"bad\", \"good\"]\n"+release)
	j.write("lib/Cargo.toml", crate(lib)+"\n[features]\nextra = []\n")
	j.write("lib/src/lib.rs", "#[cfg(feature = \"extra\")]\npub fn extra() -> u32 {\n    5\n}\n")
	j.write("bad/Cargo.toml", crate(bad, dep)+"\n[dev-dependencies]\n"+enabled+"\n")
	j.write("good/Cargo.toml", crate(good, enabled))
	for _, name := range []string{"bad", "good"} {
		j.write(name+"/src/lib.rs", "pub fn read() -> u32 {\n    "+lib+"::extra()\n}\n\n#[test]\nfn reads() {\n    assert_eq!(read(), 5);\n}\n")
	}
	j.write("rust-toolchain.toml", pin)
	j.write(".gate.toml", "parallel_tests = true\n")
	j.write(".gitignore", "target/\n")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	calls := cargoCalls(t, j.envBox)
	doc := j.ask(1, "build", "--workspace", good, "--workspace", bad)
	badSteps, _ := at(doc, "build", "workspaces", bad, "steps").([]any)
	found := false
	for _, step := range badSteps {
		if at(step, "name") == "build:1" && at(step, "status") == "fail" {
			log, _ := at(step, "log").(string)
			found = log != "" && strings.Contains(readText(t, log), "extra")
		}
	}
	if !found || at(doc, "build", "workspaces", good, "status") != "pass" {
		t.Fatalf("GC-A18: expected one verified release rejection, bad %v, good %v", badSteps, at(doc, "build", "workspaces", good, "status"))
	}
	var builds []string
	for _, line := range strings.Split(readText(t, calls), "\n") {
		if _, args, yes := strings.Cut(line, "|build "); yes {
			builds = append(builds, args)
		}
	}
	if len(builds) != 1 || !strings.Contains(builds[0], "-p "+bad+" ") || !strings.Contains(builds[0], "-p "+good+" ") {
		t.Errorf("GC-A18: expected one release build including both, got %v", builds)
	}
}
