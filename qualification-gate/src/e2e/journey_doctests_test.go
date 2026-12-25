package e2e_test

import (
	"runtime"
	"strings"
	"testing"
)

// With doc_tests, a library's doctests have a step of their own: they run once, with the lockfile as it is, and one that fails is no pass.
func TestJourneyDoctestsRunOnce(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	source := func(want string) {
		j.write("doc/src/lib.rs", "/// ```\n/// assert_eq!(jrn_doc::one(), "+want+");\n/// ```\npub fn one() -> u32 {\n    1\n}\n\n#[cfg(test)]\nmod tests {\n    #[test]\n    fn is_one() {\n        assert_eq!(super::one(), 1);\n    }\n}\n")
	}
	j.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"doc\"]\n"+release)
	j.write("doc/Cargo.toml", crate("jrn_doc"))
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
		j.say(0, "build", "--workspace", "jrn_doc")
		if calls == "" {
			return
		}
		var docs []string
		for _, call := range compiles(calls) {
			if strings.Contains(call, " --doc") {
				docs = append(docs, strings.SplitN(call, "|", 3)[2])
			}
		}
		if len(docs) != 1 || docs[0] != "test -p jrn_doc --locked --release --doc" {
			t.Errorf("the doctests were run by %q", docs)
		}
	})
	j.step("a doctest that fails leaves no pass", func(t *testing.T) {
		source("2")
		j.commit("a doctest that is wrong")
		for range 2 { // the second build may not find a pass of the first
			contains(t, "a failing doctest", j.say(1, "build", "--workspace", "jrn_doc"), "fail     b:3", "not-run  test:1")
		}
		if code, doc := gateJSON(t, j.envBox, "stored", "--commit", "HEAD", "--to", "build"); code == 0 {
			t.Errorf("a pass is stored: %v", doc)
		}
	})
}
