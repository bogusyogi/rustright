#!/usr/bin/env python3
"""Write the sample workspaces the gate is qualified on, and their crate graph.

The sample stands in for RightKit and CodeRight, at a size that builds in
minutes. Three workspaces share crates, as RightKit's do:

  main (Cargo.toml here): 27 crates
    macros       a proc macro most crates derive from
    codegen      a build script that reads a folder (rerun-if-changed=data)
    envcfg       a build script that reads a file and a variable
    shell_core   a library with a "test" feature
    l1_* to l4_* four layers of libraries, each on two of the layer below
    shell        CodeRight's Tauri shape (coderight 928dc407): a cdylib whose
                 dev-dependency turns on shell_core's "test" feature, so the
                 test build and the release build differ in feature set
    app_cli      a binary with a default feature, examples, one built with
                 the "extra" feature as well (rustright#5), and a test
    app_server   a binary with an example
    app_tools    two binaries in one package
  tools (tools/Cargo.toml): 7 crates on main's macros and l2_b, by path
    tools_a      a library with a doctest
    tools_g      a build script that watches the repository's .git/HEAD,
                 named literally (it does not follow a gitdir: link),
                 and a test that writes to CARGO_TARGET_TMPDIR
    tools_f      the binary; package.cmake packages it (a native tool step)
  hub (hub/Cargo.toml): a real Tauri 2 app, laid out as RightKit's e2e-app is:
    the frontend at the workspace's root (index.html, src/, package.json and
    its lock file), built by the workspace's setup step with node into dist/,
    with a manifest in the target folder (the setup's declared output)
    protocol     a library
    engine       a library on protocol and on main's l2_a, by path
    hub_app      src-tauri: the Tauri shell (tauri, tauri-build from the
                 registry; lib hub_app_lib as staticlib, cdylib and rlib, and
                 the hub_app binary). Its build script runs tauri-build, which
                 embeds ../dist, and a native build tool, cmake, that turns
                 native.txt into code in OUT_DIR

Integration tests in five crates; l4_b's waits while the file named by
SAMPLE_HOLD exists, so a test can keep the test lane busy.

graph.json records, for each crate, its workspace, its folder, the crates it
uses and those only its tests use, so the qualification computes which crates an
edit must rebuild. Usage: generate.py (writes beside itself, then cargo fmt and
cargo generate-lockfile for each workspace).
"""
import json
import pathlib
import shutil
import subprocess
import sys

HERE = pathlib.Path(__file__).resolve().parent
LAYERS = {1: "abcde", 2: "abcde", 3: "abcde", 4: "abcd"}
DEV = {"l2_c": ["l1_e"]}  # a dependency used by tests only


def layer_deps(layer, letter):
    """Two crates of the layer below: this letter's and the next one's."""
    below = LAYERS[layer - 1]
    i = below.index(letter) if letter in below else len(below) - 1
    return ["l%d_%s" % (layer - 1, below[i]), "l%d_%s" % (layer - 1, below[(i + 1) % len(below)])]


