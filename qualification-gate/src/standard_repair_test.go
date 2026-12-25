package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestP122 proves each Cargo command a step runs is held to P6, a setup step's too, and that the forms the gate cannot
// read (a toolchain of its own, inline CARGO_ variables, --config, -j, -Z, cargo package) are named, while a release build is not.
func TestP122(t *testing.T) {
	for _, row := range []struct{ when, top, setup, build, want string }{
		{"a setup step that runs cargo clean", "", `setup = ["cargo clean"]`, "cargo clippy --workspace --locked --release", "[P6]"},
		{"a setup step that compiles outside the release profile", "", `setup = ["cargo build --workspace --locked"]`, "cargo clippy --workspace --locked --release", "[P6]"},
		{"a repository setup step that runs cargo clean", `setup = ["cargo clean"]`, "", "cargo clippy --workspace --locked --release", "[P6]"},
		{"a toolchain of its own", "", "", "cargo +nightly clippy --workspace --locked --release", "[P6]"},
		{"a Cargo variable set inline", "", "", "CARGO_PROFILE_RELEASE_LTO=true cargo clippy --workspace --locked --release", "[P6]"},
		{"--config", "", "", "cargo clippy --workspace --locked --release --config profile.release.lto=false", "[P6]"},
		{"-j", "", "", "cargo clippy --workspace --locked --release -j 4", "[P6]"},
		{"-Z", "", "", "cargo clippy --workspace --locked --release -Zunstable-options", "[P6]"},
		{"cargo package", "", "", "cargo package --locked", "[P6]"},
		{"a release build with a lock", "", "", "cargo clippy --workspace --locked --release", "[]"},
	} {
		row := row
		t.Run(row.when, func(t *testing.T) {
			r := stdApp(t)
			r.write(".gate.toml", row.top+"\n[workspace.app]\ndir = \"app\"\n"+row.setup+"\nb = [\""+row.build+"\", \"cargo test --workspace --locked --release --no-run\"]\n"+
				"build = [\"cargo build --workspace --locked --release\"]\ntests = [\"cargo test --workspace --locked --release\"]\n")
			stdExpect(t, r, row.want, row.when)
		})
	}
}

// TestP122Verb proves the verb of a Cargo command is the first word that is neither a flag nor a flag's value, that $(which cargo)
// is cargo, and that a quoted word is the word it spells: a package or an unreleased build is P6, a release clippy beside -p is not.
func TestP122Verb(t *testing.T) {
	for _, row := range []struct{ when, build, want string }{
		{"a manifest path before the verb", "cargo --manifest-path app/Cargo.toml build --workspace --locked", "[P6]"},
		{"a package flag before package", "cargo -p core_types package --locked", "[P6]"},
		{"cargo named through which", "$(which cargo) package --locked", "[P6]"},
		{"a quoted verb", `cargo pack""age --locked`, "[P6]"},
		{"a package flag before a release clippy", "cargo -p core_types clippy --workspace --locked --release", "[]"},
	} {
		row := row
		t.Run(row.when, func(t *testing.T) {
			r := stdApp(t)
			r.write(".gate.toml", "[workspace.app]\ndir = \"app\"\nb = ['"+row.build+"', 'cargo test --workspace --locked --release --no-run']\n"+
				"build = ['cargo build --workspace --locked --release']\ntests = ['cargo test --workspace --locked --release']\n")
			stdExpect(t, r, row.want, row.when)
		})
	}
}

// TestP122Alias proves an alias in a committed .cargo/config.toml that publishes or compiles is P6 with the file named, and one
// that only reads is not.
func TestP122Alias(t *testing.T) {
	for _, row := range []struct{ when, conf, want string }{
		{"an alias that publishes", "[alias]\nship = \"publish --locked\"\n", "[P6]"},
		{"an alias that compiles", "[alias]\nlint = [\"clippy\", \"--workspace\"]\n", "[P6]"},
		{"an alias that only reads", "[alias]\ninfo = \"tree --locked\"\n", "[]"},
	} {
		row := row
		t.Run(row.when, func(t *testing.T) {
			r := stdApp(t)
			r.write(".cargo/config.toml", row.conf)
			stdExpect(t, r, row.want, row.when)
		})
	}
}

