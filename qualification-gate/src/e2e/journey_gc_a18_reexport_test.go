package e2e_test

import (
	"fmt"
	"testing"
)

// A feature supplied to a transitive library must not be treated as a feature
// asked for by a crate that only names the re-exporting facade. The bad crate
// therefore remains a test-compile failure even beside a good direct asker.
func TestJourneyGCA18TransitiveReexportFeatureBoundary(t *testing.T) {
	checkTransitiveAPI(t, false)
}

func TestJourneyGCA18RenamedReexport(t *testing.T) {
	checkTransitiveAPI(t, true)
}

func checkTransitiveAPI(t *testing.T, rename bool) {
	requireCargo(t)
	j := newJourney(t)
	base, facade := j.ownCrate("reexport_base"), j.ownCrate("reexport_facade")
	bad, good := j.ownCrate("reexport_bad"), j.ownCrate("reexport_good")

	j.write("reexport_base/Cargo.toml", crate(base)+"\n[features]\nextra = []\n")
	j.write("reexport_base/src/lib.rs", "pub fn regular() -> u32 {\n    1\n}\n#[cfg(feature = \"extra\")]\npub fn extra() -> u32 {\n    7\n}\n")
	importName, pkg := base, ""
	if rename {
		importName, pkg = "via_alias", "package = \""+base+"\", "
	}
	j.write("reexport_facade/Cargo.toml", crate(facade, importName+" = { "+pkg+"path = \"../reexport_base\" }"))
	j.write("reexport_facade/src/lib.rs", "pub use "+importName+"::*;\n")
	testUsing := func(pkg, id, dependency string) {
		j.write(pkg+"/Cargo.toml", crate(id, dependency))
		j.write(pkg+"/src/lib.rs", "#[test]\nfn sees_reexport() {\n    assert_eq!("+facade+"::extra(), 7);\n}\n")
	}
	testUsing("reexport_bad", bad, facade+" = { path = \"../reexport_facade\" }\n")
	testUsing("reexport_good", good, facade+" = { path = \"../reexport_facade\" }\n"+base+" = { path = \"../reexport_base\", features = [\"extra\"] }\n")
	j.write("Cargo.toml", "[workspace]\nresolver = \"3\"\nmembers = [\"reexport_base\", \"reexport_facade\", \"reexport_bad\", \"reexport_good\"]\n"+release)
	j.write("rust-toolchain.toml", pin)
	j.write(".gate.toml", "parallel_tests = true\n")
	j.write(".gitignore", "target/\n")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	sha := j.commit("keep transitive re-export features within direct askers")

	checkBad := func(t *testing.T, args ...string) map[string]any {
		t.Helper()
		code, doc := gateJSON(t, j.envBox, append([]string{"build", "--commit", sha}, args...)...)
		steps, _ := at(doc, "build", "workspaces", bad, "steps").([]any)
		if !hasReexportFailure(steps) {
			t.Fatalf("GC-A18: missing feature through re-export passed for %s, exit %d, status %v", bad, code, at(doc, "build", "workspaces", bad, "status"))
		}
		if code != 1 {
			t.Fatalf("bad re-export test failed with exit %d, want 1", code)
		}
		return doc
	}
	checkBad(t, "--workspace", bad)
	doc := checkBad(t, "--workspace", bad, "--workspace", good)
	goodSteps, _ := at(doc, "build", "workspaces", good, "steps").([]any)
	if len(goodSteps) == 0 || hasReexportFailure(goodSteps) {
		t.Fatalf("direct feature asker %s inherited bad re-export failure: %v", good, goodSteps)
	}
	j.ask(0, "build", "--commit", sha, "--workspace", good)
	code, stored := gateJSON(t, j.envBox, "stored", "--commit", sha, "--to", "build", "--workspace", bad)
	if code == 0 || at(stored, "workspaces", bad, "build_status") == "pass" {
		t.Fatalf("failed re-export test acquired cached pass: exit %d, %v", code, stored)
	}
}

func hasReexportFailure(steps []any) bool {
	for _, step := range steps {
		name, status := fmt.Sprint(at(step, "name")), fmt.Sprint(at(step, "status"))
		if (name == "b:1" || name == "b:2") && status == "fail" {
			return true
		}
	}
	return false
}