def crates():
    """name -> (workspace, folder, normal deps, dev deps, extra manifest, files)."""
    out = {}

    def add(name, deps, files, ws="main", dev=(), manifest="", folder=None, watches_commit=False):
        out[name] = {"ws": ws, "dir": folder or ("crates/" + name if ws == "main" else "tools/" + name),
                     "deps": list(deps), "dev": list(dev), "manifest": manifest, "files": files,
                     "watches_commit": watches_commit, "registry": []}

    add("macros", [], {"src/lib.rs": MACROS}, manifest="[lib]\nproc-macro = true\n")
    add("codegen", [], {"build.rs": CODEGEN_BUILD, "src/lib.rs": CODEGEN_LIB,
                        "data/greeting.txt": "hello from the data folder\n",
                        "data/motto.txt": "build only what changed\n",
                        "tests/data.rs": CODEGEN_TEST})
    add("envcfg", [], {"build.rs": ENVCFG_BUILD, "src/lib.rs": ENVCFG_LIB, "flavour.txt": "plain\n"})
    add("shell_core", ["macros"], {"src/lib.rs": SHELL_CORE}, manifest="[features]\ntest = []\n")
    l1_deps = {"a": ["codegen"], "b": ["codegen", "envcfg"], "c": ["envcfg"], "d": ["codegen"], "e": []}
    for layer, letters in LAYERS.items():
        for n, letter in enumerate(letters):
            name = "l%d_%s" % (layer, letter)
            deps = l1_deps[letter] if layer == 1 else layer_deps(layer, letter)
            files = {"src/lib.rs": layer_lib(name, ["macros"] + deps, 3 + n + layer)}
            add(name, ["macros"] + deps, files, dev=DEV.get(name, []))
    out["l1_a"]["files"]["tests/basic.rs"] = INTEGRATION % ("l1_a", "l1_a")
    out["l4_b"]["files"]["tests/hold.rs"] = HOLD_TEST
    out["l4_a"]["files"]["examples/walk.rs"] = EXAMPLE % ("walk", "l4_a")
    out["l4_a"]["files"]["examples/sum.rs"] = EXAMPLE % ("sum", "l4_a")
    out["l2_c"]["files"]["examples/peek.rs"] = EXAMPLE % ("peek", "l2_c")
    out["l3_b"]["files"]["examples/look.rs"] = EXAMPLE % ("look", "l3_b")
    out["l2_c"]["files"]["src/lib.rs"] += DEV_TEST
    add("shell", ["shell_core", "l2_a"], {"src/lib.rs": SHELL_LIB, "tests/mode.rs": SHELL_TEST,
                                          "examples/mode.rs": SHELL_EXAMPLE},
        dev=["shell_core+test"], manifest='[lib]\ncrate-type = ["cdylib", "rlib"]\n')
    add("app_cli", ["l4_a", "l4_b", "shell"], {"src/main.rs": APP_CLI, "tests/cli.rs": APP_CLI_TEST,
                                               "examples/demo.rs": DEMO, "examples/list.rs": EXAMPLE % ("list", "l4_a")},
        manifest="[features]\ndefault = []\nloud = []\nextra = []\n")
    add("app_server", ["l4_c", "l4_d", "envcfg"], {"src/main.rs": APP_SERVER,
                                                   "examples/serve_once.rs": EXAMPLE % ("serve_once", "l4_c")})
    add("app_tools", ["l3_a", "l3_e"], {"src/lib.rs": "//! Shared by the two tools.\n\n/// The tools' weight.\npub fn weight() -> u64 {\n    l3_a::weight() + l3_e::weight()\n}\n",
                                       "src/bin/tool_a.rs": TOOL % "tool_a", "src/bin/tool_b.rs": TOOL % "tool_b"})
    for name, deps in (("tools_a", ["macros", "l2_b"]), ("tools_b", ["macros", "tools_a"]), ("tools_c", ["macros", "tools_a"]),
                       ("tools_d", ["macros", "tools_b", "tools_c"]), ("tools_e", ["macros", "l2_b"])):
        add(name, deps, {"src/lib.rs": layer_lib(name, deps, len(name))}, ws="tools")
    lib = out["tools_a"]["files"]["src/lib.rs"]
    out["tools_a"]["files"]["src/lib.rs"] = lib.replace("\n#[cfg(test)]", DOCTEST + "\n#[cfg(test)]", 1)
    add("tools_g", ["macros"], {"build.rs": GIT_WATCH, "src/lib.rs": layer_lib("tools_g", ["macros"], 1),
                                "tests/scratch.rs": TMPDIR_TEST}, ws="tools", watches_commit=True)
    add("tools_f", ["tools_d", "tools_e", "tools_g"], {"src/main.rs": TOOLS_MAIN,
                                                       "tests/run.rs": INTEGRATION % ("tools_d", "tools_d")},
        ws="tools")
    add("protocol", ["macros"], {"src/lib.rs": layer_lib("protocol", ["macros"], 2)}, ws="hub", folder="hub/crates/protocol")
    add("engine", ["macros", "protocol", "l2_a"], {"src/lib.rs": layer_lib("engine", ["macros", "protocol", "l2_a"], 3)},
        ws="hub", folder="hub/crates/engine")
    add("hub_app", ["engine"], dict(HUB_SHELL, **{"native.txt": "plain\n"}), ws="hub", folder="hub/src-tauri",
        manifest=HUB_MANIFEST)
    out["hub_app"]["registry"] = ['tauri = "=2.12.5"']
    return out


