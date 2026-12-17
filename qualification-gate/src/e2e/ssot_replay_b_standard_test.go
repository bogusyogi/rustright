package e2e_test

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
)

// The tests below run the real gate-standard program (the machine's standard check, built from ../standard) over a
// real git repository and read the rules it names, as the gate does when it runs it as the floor.

const ssotReplayBFlags = "--workspace --locked --offline --release"

func ssotReplayBStandardBinary(t *testing.T) string {
	t.Helper()
	bin := standardProgram(t, t.TempDir())
	return bin
}

// ssotReplayBApp is an app laid out as the standard says: one Rust workspace in app/, one member crate.
func ssotReplayBApp(env []string) map[string][]byte {
	release := "\n[profile.release]\nstrip = \"symbols\"\n"
	ws := map[string]any{"id": "app", "dir": "app", "reads": []string{"app"},
		"b":     []string{"cargo clippy " + ssotReplayBFlags + " --all-targets -- -D warnings", "cargo test " + ssotReplayBFlags + " --no-run"},
		"build": []string{"cargo build " + ssotReplayBFlags},
		"tests": []string{"cargo test " + ssotReplayBFlags + " --no-fail-fast --bins --tests"}}
	cfg := map[string]any{"checks": []any{map[string]any{"id": "standard", "standard": true}}, "workspaces": []any{ws}}
	if env != nil {
		cfg["env"] = env
	}
	raw, _ := json.Marshal(cfg)
	return map[string][]byte{
		"gate.json":                  raw,
		"rust-toolchain.toml":        []byte("[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n"),
		"app/Cargo.toml":             []byte("[workspace]\nresolver = \"2\"\nmembers = [\"crates/core\"]\n" + release),
		"app/Cargo.lock":             []byte("version = 4\n"),
		"app/crates/core/Cargo.toml": []byte("[package]\nname = \"core_types\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"),
		"app/crates/core/src/lib.rs": []byte("pub fn one() -> u32 {\n    1\n}\n"),
	}
}

// ssotReplayBRules is the rule ids the real standard program names for the files, and its exit code.
func ssotReplayBRules(t *testing.T, bin string, files map[string][]byte) (rules []string, code int, out string) {
	t.Helper()
	text := ssotReplayBRule(t, bin, files)
	seen := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		if f := strings.Fields(line); len(f) > 1 && len(f[0]) <= 3 && !seen[f[0]] && strings.ToUpper(f[0]) == f[0] {
			seen[f[0]] = true
			rules = append(rules, f[0])
		}
	}
	sort.Strings(rules)
	return rules, 0, text
}

func ssotReplayBWith(base map[string][]byte, change map[string]string) map[string][]byte {
	out := map[string][]byte{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range change {
		out[k] = []byte(v)
	}
	return out
}

func ssotReplayBExpect(t *testing.T, bin string, files map[string][]byte, when string, want ...string) {
	t.Helper()
	got, _, out := ssotReplayBRules(t, bin, files)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("%s: the standard names %v, want %v\n%s", when, got, want, out)
	}
}

// L159: Cargo's rules were applied to repositories with no Rust, and Rust configuration elsewhere in a repository
// was not looked at.
func TestL159ARepositoryWithNoRustIsNotHeldToCargosRulesAndNestedRustIsChecked(t *testing.T) {
	bin := ssotReplayBStandardBinary(t)
	noRust := map[string][]byte{"web/package.json": []byte("{}\n"),
		"gate.json": []byte(`{"checks":[{"id":"standard","standard":true}],"workspaces":[{"id":"web","dir":"web","reads":["web"],"b":["npm run lint"]}]}` + "\n")}
	ssotReplayBExpect(t, bin, noRust, "a repository with no Rust")
	nested := ssotReplayBWith(noRust, map[string]string{"web/Cargo.toml": "[package]\nname = \"w\"\nversion = \"0.1.0\"\n"})
	ssotReplayBExpect(t, bin, nested, "Rust added under the web workspace with no pin, lock or release table", "P1", "P2", "R1")
	ssotReplayBExpect(t, bin, ssotReplayBApp(nil), "the app as the standard says")
}

// L181: diagnostic text that names target/release is not a lookup; a real lookup is, even on a mixed line.
func TestL181DiagnosticTextIsAcceptedAndARealOutputLookupIsRefusedEvenOnAMixedLine(t *testing.T) {
	bin := ssotReplayBStandardBinary(t)
	base := ssotReplayBApp(nil)
	script := func(text string) map[string][]byte {
		return ssotReplayBWith(base, map[string]string{"scripts/stage.mjs": text})
	}
	ssotReplayBExpect(t, bin, base, "the app as the standard says")
	ssotReplayBExpect(t, bin, script(`warn("hardcodes target/release instead of reading GATE_TARGET_DIR")`), "the gate diagnostic")
	ssotReplayBExpect(t, bin, script("/*\n * target/release is obsolete\n */\n"), "a multiline comment")
	ssotReplayBExpect(t, bin, script(`warn("hardcodes target/release instead of reading CARGO_TARGET_DIR"); copy("target/release/app");`), "a lookup beside a diagnostic", "R3")
	ssotReplayBExpect(t, bin, script("const out = process.env.CARGO_TARGET_DIR || \"target/release/app\";\n"), "a fallback to a local output", "R3")
	ssotReplayBExpect(t, bin, script("const app = read(\"target/release/app\"); // GATE_TARGET_DIR\n"), "a trailing comment", "R3")
	ssotReplayBExpect(t, bin, script("/*\n * output\n */ copy(\"target/release/app\");\n"), "a lookup after a multiline comment", "R3")
}