// TestP122InstallSetup proves a setup step that installs a tool with cargo install is judged as before P122, which never judged
// a setup step, so it is not a compile outside the release profile; a setup step that builds still is.
func TestP122InstallSetup(t *testing.T) {
	for _, row := range []struct{ when, setup, want string }{
		{"a setup step that installs a tool", `setup = ["cargo install --locked cargo-nextest"]`, "[]"},
		{"a setup step that builds outside the release profile", `setup = ["cargo build --workspace --locked"]`, "[P6]"},
	} {
		row := row
		t.Run(row.when, func(t *testing.T) {
			r := stdApp(t)
			r.write(".gate.toml", "[workspace.app]\ndir = \"app\"\n"+row.setup+"\nb = ['cargo clippy --workspace --locked --release', 'cargo test --workspace --locked --release --no-run']\n"+
				"build = ['cargo build --workspace --locked --release']\ntests = ['cargo test --workspace --locked --release']\n")
			stdExpect(t, r, row.want, row.when)
		})
	}
}

// TestP174 proves the two rules of 0a17d4b, written against .gate.toml's [ci]: C1, the workflow it names is committed, started
// by its workflow_dispatch alone and takes the inputs the gate sends; C2, no other workflow compiles on a trigger of its own.
func TestP174(t *testing.T) {
	good := "name: CI\non:\n  workflow_dispatch:\n    inputs:\n      expected_sha:\n        required: true\n" +
		"      expected_tree:\n        required: true\n      request_id:\n        required: true\njobs:\n  a:\n    runs-on: x\n"
	for _, row := range []struct {
		when, want string
		change     func(r *testRepo)
	}{
		{"a CI workflow only the gate starts", "[]", func(r *testRepo) {}},
		{"a CI workflow named and not committed", "[C1]", func(r *testRepo) { _ = os.Remove(filepath.Join(r.dir, ".github/workflows/ci.yml")) }},
		{"a CI workflow a push starts too", "[C1]", func(r *testRepo) {
			r.write(".github/workflows/ci.yml", strings.Replace(good, "on:\n", "on:\n  push:\n    branches: [main]\n", 1))
		}},
		{"an inline push in a CI workflow", "[C1]", func(r *testRepo) {
			r.write(".github/workflows/ci.yml", strings.Replace(good, "on:\n", "on:\n  push: {branches: [main]}\n", 1))
		}},
		{"a CI workflow that does not take what the gate sends", "[C1]", func(r *testRepo) {
			r.write(".github/workflows/ci.yml", strings.Replace(good, "      request_id:\n        required: true\n", "", 1))
		}},
		{"a CI workflow whose triggers are on one line", "[C1]", func(r *testRepo) {
			r.write(".github/workflows/ci.yml", strings.Replace(good, "on:\n  workflow_dispatch:", "on: [push, workflow_dispatch]\nx:\n  y:", 1))
		}},
		{"a workflow a push starts that compiles", "[C2]", func(r *testRepo) {
			r.write(".github/workflows/lint.yml", "on:\n  push:\njobs:\n  a:\n    steps:\n      - run: cargo clippy --release\n")
		}},
		{"a workflow only asked for that compiles", "[]", func(r *testRepo) {
			r.write(".github/workflows/lint.yml", "on:\n  workflow_dispatch:\njobs:\n  a:\n    steps:\n      - run: cargo clippy --release\n")
		}},
		{"a workflow a push starts that compiles nothing", "[]", func(r *testRepo) {
			r.write(".github/workflows/lint.yml", "on:\n  push:\njobs:\n  a:\n    steps:\n      - run: echo hello\n")
		}},
	} {
		row := row
		t.Run(row.when, func(t *testing.T) {
			r := stdApp(t)
			r.add(".gate.toml", "\n[ci]\nworkflow = \"ci.yml\"\nref = \"main\"\n")
			r.write(".github/workflows/ci.yml", good)
			row.change(r)
			stdExpect(t, r, row.want, row.when)
		})
	}
}