def rel(frm, to):
    return "../" * (frm.count("/") + 1) + to


def manifest(name, c, all_crates):
    lines = ['[package]', 'name = "%s"' % name, 'version = "0.1.0"', 'edition = "2021"', 'publish = false', '']
    if c["manifest"]:
        lines += [c["manifest"].rstrip(), '']
    lines.append('[dependencies]')
    for dep in c["deps"]:
        lines.append('%s = { path = "%s" }' % (dep, rel(c["dir"], all_crates[dep]["dir"])))
    lines += c["registry"]
    if c["dev"]:
        lines += ['', '[dev-dependencies]']
        for dep in c["dev"]:
            dep, _, feature = dep.partition("+")
            extra = ', features = ["%s"]' % feature if feature else ""
            lines.append('%s = { path = "%s"%s }' % (dep, rel(c["dir"], all_crates[dep]["dir"]), extra))
    return "\n".join(lines) + "\n"


def write(path, text):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text, newline="\n") if sys.version_info >= (3, 10) else path.write_bytes(text.encode())


def main():
    all_crates = crates()
    for old in ("crates", "tools", "hub"):
        shutil.rmtree(HERE / old, ignore_errors=True)
    for name, c in all_crates.items():
        write(HERE / c["dir"] / "Cargo.toml", manifest(name, c, all_crates))
        for path, text in c["files"].items():
            if isinstance(text, bytes):
                (HERE / c["dir"] / path).parent.mkdir(parents=True, exist_ok=True)
                (HERE / c["dir"] / path).write_bytes(text)
            else:
                write(HERE / c["dir"] / path, text)
    profile = '\n[profile.release]\nopt-level = 1\ndebug = false\n'
    main_members = sorted(c["dir"] for c in all_crates.values() if c["ws"] == "main")
    write(HERE / "Cargo.toml", '[workspace]\nresolver = "2"\nexclude = ["tools", "hub"]\nmembers = [\n%s]\n%s' % (
        "".join('    "%s",\n' % m for m in main_members), profile))
    tools_members = sorted(c["dir"][len("tools/"):] for c in all_crates.values() if c["ws"] == "tools")
    write(HERE / "tools" / "Cargo.toml", '[workspace]\nresolver = "2"\nmembers = [\n%s]\n%s' % (
        "".join('    "%s",\n' % m for m in tools_members), profile))
    write(HERE / "tools" / "package.cmake", PACKAGE)
    hub_members = sorted(c["dir"][len("hub/"):] for c in all_crates.values() if c["ws"] == "hub")
    write(HERE / "hub" / "Cargo.toml", '[workspace]\nresolver = "2"\nmembers = [\n%s]\n%s' % (
        "".join('    "%s",\n' % m for m in hub_members), profile))
    for path, text in HUB_FRONTEND.items():
        write(HERE / "hub" / path, text)
    graph = {name: {"ws": c["ws"], "dir": c["dir"], "uses": sorted(c["deps"]),
                    "tests_use": sorted(d.split("+")[0] for d in c["dev"]), "watches_commit": c["watches_commit"]}
             for name, c in sorted(all_crates.items())}
    write(HERE / "graph.json", json.dumps(graph, indent=1) + "\n")
    for ws in (HERE, HERE / "tools", HERE / "hub"):
        # The hub's registry crates are locked from the registry, as an app's are.
        subprocess.run(["cargo", "generate-lockfile"] + ([] if ws.name == "hub" else ["--offline"]), cwd=ws, check=True)
        subprocess.run(["cargo", "fmt", "--all"], cwd=ws, check=True)


