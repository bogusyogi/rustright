package e2e_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The tests below run the real gate-standard program (the machine's standard check, built from ../standard) over a
// real git repository and read the rules it names, as the gate does when it runs it as the floor.

const ssotReplayBFlags = "--workspace --locked --offline --release"

func ssotReplayBStandardBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "gate-standard"+exeExt)
	c := exec.Command("go", "build", "-buildvcs=false", "-trimpath", "-o", bin, "../standard")
	c.Env = append(os.Environ(), "GOPROXY=off", "GOTOOLCHAIN=local")
	if raw, err := c.CombinedOutput(); err != nil {
		t.Fatalf("build gate-standard: %v\n%s", err, raw)
	}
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
	ssotReplayBExpect(t, bin, nested, "Rust added under the web workspace with no pin, lock, release table or tests", "P1", "P2", "R1", "S5")
	ssotReplayBExpect(t, bin, ssotReplayBApp(nil), "the app as the standard says")
}

// L157: a build's reads left out path dependencies, included files and watched paths.
func TestL157ARemovedDiscoveredDependencyIsNamedAsAMissingReadAndTheCompleteReadsAreMet(t *testing.T) {
	bin := ssotReplayBStandardBinary(t)
	base := ssotReplayBApp(nil)
	ssotReplayBExpect(t, bin, base, "the app as the standard says")
	dep := ssotReplayBWith(base, map[string]string{
		"shared/util/Cargo.toml":     "[package]\nname = \"util\"\nversion = \"0.1.0\"\n",
		"app/crates/core/Cargo.toml": string(base["app/crates/core/Cargo.toml"]) + "\n[dependencies]\nutil = { path = \"../../../shared/util\" }\n"})
	ssotReplayBExpect(t, bin, dep, "a path dependency outside the workspace's reads", "S1")
	if _, _, out := ssotReplayBRules(t, bin, dep); !strings.Contains(out, "shared") {
		t.Fatalf("the missing read is not named:\n%s", out)
	}
	withReads := ssotReplayBWith(dep, map[string]string{"gate.json": strings.Replace(string(dep["gate.json"]), `"reads":["app"]`, `"reads":["app","shared"]`, 1)})
	ssotReplayBExpect(t, bin, withReads, "the path dependency named in reads")
	inc := ssotReplayBWith(base, map[string]string{"legal/terms.txt": "terms\n",
		"app/crates/core/src/lib.rs": "pub const TERMS: &str = include_str!(\"../../../../legal/terms.txt\");\n"})
	ssotReplayBExpect(t, bin, inc, "a file included from outside the reads", "S1")
	incIn := ssotReplayBWith(base, map[string]string{"app/crates/core/terms.txt": "terms\n",
		"app/crates/core/src/lib.rs": "pub const TERMS: &str = include_str!(\"../terms.txt\");\n"})
	ssotReplayBExpect(t, bin, incIn, "a file included from inside the reads")
	watched := func(path string) map[string][]byte {
		return ssotReplayBWith(base, map[string]string{"app/crates/core/src/schema.sql": "\n",
			"app/crates/core/build.rs": "fn main() { println!(\"cargo:rerun-if-changed=" + path + "\"); }\n"})
	}
	ssotReplayBExpect(t, bin, watched("../../.cache/tauri-dev/x"), "a watched path the commit does not have", "B2")
	ssotReplayBExpect(t, bin, watched("src/schema.sql"), "a watched path the commit has")
}

// L162: sidecars, variables and hardcoded output paths each have a rule of their own.
func TestL162ASidecarAVariableAndAHardcodedTargetEachBreakTheirOwnRule(t *testing.T) {
	bin := ssotReplayBStandardBinary(t)
	base := ssotReplayBApp(nil)
	ssotReplayBExpect(t, bin, base, "the app as the standard says")
	conf := func(dist, bins string) map[string][]byte {
		// the frontend is made by a setup step of the workspace, into app/dist
		gate := strings.Replace(string(base["gate.json"]), `"reads":["app"],`, `"reads":["app"],"setup":[{"cmd":"node bundle.js","reads":["app/web","app/bundle.js"],"outputs":["dist"]}],`, 1)
		return ssotReplayBWith(base, map[string]string{"gate.json": gate, "app/web/index.html": "<p>\n", "app/bundle.js": "\n",
			"app/src-tauri/tauri.conf.json": `{"build":{"frontendDist":"` + dist + `"},"bundle":{"externalBin":[` + bins + `]}}`})
	}
	ssotReplayBExpect(t, bin, conf("../dist", ""), "a frontend the setup step makes")
	ssotReplayBExpect(t, bin, conf("../build", ""), "a frontend no step makes", "S3")
	ssotReplayBExpect(t, bin, conf("../dist", `"binaries/engine"`), "a sidecar no step before packaging has", "S3")
	read := func(name string) map[string][]byte {
		return ssotReplayBWith(base, map[string]string{"app/crates/core/build.rs": "fn main() { let _ = std::env::var(\"" + name + "\"); }\n"})
	}
	ssotReplayBExpect(t, bin, read("SENTRY_DSN"), "a variable the step list does not name", "S6")
	named := ssotReplayBWith(read("SENTRY_DSN"), map[string]string{"gate.json": string(ssotReplayBApp([]string{"SENTRY_DSN"})["gate.json"])})
	ssotReplayBExpect(t, bin, named, "the variable named in env")
	ssotReplayBExpect(t, bin, ssotReplayBWith(base, map[string]string{"scripts/release.sh": "cp target/release/app dist/\n"}), "a script that looks in Cargo's own build folder", "R3")
	ssotReplayBExpect(t, bin, ssotReplayBWith(base, map[string]string{"scripts/release.sh": "cp \"$CARGO_TARGET_DIR/release/app\" dist/\n"}), "a script that reads the gate's build folder")
	noTests := ssotReplayBWith(base, map[string]string{"gate.json": strings.Replace(string(base["gate.json"]), `"tests":["cargo test `+ssotReplayBFlags+` --no-fail-fast --bins --tests"]`, `"x":1`, 1)})
	ssotReplayBExpect(t, bin, noTests, "a workspace with no tests step", "S5")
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
