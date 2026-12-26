package main

import (
	"strings"
	"testing"
)

// TestAttack22PathInsideASubmoduleRefusedC proves a read or a workspace folder inside a submodule is refused, in each of two commits that
// differ only in the submodule's pointer, and a path beside the submodule still gets its id.
func TestAttack22PathInsideASubmoduleRefusedC(t *testing.T) {
	r := newRepo(t)
	r.write("lib/vendored2/x.rs", "x\n")
	r.write("lib/a.rs", "a\n")
	r.commit()
	for _, pointer := range []string{strings.Repeat("1", 40), strings.Repeat("2", 40)} {
		r.git("update-index", "--add", "--cacheinfo", "160000,"+pointer+",lib/vendored")
		r.git("commit", "-q", "-m", "pointer")
		sha := r.git("rev-parse", "HEAD")
		if _, err := objectIDs(r.dir, sha, []string{"lib/vendored/a.rs"}); err == nil || !strings.Contains(err.Error(), "submodule") {
			t.Errorf("a read inside the submodule is answered (pointer %s): %v", pointer[:4], err)
		}
		if _, err := workspaceTagsDigest(r.dir, sha, &Workspace{ID: "inner", Dir: "lib/vendored/inner"}); err == nil {
			t.Errorf("a workspace folder inside the submodule is not refused (pointer %s)", pointer[:4])
		}
		ids, err := objectIDs(r.dir, sha, []string{"lib/vendored2/x.rs"})
		if err != nil || len(ids) != 1 || ids[0][1] == "absent" {
			t.Errorf("a path beside the submodule is refused or absent: %v %v", ids, err)
		}
	}
}

// TestAttack22AllowWarningsSpacedC proves a space before the allow's bracket or its parenthesis is still a crate-level allow of every
// warning, bare or under cfg_attr, and that a named lint or a comment is not.
func TestAttack22AllowWarningsSpacedC(t *testing.T) {
	for _, row := range []struct{ when, source, want string }{
		{"a named lint", "#![allow(dead_code)]\n", "[]"},
		{"a comment naming the allow", "// allow(warnings) is not used here\n", "[]"},
		{"allow (warnings) with a space before the parenthesis", "#![allow (warnings)]\n", "[R6]"},
		{"allow (warnings) under cfg_attr", "#![cfg_attr(not(test), allow (warnings))]\n", "[R6]"},
	} {
		t.Run(row.when, func(t *testing.T) {
			r := stdApp(t)
			r.write(".gate.toml", "[workspace.app]\ndir = \"app\"\n"+
				"b = ['cargo clippy --workspace --locked --release', 'cargo test --workspace --locked --release --no-run']\n"+
				"build = ['cargo build --workspace --locked --release']\ntests = ['cargo test --workspace --locked --release']\n")
			r.write("app/src/lib.rs", row.source)
			stdExpect(t, r, row.want, row.when)
		})
	}
}

// attack22Baseline is the step list every standard test below starts from: the standard names nothing for it.
const attack22Steps = "b = ['cargo clippy --workspace --locked --release', 'cargo test --workspace --locked --release --no-run']\n" +
	"build = ['cargo build --workspace --locked --release']\ntests = ['cargo test --workspace --locked --release']\n"

const attack22Baseline = "[workspace.app]\ndir = \"app\"\n" + attack22Steps

// TestAttack22RustcWayOutC proves the refusal of a rustc variable names a way out the standard accepts: a feature declared in .gate.toml
// (and not a compiler flag in .cargo/config.toml, which the standard refuses), and that the way out stands with its step list.
func TestAttack22RustcWayOutC(t *testing.T) {
	why := cargoProblem("RUSTFLAGS=-Dwarnings cargo build --release --locked", "build")
	if why == "" || strings.Contains(why, ".cargo/config") || !strings.Contains(why, "`features` under [workspace.<id>] in .gate.toml") {
		t.Errorf("the refusal's way out is not a feature in .gate.toml: %q", why)
	}
	r := stdApp(t)
	r.write(".cargo/config.toml", "[build]\nrustflags = [\"-Dwarnings\"]\n")
	stdExpect(t, r, "[P6]", "the config file the refusal used to name")
	r = stdApp(t)
	r.write(".gate.toml", "[workspace.app]\ndir = \"app\"\nfeatures = \"strict\"\n"+attack22Steps)
	stdExpect(t, r, "[]", "the way out: a declared feature and no rustc variable")
}

// TestAttack22CargoReleaseRefusedC proves a cargo release is a publish, refused as cargo publish is, and that dry runs and builds are not.
func TestAttack22CargoReleaseRefusedC(t *testing.T) {
	for cmd, want := range map[string]bool{
		"cargo release patch --execute":  true,
		"cargo +stable publish --locked": true,
		"cargo release patch --dry-run":  false,
		"cargo build --release --locked": false,
	} {
		if got := publishes(cmd) != ""; got != want {
			t.Errorf("publishes(%q) = %v, want %v", cmd, got, want)
		}
	}
}

// TestAttack22GoEnvRefusedC proves GOFLAGS with a toolexec, exec, overlay, -mod=mod or ldflags, and GOTOOLCHAIN, are refused before go;
// GOOS, GOARCH and CGO_ENABLED are not.
func TestAttack22GoEnvRefusedC(t *testing.T) {
	for _, cmd := range []string{
		"GOFLAGS=-toolexec=x go build ./...",
		"env GOFLAGS=-mod=mod go test ./...",
		"set GOFLAGS=-overlay=o.json&& go build ./...",
		"GOTOOLCHAIN=go1.99.0 go build ./...",
		"GOFLAGS='-mod=vendor -toolexec=x' go build ./...",
	} {
		if goProblem(cmd) == "" {
			t.Errorf("%q is not refused", cmd)
		}
	}
	for _, cmd := range []string{
		"GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./...",
		"go build -trimpath ./...",
		"GOFLAGS=-mod=vendor go build -ldflags=-s ./...", // the flag of the command is not the variable's
	} {
		if why := goProblem(cmd); why != "" {
			t.Errorf("%q is refused: %s", cmd, why)
		}
	}
}

// TestAttack22NonCargoCompilesInAPushWorkflowC proves a workflow started by a push that runs swift build or gradlew is C2, as a cargo build is,
// and that a dispatch-only workflow or a pnpm script is not.
func TestAttack22NonCargoCompilesInAPushWorkflowC(t *testing.T) {
	for _, row := range []struct{ when, on, run, want string }{
		{"swift build on push", "push:\n    branches: [main]", "swift build", "[C2]"},
		{"gradlew on push", "push:\n    branches: [main]", "./gradlew assembleRelease", "[C2]"},
		{"swift build by dispatch only", "workflow_dispatch:", "swift build", "[]"},
		{"a pnpm script on push", "push:\n    branches: [main]", "pnpm build", "[]"},
	} {
		t.Run(row.when, func(t *testing.T) {
			r := stdApp(t)
			r.write(".gate.toml", attack22Baseline)
			r.write(".github/workflows/nightly.yml", "on:\n  "+row.on+"\njobs:\n  b:\n    runs-on: macos-latest\n    steps:\n      - run: "+row.run+"\n")
			stdExpect(t, r, row.want, row.when)
		})
	}
}

// TestAttack22ZRowC proves Cargo's unstable flag, -Z, is refused in a step, as its message says.
func TestAttack22ZRowC(t *testing.T) {
	if why := cargoProblem("cargo build -Zbuild-std --release --locked", "build"); !strings.Contains(why, "-Z") {
		t.Errorf("-Z is not refused, or not named: %q", why)
	}
}