def layer_lib(name, deps, own):
    struct = "".join(part.capitalize() for part in name.split("_"))
    total = "".join(" + %s::weight()" % d for d in deps if d != "macros")
    return '''//! Crate %(name)s of the sample workspace.
use macros::Describe;

/// This crate, as a type the proc macro describes.
#[derive(Describe)]
pub struct %(struct)s;

/// This crate's own weight.
const OWN: u64 = %(own)d;

/// This crate's weight: its own and that of every crate it uses.
pub fn weight() -> u64 {
    OWN%(total)s
}

/// The crate's name, from the derive.
pub fn name() -> &'static str {
    %(struct)s::describe()
}

#[cfg(test)]
mod tests {
    #[test]
    fn weighs_something_and_knows_its_name() {
        assert!(super::weight() >= %(own)d);
        assert_eq!(super::name(), "%(struct)s");
    }
}
''' % {"name": name, "struct": struct, "own": own, "total": total}


MACROS = '''//! The derive the sample's crates share.
use proc_macro::{TokenStream, TokenTree};

/// `describe()` on a struct returns the struct's name.
#[proc_macro_derive(Describe)]
pub fn derive_describe(input: TokenStream) -> TokenStream {
    let mut tokens = input.into_iter();
    let mut name = None;
    for token in tokens.by_ref() {
        if matches!(&token, TokenTree::Ident(ident) if ident.to_string() == "struct") {
            if let Some(TokenTree::Ident(ident)) = tokens.next() {
                name = Some(ident.to_string());
            }
            break;
        }
    }
    let name = name.expect("Describe is for structs");
    format!("impl {name} {{ pub fn describe() -> &'static str {{ \\"{name}\\" }} }}")
        .parse()
        .expect("valid tokens")
}
'''

CODEGEN_BUILD = '''//! Turns each file in data/ into a constant. Watches the whole folder.
use std::{env, fs, path::Path};

fn main() {
    println!("cargo:rerun-if-changed=data");
    let mut paths: Vec<_> = fs::read_dir("data")
        .expect("data folder")
        .map(|entry| entry.expect("entry").path())
        .collect();
    paths.sort();
    let mut out = String::new();
    for path in paths {
        let stem = path.file_stem().expect("name").to_string_lossy().to_uppercase();
        let text = fs::read_to_string(&path).expect("text");
        out.push_str(&format!("/// From data/.\\npub const {stem}: &str = {:?};\\n", text.trim()));
    }
    let dest = Path::new(&env::var("OUT_DIR").expect("OUT_DIR")).join("data.rs");
    fs::write(dest, out).expect("write");
}
'''

CODEGEN_LIB = '''//! Constants generated from the files in data/.
include!(concat!(env!("OUT_DIR"), "/data.rs"));

/// The weight of the generated text.
pub fn weight() -> u64 {
    (GREETING.len() + MOTTO.len()) as u64
}
'''

CODEGEN_TEST = '''#[test]
fn the_data_folder_was_read_when_this_was_built() {
    let greeting = std::fs::read_to_string(concat!(env!("CARGO_MANIFEST_DIR"), "/data/greeting.txt"))
        .expect("greeting");
    assert_eq!(codegen::GREETING, greeting.trim());
}
'''

ENVCFG_BUILD = '''//! Reads flavour.txt, or SAMPLE_FLAVOUR when it is set.
use std::{env, fs};

fn main() {
    println!("cargo:rerun-if-changed=flavour.txt");
    println!("cargo:rerun-if-env-changed=SAMPLE_FLAVOUR");
    let flavour = env::var("SAMPLE_FLAVOUR")
        .unwrap_or_else(|_| fs::read_to_string("flavour.txt").expect("flavour.txt"));
    println!("cargo:rustc-env=SAMPLE_FLAVOUR_VALUE={}", flavour.trim());
}
'''

ENVCFG_LIB = '''//! The flavour the build script found.

/// The flavour, as built.
pub fn flavour() -> &'static str {
    env!("SAMPLE_FLAVOUR_VALUE")
}

/// The flavour's weight.
pub fn weight() -> u64 {
    flavour().len() as u64
}
'''

