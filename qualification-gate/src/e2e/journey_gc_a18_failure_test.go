package e2e_test

import (
	"fmt"
	"strings"
	"testing"
)

// A clean package must keep its verdict when its neighbor fails. Look at
// real Cargo starts so an initial batch plus a hidden retry cannot pass.
func TestJourneyGCA18FailureAttribution(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	bad, good := j.ownCrate("lint_bad"), j.ownCrate("lint_good")
	j.write("Cargo.toml", "[workspace]\nresolver = \"3\"\nmembers = [\"bad\", \"good\"]\n"+release)
	j.write(".gate.toml", "parallel_tests = true\n")
	j.write(".gitignore", "target/\n")
	j.write("rust-toolchain.toml", pin)
	j.write("bad/Cargo.toml", crate(bad))
	j.write("good/Cargo.toml", crate(good))
	j.write("bad/src/lib.rs", "pub fn one() -> u32 {\n    return 1;\n}\n")
	j.write("good/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	calls := cargoCalls(t, j.envBox)
	doc := j.ask(1, "build", "--workspace", bad, "--workspace", good)
	for id, want := range map[string]string{bad: "fail", good: "pass"} {
		steps, _ := at(doc, "build", "workspaces", id, "steps").([]any)
		if len(steps) == 0 || at(steps[0], "name") != "b:1" || at(steps[0], "status") != want {
			t.Errorf("GC-A18: %s first lint, want %s, got %v", id, want, steps)
		}
	}
	var launches []string
	for _, l := range strings.Split(readText(t, calls), "\n") {
		if _, cmd, ok := strings.Cut(l, "|clippy "); ok {
			launches = append(launches, cmd)
		}
	}
	if len(launches) != 1 || !strings.Contains(launches[0], "-p "+bad+" ") || !strings.Contains(launches[0], "-p "+good+" ") {
		t.Errorf("GC-A18: failed lint launched %d times, want one attributed request: %v", len(launches), launches)
	}
}

// Both packages compile as production libraries. The second uses an API only
// inside a test, without declaring the dev feature that enables it. Its
// neighbor's dev feature must not turn the invalid test into a passing test.
func TestJourneyGCA18DevFeatureLeak(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	lib, asks, uses := j.ownCrate("dev_library"), j.ownCrate("dev_asks"), j.ownCrate("dev_uses")
	j.write("Cargo.toml", "[workspace]\nresolver = \"3\"\nmembers = [\"lib\", \"asks\", \"uses\"]\n"+release)
	j.write(".gate.toml", "parallel_tests = true\n")
	j.write(".gitignore", "target/\n")
	j.write("rust-toolchain.toml", pin)
	j.write("lib/Cargo.toml", crate(lib)+"\n[features]\nextra = []\n")
	j.write("lib/src/lib.rs", "#[cfg(feature = \"extra\")]\npub fn extra() -> u32 {\n    7\n}\n")
	for _, item := range [][3]string{{"asks", asks, ", features = [\"extra\"]"}, {"uses", uses, ""}} {
		j.write(item[0]+"/Cargo.toml", crate(item[1])+"\n[dev-dependencies]\n"+lib+" = { path = \"../lib\""+item[2]+" }\n")
		j.write(item[0]+"/src/lib.rs", fmt.Sprintf("pub fn one() -> u32 {\n    1\n}\n\n#[test]\nfn check_extra() {\n    assert_eq!(%s::extra(), 7);\n}\n", lib))
	}
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	check := func(t *testing.T, args ...string) {
		code, doc := gateJSON(t, j.envBox, append([]string{"build"}, args...)...)
		steps, _ := at(doc, "build", "workspaces", uses, "steps").([]any)
		for _, s := range steps {
			if code == 1 && at(s, "status") == "fail" && (at(s, "name") == "b:1" || at(s, "name") == "b:2") {
				return
			}
		}
		t.Errorf("GC-A18: missing dev feature was not caught for %s, exit=%d, status=%v", uses, code, at(doc, "build", "workspaces", uses, "status"))
	}
	j.step("fresh isolated build must catch missing dev feature", func(t *testing.T) { check(t, "--workspace", uses) })
	j.step("joint build must catch missing dev feature", func(t *testing.T) { check(t, "--workspace", asks, "--workspace", uses) })
	j.step("isolated build of the same package must fail", func(t *testing.T) { check(t, "--workspace", uses) })
}
