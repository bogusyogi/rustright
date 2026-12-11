package main

import (
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// The qualification app: a repository the size and shape of a small real app, with real dependencies from
// crates.io.
//
// The lab's worlds and the sample workspace compile in a second or two, which is right for finding wrong
// behaviour and useless for measuring time: there the gate's own overhead is as large as the work. This app
// compiles for minutes cold, like the apps the gate is for.
//
//	app/     the app's workspace (its own Cargo.lock)
//	  macros   a proc macro, used by every library
//	  core     types with serde derives; serde, serde_json, thiserror
//	  store    regex, core
//	  engine   tokio, core, store
//	  cli      the program; clap, engine; an integration test
//	tools/   a second workspace that uses app/crates/core by path, and some of the same crates.io packages as
//	         the app
//	desk/    a third, laid out as a Tauri app is: the frontend's folder is the workspace's folder, a setup step
//	         builds web/ into dist/, and the Rust crate one folder below, in src-tauri/, embeds dist/
//	docs/    a file no workspace reads
//
// Needs the network once, to resolve and fetch the dependencies. Every build after that is --locked --offline.
// The sources are the files in app/, as they were in bench/qualapp.py until 11 December 2026.

//go:embed app
var sources embed.FS

const flags = "--workspace --locked --offline --release"

var deps = map[string]string{
	"serde":      `serde = { version = "1", features = ["derive"] }`,
	"serde_json": `serde_json = "1"`,
	"thiserror":  `thiserror = "2"`,
	"regex":      `regex = "1"`,
	"tokio":      `tokio = { version = "1", features = ["rt-multi-thread", "macros", "sync", "time"] }`,
	"clap":       `clap = { version = "4", features = ["derive"] }`,
}

// The frontend's build, in small: web/ into dist/. A script for each kind of shell, named in the step list by its
// systems.
const (
	bundleSh  = "mkdir -p dist\ncp web/index.src dist/index.txt\n"
	bundleCmd = "@echo off\r\nif not exist dist mkdir dist\r\ncopy /y web\\index.src dist\\index.txt >nul\r\n"
)

// releaseProfile is the one release profile every workspace of every app has (the owner, 11 December, Option B).
const releaseProfile = "\n[profile.release]\nstrip = \"symbols\"\n"

func source(name string) string {
	raw, err := sources.ReadFile("app/" + name)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// records is source with weight: count record types with serde derives and code over them.
func records(prefix string, count int) string {
	var out strings.Builder
	for n := 0; n < count; n++ {
		out.WriteString(strings.NewReplacer("%(name)s", fmt.Sprintf("%s%d", prefix, n), "%(n)d", fmt.Sprint(n), "%%", "%").Replace(source("record.rs.tmpl")))
	}
	return out.String()
}

func lib(prefix string, count int, uses, body string) string {
	return "use serde::{Deserialize, Serialize};\nuse std::collections::BTreeMap;\n" + uses + "\npub const OWN: u64 = 1;\n" + records(prefix, count) + source(body)
}

func manifest(name, extra string, lines ...string) string {
	return fmt.Sprintf("[package]\nname = %q\nversion = \"0.1.0\"\nedition = \"2021\"\n%s\n[dependencies]\n%s\n", name, extra, strings.Join(lines, "\n"))
}

func pathDep(name, where string) string { return fmt.Sprintf("%s = { path = %q }", name, where) }

// writeApp writes the app under root. toolchain is the Rust release every workspace is pinned to.
func writeApp(root string, weight int, toolchain string) error {
	var failed error
	put := func(rel, text string) {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil && failed == nil {
			failed = err
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil && failed == nil {
			failed = err
		}
	}
	small := max(weight/3, 2)
	put("docs/README.md", "The qualification app.\n")
	// One toolchain for every workspace, pinned (STANDARD.md P2): the one installed here, so that nothing is
	// downloaded. A channel such as "stable" would have rustup fetch the newest release on a machine that has
	// another, under the gate and under plain Cargo alike. With its components: rustup installs a pinned toolchain
	// it does not have without rustfmt and clippy (the Dell, 11 December).
	put("rust-toolchain.toml", fmt.Sprintf("[toolchain]\nchannel = %q\ncomponents = [\"rustfmt\", \"clippy\"]\n", toolchain))
	put(".gitignore", "target/\ndist/\n")
	put("app/Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"crates/macros\", \"crates/core\", \"crates/store\", \"crates/engine\", \"crates/cli\"]\n"+releaseProfile)
	put("app/crates/macros/Cargo.toml", manifest("macros", "\n[lib]\nproc-macro = true\n"))
	put("app/crates/macros/src/lib.rs", source("macros.rs"))
	put("app/crates/core/Cargo.toml", manifest("core_types", "", deps["serde"], deps["serde_json"], deps["thiserror"], pathDep("macros", "../macros")))
	put("app/crates/core/src/lib.rs", lib("Core", weight, "", "core.rs"))
	put("app/crates/store/Cargo.toml", manifest("store", "", deps["serde"], deps["regex"], pathDep("core_types", "../core"), pathDep("macros", "../macros")))
	put("app/crates/store/src/lib.rs", lib("Row", weight, "use core_types::Core0;\n", "store.rs"))
	put("app/crates/engine/Cargo.toml", manifest("engine", "", deps["serde"], deps["tokio"], pathDep("core_types", "../core"), pathDep("store", "../store"), pathDep("macros", "../macros")))
	put("app/crates/engine/src/lib.rs", lib("Job", weight, "", "engine.rs"))
	put("app/crates/cli/Cargo.toml", manifest("cli", "", deps["clap"], deps["tokio"], pathDep("engine", "../engine")))
	put("app/crates/cli/src/main.rs", source("cli.rs"))
	put("app/crates/cli/tests/runs.rs", source("runs.rs"))
	put("app/pack.cmake", source("pack.cmake"))
	put("tools/Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"tool\"]\n"+releaseProfile)
	put("tools/tool/Cargo.toml", manifest("tool", "", deps["clap"], deps["serde"], deps["serde_json"], pathDep("core_types", "../../app/crates/core"), pathDep("macros", "../../app/crates/macros")))
	put("tools/tool/src/main.rs", lib("Tool", small, "use clap::Parser;\n", "tool.rs"))
	put("desk/web/index.src", "the screen\n")
	put("desk/bundle.sh", bundleSh)
	put("desk/bundle.cmd", bundleCmd)
	put("desk/src-tauri/Cargo.toml", "[workspace]\n\n"+manifest("desk", "", deps["serde"], deps["serde_json"], pathDep("core_types", "../../app/crates/core"), pathDep("macros", "../../app/crates/macros"))+releaseProfile)
	put("desk/src-tauri/src/main.rs", lib("Desk", small, "", "desk.rs"))
	if failed == nil {
		failed = writeSteps(root, appSteps(false))
	}
	return failed
}

// The step list, as gate.json holds it.
type step struct {
	Cmd     string   `json:"cmd"`
	Reads   []string `json:"reads,omitempty"`
	Outputs []string `json:"outputs,omitempty"`
	Systems []string `json:"systems,omitempty"`
}

// here says whether a step is for the system the race runs on, as the gate reads "systems".
func (s step) here() bool {
	system := map[string]string{"darwin": "macos"}[runtime.GOOS]
	if system == "" {
		system = runtime.GOOS
	}
	for _, name := range s.Systems {
		if name == system {
			return true
		}
	}
	return len(s.Systems) == 0
}

type check struct {
	ID       string   `json:"id"`
	Standard bool     `json:"standard,omitempty"`
	Cmd      string   `json:"cmd,omitempty"`
	Dir      string   `json:"dir,omitempty"`
	Reads    []string `json:"reads,omitempty"`
}

type space struct {
	ID      string   `json:"id"`
	Dir     string   `json:"dir"`
	Reads   []string `json:"reads"`
	OnePass bool     `json:"one_pass,omitempty"`
	Setup   []step   `json:"setup,omitempty"`
	B       []string `json:"b"`
	Build   []string `json:"build"`
	Package []step   `json:"package,omitempty"`
	Tests   []string `json:"tests"`
}

type stepList struct {
	Checks     []check `json:"checks"`
	Workspaces []space `json:"workspaces"`
}

// appSteps is the step list, as STANDARD.md says an app writes it. With onePass, as it says a one-pass app writes
// it: no clippy step, and every crate compiled by clippy's own compiler.
func appSteps(onePass bool) stepList {
	// The standard's own check, as the standard says an app has it: named, and run by the gate as the machine pins it.
	list := stepList{Checks: []check{{ID: "standard", Standard: true}}}
	shared := []string{"app/crates/core", "app/crates/macros"}
	for _, ws := range []struct {
		id    string
		reads []string
		at    string
	}{{"app", []string{"app"}, ""}, {"tools", append([]string{"tools"}, shared...), ""}, {"desk", append([]string{"desk"}, shared...), " --manifest-path src-tauri/Cargo.toml"}} {
		list.Checks = append(list.Checks,
			check{ID: ws.id + "-format", Cmd: "cargo fmt --all" + ws.at + " -- --check", Dir: ws.id, Reads: ws.reads},
			check{ID: ws.id + "-lock", Cmd: "cargo metadata --locked --offline --format-version 1 --no-deps" + ws.at, Dir: ws.id, Reads: ws.reads})
		f, lib := flags+ws.at, ""
		if ws.id == "app" {
			lib = "--lib "
		}
		s := space{ID: ws.id, Dir: ws.id, Reads: ws.reads,
			B:     []string{"cargo clippy " + f + " --all-targets -- -D warnings", "cargo test " + f + " --no-run"},
			Build: []string{"cargo build " + f},
			Tests: []string{"cargo test " + f + " --no-fail-fast " + lib + "--bins --tests"}}
		if onePass {
			s.OnePass, s.B = true, s.B[1:]
		}
		if ws.id == "app" {
			s.Package = []step{{Cmd: "cmake -P pack.cmake", Outputs: []string{"package"}}}
		}
		if ws.id == "desk" {
			s.Setup = []step{
				{Cmd: "sh bundle.sh", Reads: []string{"desk/web", "desk/bundle.sh"}, Outputs: []string{"dist"}, Systems: []string{"linux", "macos"}},
				{Cmd: "bundle.cmd", Reads: []string{"desk/web", "desk/bundle.cmd"}, Outputs: []string{"dist"}, Systems: []string{"windows"}}}
		}
		list.Workspaces = append(list.Workspaces, s)
	}
	return list
}

func writeSteps(root string, list stepList) error {
	raw, err := json.MarshalIndent(list, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, "gate.json"), append(raw, '\n'), 0o644)
}