// TestP174Triggers proves the children of `on:` are read at any indentation, in flow style, as list items, quoted, after a BOM and
// with a comment: a push in any of those forms is C1, and a dispatch-only workflow written those ways is not.
func TestP174Triggers(t *testing.T) {
	dispatch := "  workflow_dispatch:\n    inputs:\n      expected_sha:\n        required: true\n" +
		"      expected_tree:\n        required: true\n      request_id:\n        required: true\n"
	deep := "name: CI\non:\n    workflow_dispatch:\n        inputs:\n            expected_sha:\n                required: true\n" +
		"            expected_tree:\n                required: true\n            request_id:\n                required: true\njobs:\n  a:\n    runs-on: x\n"
	for _, row := range []struct{ when, text, want string }{
		{"a push four spaces under on", strings.Replace(deep, "on:\n", "on:\n    push:\n", 1), "[C1]"},
		{"dispatch only, four spaces under on", deep, "[]"},
		{"a push as a list item", "name: CI\non:\n  - push\n  - workflow_dispatch\njobs:\n  a:\n    runs-on: x\n", "[C1]"},
		{"a quoted push key", strings.Replace(deep, "on:\n", "on:\n    \"push\":\n", 1), "[C1]"},
		{"a push in flow style", "name: CI\non: {push: {branches: [main]}, workflow_dispatch: }\njobs:\n  a:\n    runs-on: x\n", "[C1]"},
		{"a BOM before on, dispatch only", "\ufeffon:\n" + dispatch + "jobs:\n  a:\n    runs-on: x\n", "[]"},
		{"a comment after on names no trigger", "name: CI\non: # started by push\n" + dispatch + "jobs:\n  a:\n    runs-on: x\n", "[]"},
	} {
		row := row
		t.Run(row.when, func(t *testing.T) {
			r := stdApp(t)
			r.add(".gate.toml", "\n[ci]\nworkflow = \"ci.yml\"\nref = \"main\"\n")
			r.write(".github/workflows/ci.yml", row.text)
			stdExpect(t, r, row.want, row.when)
		})
	}
}

// TestP075 proves the standard holds a commit to gofmt (H1), refuses a committed private key or token (H2) and an npm install script
// (H3), and that a public key, a formatted file and a script with no install step are not named.
func TestP075(t *testing.T) {
	for _, row := range []struct{ when, path, text, want string }{
		{"an unformatted Go file", "tools/main.go", "package main\nfunc main(){}\n", "[H1]"},
		{"a formatted Go file", "tools/main.go", "package main\n\nfunc main() {}\n", "[]"},
		{"a planted private key", "scripts/keys.txt", "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAAb3BlbnNzaC1rZXktdjEAAAAAb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----\n", "[H2]"},
		{"a placeholder private key in documentation", "docs/setup.md", "APNS_KEY=\"-----BEGIN PRIVATE KEY-----\\nMIGT...\\n-----END PRIVATE KEY-----\"\n", "[]"},
		{"a public key", "scripts/keys.txt", "-----BEGIN PUBLIC KEY-----\nMIIB\n-----END PUBLIC KEY-----\n", "[]"},
		{"an npm install script", "web/package.json", `{"scripts":{"postinstall":"node setup.js"}}` + "\n", "[H3]"},
		{"an npm build script", "web/package.json", `{"scripts":{"build":"tsc"}}` + "\n", "[]"},
	} {
		row := row
		t.Run(row.when, func(t *testing.T) {
			r := stdApp(t)
			r.write(row.path, row.text)
			stdExpect(t, r, row.want, row.when)
		})
	}
}

