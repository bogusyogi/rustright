package e2e_test

import (
	"runtime"
	"slices"
	"strings"
	"testing"
)

// A library's doctests run once in a build, with its other tests' compile and the lockfile as it is, and one that fails is no pass.
// Under doc_tests they ran twice (25 December 2026).
func TestJourneyDoctestsRunOnce(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	source := func(want string) {
		j.write("doc/src/lib.rs", "/// ```\n/// assert_eq!(jrn_doc::one(), "+want+");\n/// ```\npub fn one() -> u32 {\n    1\n}\n\n#[cfg(test)]\nmod tests {\n    #[test]\n    fn is_one() {\n        assert_eq!(super::one(), 1);\n    }\n}\n")
	}
	j.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"doc\", \"quiet\", \"only\"]\n"+release)
	j.write("doc/Cargo.toml", crate("jrn_doc"))
	j.write("quiet/Cargo.toml", crate("jrn_quiet")+"\n[lib]\ntest = false\n") // its library has doctests and no other test
	j.write("quiet/src/lib.rs", "/// ```\n/// assert_eq!(jrn_quiet::one(), 1);\n/// ```\npub fn one() -> u32 {\n    1\n}\n")
	only := func(want string) {
		j.write("only/src/lib.rs", "/// ```\n/// assert_eq!(jrn_only::one(), "+want+");\n/// ```\npub fn one() -> u32 {\n    1\n}\n")
	}
	j.write("only/Cargo.toml", crate("jrn_only")) // no test but its doctests: they are a step of their own
	only("1")
	j.write("quiet/tests/one.rs", "#[test]\nfn is_one() {\n    assert_eq!(jrn_quiet::one(), 1);\n}\n")
	j.write("rust-toolchain.toml", pin)
	j.write(".gate.toml", "doc_tests = true\n")
	j.write(".gitignore", "target/\n")
	source("1")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	j.commit("a crate with a doctest")
	calls := ""
	if runtime.GOOS != "windows" {
		calls = cargoCalls(t, j.envBox)
	}
	j.step("a doctest that passes runs once", func(t *testing.T) {
		j.say(0, "build", "--workspace", "jrn_doc", "--workspace", "jrn_quiet", "--workspace", "jrn_only")
		if calls == "" {
			return
		}
		var docs []string
		for _, call := range compiles(calls) {
			if strings.Contains(call, " --doc") {
				docs = append(docs, strings.SplitN(call, "|", 3)[2])
			}
		}
		slices.Sort(docs)
		if !slices.Equal(docs, []string{"test --doc --locked -p jrn_doc --release", "test --doc --locked -p jrn_quiet --release", "test -p jrn_only --locked --release --doc"}) {
			t.Errorf("the doctests were run by %q", docs)
		}
	})
	j.step("so does the step of a crate that has nothing else to test", func(t *testing.T) {
		only("2")
		for range 2 {
			contains(t, "a failing doctest step", j.say(1, "build", "--workspace", "jrn_only"), "fail     b:2")
		}
		only("1")
		j.say(0, "build", "--workspace", "jrn_only")
	})
	j.step("a doctest that fails leaves no pass", func(t *testing.T) {
		source("2")
		j.commit("a doctest that is wrong")
		for _, setting := range []string{"doc_tests = true\n", "doc_tests = true\n", "doc_tests = false\n"} { // no later build may find a pass of the first, whatever the setting
			j.write(".gate.toml", setting)
			contains(t, "a failing doctest", j.say(1, "build", "--workspace", "jrn_doc"), "fail     b:2", "not-run  test:1")
		}
		if code, doc := gateJSON(t, j.envBox, "stored", "--to", "build"); code == 0 {
			t.Errorf("a pass is stored: %v", doc)
		}
	})
}