SHELL_CORE = '''//! The core under the shell. Its "test" feature is for the shell's tests.
use macros::Describe;

/// The core, described.
#[derive(Describe)]
pub struct ShellCore;

/// "test" when built with the test feature, "release" otherwise.
pub fn mode() -> &'static str {
    if cfg!(feature = "test") {
        "test"
    } else {
        "release"
    }
}

/// The core's weight.
pub fn weight() -> u64 {
    ShellCore::describe().len() as u64
}
'''

SHELL_LIB = '''//! A cdylib over shell_core, as a Tauri app's library is.

/// The mode shell_core was built in.
pub fn core_mode() -> &'static str {
    shell_core::mode()
}

/// The shell's weight.
pub fn weight() -> u64 {
    shell_core::weight() + l2_a::weight()
}
'''

SHELL_TEST = '''#[test]
fn the_tests_see_the_core_built_with_its_test_feature() {
    assert_eq!(shell::core_mode(), "test");
}
'''

SHELL_EXAMPLE = '''fn main() {
    println!("{}", shell::core_mode());
}
'''

INTEGRATION = '''#[test]
fn the_crate_works_from_outside() {
    assert!(%s::weight() > 0);
    assert!(!%s::name().is_empty());
}
'''

HOLD_TEST = '''use std::{path::Path, thread, time::Duration, time::Instant};

/// Waits while the file SAMPLE_HOLD names exists (at most two minutes), so a
/// test of the gate can keep this test lane busy.
#[test]
fn waits_while_asked_to() {
    if let Ok(path) = std::env::var("SAMPLE_HOLD") {
        let started = Instant::now();
        while Path::new(&path).exists() && started.elapsed() < Duration::from_secs(120) {
            thread::sleep(Duration::from_millis(50));
        }
    }
    assert!(l4_b::weight() > 0);
}
'''

EXAMPLE = '''fn main() {
    println!("%s {}", %s::weight());
}
'''

DEV_TEST = '''
#[cfg(test)]
mod with_a_test_only_dependency {
    #[test]
    fn uses_l1_e() {
        assert!(l1_e::weight() > 0);
    }
}
'''

DEMO = '''fn main() {
    println!("{}", cfg!(feature = "extra"));
}
'''

APP_CLI = '''//! The command-line app.

fn main() {
    let total = l4_a::weight() + l4_b::weight() + shell::weight();
    if cfg!(feature = "loud") {
        println!("TOTAL {total}");
    } else {
        println!("total {total}");
    }
}
'''

APP_CLI_TEST = '''#[test]
fn the_binary_runs() {
    let out = std::process::Command::new(env!("CARGO_BIN_EXE_app_cli"))
        .output()
        .expect("run");
    assert!(out.status.success());
    assert!(String::from_utf8_lossy(&out.stdout).to_lowercase().starts_with("total"));
}
'''

APP_SERVER = '''//! The server app, which answers once.

fn main() {
    println!(
        "serving {} with {}",
        l4_c::weight() + l4_d::weight(),
        envcfg::flavour()
    );
}
'''

TOOL = '''fn main() {
    println!("%s {}", app_tools::weight());
}
'''

TOOLS_MAIN = '''//! The tools workspace's binary.

fn main() {
    println!("tools {}", tools_d::weight() + tools_e::weight() + tools_g::weight());
}
'''

DOCTEST = '''
/// Whether the crate weighs anything.
///
/// ```
/// assert!(tools_a::positive());
/// ```
pub fn positive() -> bool {
    weight() > 0
}
'''