// TestP077 proves the build and env keys of a committed .cargo/config are read: a build folder, a job count, a compiler wrapper or a
// CARGO_ variable there is P6, and a setting that changes nothing compiled (terminal output) is not.
func TestP077(t *testing.T) {
	for _, row := range []struct{ when, conf, want string }{
		{"a target-dir in [build]", "[build]\ntarget-dir = \"out\"\n", "[P6]"},
		{"a build-dir in [build]", "[build]\nbuild-dir = \"out\"\n", "[P6]"},
		{"a job count in [build]", "[build]\njobs = 2\n", "[P6]"},
		{"a workspace compiler wrapper", "[build]\nrustc-workspace-wrapper = \"/opt/cache/wrap\"\n", "[P6]"},
		{"a compiler wrapper, which W1 names", "[build]\nrustc-wrapper = \"/opt/cache/wrap\"\n", "[W1]"},
		{"a CARGO_ variable in [env]", "[env]\nCARGO_TARGET_DIR = \"out\"\n", "[P6]"},
		{"terminal output", "[term]\nverbose = true\n", "[]"},
	} {
		row := row
		t.Run(row.when, func(t *testing.T) {
			r := stdApp(t)
			r.write(".cargo/config.toml", row.conf)
			stdExpect(t, r, row.want, row.when)
		})
	}
}

// TestP232 proves a Cargo.toml that cannot be read is named (R1) and the orphan check goes on for the other packages: an orphaned
// lock entry still beside a malformed manifest is named too.
func TestP232(t *testing.T) {
	r := stdApp(t)
	r.write("app/crates/broken/Cargo.toml", "[package\nname = \"broken\"\n")
	r.write("app/Cargo.lock", stdLock+"\n[[package]]\nname = \"removed_member\"\nversion = \"0.1.0\"\n")
	_, lines := stdBroken(t, r)
	orphan, malformed := false, false
	for _, line := range lines {
		orphan = orphan || strings.Contains(line, "orphaned local package removed_member")
		malformed = malformed || (strings.HasPrefix(line, "R1 ") && strings.Contains(line, "app/crates/broken/Cargo.toml"))
	}
	if !orphan || !malformed {
		t.Fatalf("a malformed manifest silenced the orphan check or went unnamed: %v", lines)
	}
}

// TestP161 proves a JavaScript line that begins with # is code, not a comment: a target/release lookup on one is R3, and the same
// words in a shell comment are not.
func TestP161(t *testing.T) {
	for _, row := range []struct{ when, path, text, want string }{
		{"a JavaScript line that begins with #", "scripts/read.mjs", "#out = read(\"target/release/app\")\n", "[R3]"},
		{"a shell comment that names target/release", "scripts/pack.sh", "# copy target/release/app\n", "[]"},
	} {
		row := row
		t.Run(row.when, func(t *testing.T) {
			r := stdApp(t)
			r.write(row.path, row.text)
			stdExpect(t, r, row.want, row.when)
		})
	}
}

// TestP162 proves a crate that allows every warning for the whole crate, #![allow(warnings)], is named by the standard, and a crate
// that allows one named lint is not.
func TestP162(t *testing.T) {
	for _, row := range []struct{ when, head, want string }{
		{"a crate that allows every warning", "#![allow(warnings)]\n", "[R6]"},
		{"a crate that allows one named lint", "#![allow(clippy::unreachable)]\n", "[]"},
	} {
		row := row
		t.Run(row.when, func(t *testing.T) {
			r := stdApp(t)
			r.write("app/crates/core/src/lib.rs", row.head+"pub fn one() -> u32 {\n    1\n}\n")
			stdExpect(t, r, row.want, row.when)
		})
	}
}
