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