GIT_WATCH = '''//! Watches the repository's HEAD, as a build script that stamps a version
//! from git does. It reads nothing from it: the crate is the same for every
//! commit, but Cargo runs the script again, and rebuilds the crate and those
//! that use it, whenever HEAD changes.
//!
//! It names `.git/HEAD` and `.git/refs/tags` literally, beside the first `.git`
//! it finds, as a script that runs `git describe` does, and does not follow a
//! `gitdir:` link. Where either path is missing, Cargo runs the script again
//! on every build, not once per commit.
use std::{env, path::PathBuf};

fn main() {
    let mut dir = PathBuf::from(env::var("CARGO_MANIFEST_DIR").expect("manifest dir"));
    loop {
        if dir.join(".git").exists() {
            println!("cargo:rerun-if-changed={}", dir.join(".git/HEAD").display());
            println!("cargo:rerun-if-changed={}", dir.join(".git/refs/tags").display());
            return;
        }
        if !dir.pop() {
            return;
        }
    }
}
'''

TMPDIR_TEST = '''#[test]
fn writes_its_scratch_file_where_cargo_says() {
    let dir = std::path::Path::new(env!("CARGO_TARGET_TMPDIR"));
    std::fs::write(dir.join("tools_g-scratch.txt"), "scratch").expect("write");
    assert_eq!(tools_g::weight(), 1);
}
'''

PACKAGE = '''# The tools workspace's package, made by a native build tool: the tools
# binary and what it prints. The gate counts cmake under the machine's
# allowance. Run by the package step with the gate's CARGO_TARGET_DIR.
set(target "$ENV{CARGO_TARGET_DIR}")
file(GLOB binary "${target}/release/tools_f" "${target}/release/tools_f.exe")
if(NOT binary)
  message(FATAL_ERROR "no tools_f in ${target}/release")
endif()
file(REMOVE_RECURSE "${target}/package")
file(COPY ${binary} DESTINATION "${target}/package")
execute_process(COMMAND ${binary} OUTPUT_FILE "${target}/package/weight.txt" RESULT_VARIABLE failed)
if(failed)
  message(FATAL_ERROR "tools_f failed: ${failed}")
endif()
'''

def png(size=32):
    """A square RGBA PNG of one colour: the icon Tauri needs to build."""
    import struct
    import zlib

    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data) & 0xffffffff)
    rows = b"".join(b"\0" + b"\x2b\x6c\xb0\xff" * size for _ in range(size))
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", size, size, 8, 6, 0, 0, 0)) +
            chunk(b"IDAT", zlib.compress(rows)) + chunk(b"IEND", b""))


def ico(image, size=32):
    """A Windows icon holding one PNG, for the resource tauri-build embeds on Windows."""
    import struct
    return struct.pack("<HHH", 0, 1, 1) + struct.pack("<BBBBHHII", size, size, 0, 0, 1, 32, len(image), 22) + image


HUB_MANIFEST = '''[lib]
name = "hub_app_lib"
crate-type = ["staticlib", "cdylib", "rlib"]

[[bin]]
name = "hub_app"
path = "src/main.rs"

[features]
# Tauri's embedded-frontend mode, which `tauri build` turns on: the frontend in
# ../dist is compiled into the program. On by default here, so every step
# builds the program that ships.
default = ["custom-protocol"]
custom-protocol = ["tauri/custom-protocol"]

[build-dependencies]
tauri-build = { version = "=2.7.4", features = [] }
'''

