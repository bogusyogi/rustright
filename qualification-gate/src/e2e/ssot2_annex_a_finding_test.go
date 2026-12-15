//go:build openfailure

// This file holds tests that FAIL at this commit, on purpose: each replays a recorded failure that still happens.
// They are compiled and run only with `-tags openfailure`, so the ordinary suite stays usable, and the failure
// tracker shows each one as failing until the gate is changed.

package e2e_test

import (
	"fmt"
	"strings"
	"testing"
)

// FINDING (LR17A-6): the standard's hand-written manifest readers (standard/inputs.go pathValue, memberList, quoted;
// standard/main.go profileTable) do not read every spelling TOML gives, so a crate or a forbidden profile written that way
// is not held to the rule the same crate in another spelling is. These tests are the faithful version of the row and fail
// today. Each spelling is valid TOML that Cargo reads the same as the double-quoted one.
func TestAnnexLR17A6FindingSpellingsOfAPathDependencyOrMemberListOrProfileTheStandardReadsDifferently(t *testing.T) {
	bin := ssotReplayBStandardBinary(t)
	base := ssotReplayBApp(nil)
	var failures []string

	const dir = "../../../shared/util"
	pathCases := []struct{ name, manifest string }{
		{"literal string (single quotes)", "[dependencies]\nutil = { path = '" + dir + "' }\n"},
		{"literal string in a table of its own", "[dependencies.util]\npath = '" + dir + "'\n"},
		{"path key quoted", "[dependencies]\nutil = { \"path\" = \"" + dir + "\" }\n"},
	}
	build := func(manifest string) map[string][]byte {
		return ssotReplayBWith(base, map[string]string{
			"shared/util/Cargo.toml":     "[package]\nname = \"util\"\nversion = \"0.1.0\"\n",
			"app/crates/core/Cargo.toml": "[package]\nname = \"core_types\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n" + manifest})
	}
	failures = append(failures, ssot2AnnexASpellingCases(t, bin, "a path dependency outside the reads", pathCases, build, "S1")...)

	narrow := func(files map[string][]byte) map[string][]byte {
		return ssotReplayBWith(files, map[string]string{"gate.json": strings.Replace(string(base["gate.json"]), `"reads":["app"]`, `"reads":["app/Cargo.toml","app/Cargo.lock","app/crates/core"]`, 1)})
	}
	for _, c := range []struct{ name, list string }{
		{"single quotes", `['crates/core', 'crates/other']`},
		{"a single-quoted glob", `['crates/*']`},
	} {
		files := narrow(ssotReplayBWith(base, map[string]string{
			"app/Cargo.toml":              "[workspace]\nresolver = \"2\"\nmembers = " + c.list + "\n\n[profile.release]\nstrip = \"symbols\"\n",
			"app/crates/other/Cargo.toml": "[package]\nname = \"other\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
			"app/crates/other/src/lib.rs": "pub fn two() -> u32 {\n    2\n}\n"}))
		if got, _, out := ssotReplayBRules(t, bin, files); strings.Join(got, " ") != "S1" {
			failures = append(failures, fmt.Sprintf("member list, %s: the standard names %v, want [S1]\n%s", c.name, got, out))
		}
	}
	for _, c := range []struct{ name, text string }{
		{"table with a trailing comment", "\n[profile.dev] # for debugging\nopt-level = 1\n"},
		{"table with inner spaces", "\n[ profile.dev ]\nopt-level = 1\n"},
		{"dotted keys under [profile]", "\n[profile]\ndev.opt-level = 1\n"},
	} {
		files := ssotReplayBWith(base, map[string]string{"app/Cargo.toml": string(base["app/Cargo.toml"]) + c.text})
		if got, _, out := ssotReplayBRules(t, bin, files); strings.Join(got, " ") != "P5" {
			failures = append(failures, fmt.Sprintf("another profile, %s: the standard names %v, want [P5]\n%s", c.name, got, out))
		}
	}
	if len(failures) > 0 {
		t.Fatalf("%d spelling(s) are read differently from the same manifest written another way:\n%s", len(failures), strings.Join(failures, "\n"))
	}
}