HUB_SHELL = {
    "build.rs": '''//! The hub's build script, as a Tauri app's is: tauri-build reads
//! tauri.conf.json and the frontend in ../dist, which the workspace's setup
//! step built. It also runs a native build tool, cmake, that turns native.txt
//! into code. The gate lets cmake run here because a build step may compile.
use std::{env, process::Command};

fn main() {
    println!("cargo:rerun-if-changed=../dist");
    println!("cargo:rerun-if-changed=native.cmake");
    println!("cargo:rerun-if-changed=native.txt");
    let out = env::var("OUT_DIR").expect("OUT_DIR");
    let status = Command::new("cmake")
        .arg(format!("-DOUT={}", out))
        .args(["-P", "native.cmake"])
        .status()
        .expect("run cmake");
    assert!(status.success(), "cmake: {}", status);
    tauri_build::build();
}
''',
    "native.cmake": '''# The hub's native build step, run by its build script with OUT set to
# OUT_DIR: native.txt becomes a constant.
file(READ "${CMAKE_CURRENT_LIST_DIR}/native.txt" word)
string(STRIP "${word}" word)
file(WRITE "${OUT}/native.rs" "/// Made by cmake.\\npub const NATIVE: &str = \\"${word}\\";\\n")
''',
    "src/lib.rs": '''//! The hub's Tauri shell: a window over the frontend in ../dist, which is
//! compiled into the program.
include!(concat!(env!("OUT_DIR"), "/native.rs"));

/// What the hub reports: the engine's weight and the part cmake made.
pub fn summary() -> String {
    format!("hub {} {}", engine::weight(), NATIVE)
}

#[tauri::command]
fn hub_summary() -> String {
    summary()
}

/// Opens the window. The tests do not call it: they need no display.
pub fn run() {
    tauri::Builder::default()
        .invoke_handler(tauri::generate_handler![hub_summary])
        .run(tauri::generate_context!())
        .expect("the hub failed to start");
}

#[cfg(test)]
mod tests {
    #[test]
    fn the_summary_names_the_native_part() {
        assert!(super::summary().ends_with(super::NATIVE));
    }
}
''',
    "src/main.rs": '''//! The hub's program. `hub_app --summary` prints what it reports, with no window.

fn main() {
    if std::env::args().any(|arg| arg == "--summary") {
        println!("{}", hub_app_lib::summary());
        return;
    }
    hub_app_lib::run();
}
''',
    "tauri.conf.json": '''{
  "productName": "Hub",
  "mainBinaryName": "hub_app",
  "version": "0.1.0",
  "identifier": "dev.rustright.sample.hub",
  "build": {
    "frontendDist": "../dist"
  },
  "app": {
    "windows": [{ "label": "main", "title": "Hub", "width": 800, "height": 600 }],
    "security": { "csp": "default-src 'self'" }
  },
  "bundle": {
    "active": false,
    "icon": ["icons/icon.png", "icons/icon.ico"]
  }
}
''',
    # tauri-build watches capabilities/: an app without it rebuilds on every
    # build, and the gate refuses that rebuild in the test lane.
    "capabilities/default.json": '''{
  "identifier": "default",
  "description": "What the hub's window may use.",
  "windows": ["main"],
  "permissions": ["core:default"]
}
''',
    "icons/icon.png": png(),
    "icons/icon.ico": ico(png()),
}

HUB_FRONTEND = {
    "index.html": '<!doctype html>\n<title>hub</title>\n<p id="summary">one</p>\n<script type="module" src="./main.js"></script>\n',
    "src/main.js": '''// The hub's frontend: asks the shell for its summary.
const { invoke } = window.__TAURI__.core;
invoke("hub_summary").then((text) => {
  document.getElementById("summary").textContent = text;
});
''',
    "package.json": '{\n  "name": "hub",\n  "private": true,\n  "scripts": {\n    "build": "node build.mjs"\n  }\n}\n',
    "package-lock.json": '{\n  "name": "hub",\n  "lockfileVersion": 3,\n  "requires": true,\n  "packages": {\n    "": {\n      "name": "hub"\n    }\n  }\n}\n',
    "build.mjs": '''// The hub's frontend build, as an app's `npm run build` is: index.html and
// src/ into dist/, which tauri.conf.json names, and a manifest of what it
// wrote into the gate's target folder, the setup step's declared output.
import { createHash } from "node:crypto";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const files = { "index.html": join(here, "index.html"), "main.js": join(here, "src", "main.js") };
const manifest = {};
mkdirSync(join(here, "dist"), { recursive: true });
for (const [name, from] of Object.entries(files)) {
  const bytes = readFileSync(from);
  writeFileSync(join(here, "dist", name), bytes);
  manifest[name] = createHash("sha256").update(bytes).digest("hex");
}
const target = process.env.CARGO_TARGET_DIR;
if (!target) throw new Error("no CARGO_TARGET_DIR: the gate's setup step runs this");
mkdirSync(join(target, "frontend"), { recursive: true });
writeFileSync(join(target, "frontend", "manifest.json"), JSON.stringify(manifest) + "\\n");
''',
}

if __name__ == "__main__":
    main()
