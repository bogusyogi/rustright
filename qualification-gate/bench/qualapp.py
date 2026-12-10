#!/usr/bin/env python3
"""Write the qualification app: a repository the size and shape of a small
real app, with real dependencies from crates.io.

The lab's worlds and the sample workspace compile in a second or two, which
is right for finding wrong behaviour and useless for measuring time: there
the gate's own overhead is as large as the work. This app compiles for
minutes cold, like the apps the gate is for.

  app/     the app's workspace (its own Cargo.lock)
    macros   a proc macro, used by every library
    core     types with serde derives; serde, serde_json, thiserror
    store    regex, core
    engine   tokio, core, store
    cli      the program; clap, engine; an integration test
  tools/   a second workspace that uses app/crates/core by path, and some
           of the same crates.io packages as the app
  desk/    a third, laid out as a Tauri app is: the frontend's folder is the
           workspace's folder, a setup step builds web/ into dist/, and the
           Rust crate one folder below, in src-tauri/, embeds dist/
  docs/    a file no workspace reads

Needs the network once, to resolve and fetch the dependencies. Every build
after that is --locked --offline.
"""
import json
import pathlib
import subprocess
import sys

PY = "python" if sys.platform == "win32" else "python3"
FLAGS = "--workspace --locked --offline --release"

DEPS = {
    "serde": 'serde = { version = "1", features = ["derive"] }',
    "serde_json": 'serde_json = "1"',
    "thiserror": 'thiserror = "2"',
    "regex": 'regex = "1"',
    "tokio": 'tokio = { version = "1", features = ["rt-multi-thread", "macros", "sync", "time"] }',
    "clap": 'clap = { version = "4", features = ["derive"] }',
}

MACROS = '''use proc_macro::TokenStream;

/// Adds `fn tag() -> &'static str` with the item's name.
#[proc_macro_attribute]
pub fn tagged(_attr: TokenStream, item: TokenStream) -> TokenStream {
    let mut name = String::new();
    let mut next = false;
    for token in item.clone() {
        let text = token.to_string();
        if next {
            name = text;
            break;
        }
        next = text == "struct";
    }
    let more: TokenStream = format!(
        "impl {name} {{ pub fn tag() -> &'static str {{ \\"{name}\\" }} }}"
    )
    .parse()
    .unwrap();
    let mut out = item;
    out.extend(more);
    out
}
'''


BUNDLE = """# Stands in for the frontend's build: web/ into dist/.
import pathlib
here = pathlib.Path(__file__).resolve().parent
(here / "dist").mkdir(exist_ok=True)
(here / "dist" / "index.txt").write_text((here / "web" / "index.src").read_text().upper(), newline="\\n")
"""

PACK = """# The package: the program, copied by a native tool into the build folder.
set(target "$ENV{CARGO_TARGET_DIR}")
file(GLOB binary "${target}/release/cli" "${target}/release/cli.exe")
if(NOT binary)
  message(FATAL_ERROR "no cli in ${target}/release")
endif()
file(REMOVE_RECURSE "${target}/package")
file(COPY ${binary} DESTINATION "${target}/package")
"""


def records(prefix, count):
    """Source with weight: `count` record types with serde derives and code over them."""
    out = []
    for n in range(count):
        name = "%s%d" % (prefix, n)
        out.append('''
#[macros::tagged]
#[derive(Debug, Clone, PartialEq, Default, Serialize, Deserialize)]
pub struct %(name)s {
    pub id: u64,
    pub name: String,
    pub tags: Vec<String>,
    pub score: f64,
    pub parent: Option<u64>,
    pub fields: BTreeMap<String, String>,
}

impl %(name)s {
    pub fn make(id: u64) -> Self {
        let mut fields = BTreeMap::new();
        for n in 0..(id %% 5) {
            fields.insert(format!("k{n}"), format!("v{}", n * id));
        }
        Self {
            id,
            name: format!("%(name)s-{id}"),
            tags: (0..id %% 4).map(|n| format!("t{n}")).collect(),
            score: id as f64 * %(n)d.5,
            parent: id.checked_sub(1),
            fields,
        }
    }

    pub fn weight(&self) -> usize {
        self.name.len()
            + self.tags.iter().map(String::len).sum::<usize>()
            + self.fields.iter().map(|(k, v)| k.len() + v.len()).sum::<usize>()
    }
}
''' % {"name": name, "n": n})
    return "".join(out)


def lib(prefix, count, uses, body):
    head = "use serde::{Deserialize, Serialize};\nuse std::collections::BTreeMap;\n"
    return head + uses + "\npub const OWN: u64 = 1;\n" + records(prefix, count) + body


def manifest(name, deps, extra=""):
    return '[package]\nname = "%s"\nversion = "0.1.0"\nedition = "2021"\n%s\n[dependencies]\n%s\n' % (name, extra, "\n".join(deps))


def path_dep(name, where):
    return '%s = { path = "%s" }' % (name, where)


def write(root, weight=24):
    root = pathlib.Path(root)

    def put(rel, text):
        path = root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text, newline="\n")

    put("docs/README.md", "The qualification app.\n")
    # One toolchain for every workspace, pinned (STANDARD.md P2): the one installed here, so that nothing is
    # downloaded. A channel such as "stable" would have rustup fetch the newest release on a machine that has
    # another, under the gate and under plain Cargo alike.
    version = subprocess.run(["rustc", "-V"], stdout=subprocess.PIPE, text=True, check=True).stdout.split()[1]
    # with its components: rustup installs a pinned toolchain it does not have without rustfmt and clippy (the Dell, 11 December)
    put("rust-toolchain.toml", '[toolchain]\nchannel = "%s"\ncomponents = ["rustfmt", "clippy"]\n' % version)
    put(".gitignore", "target/\ndist/\n")
    put("app/Cargo.toml", '[workspace]\nresolver = "2"\nmembers = ["crates/macros", "crates/core", "crates/store", "crates/engine", "crates/cli"]\n')
    put("app/crates/macros/Cargo.toml", manifest("macros", [], "\n[lib]\nproc-macro = true\n"))
    put("app/crates/macros/src/lib.rs", MACROS)

    put("app/crates/core/Cargo.toml", manifest("core_types", [DEPS["serde"], DEPS["serde_json"], DEPS["thiserror"], path_dep("macros", "../macros")]))
    put("app/crates/core/src/lib.rs", lib("Core", weight, "", '''
#[derive(Debug, thiserror::Error)]
pub enum Error {
    #[error("not valid JSON: {0}")]
    Json(#[from] serde_json::Error),
    #[error("nothing with id {0}")]
    Missing(u64),
}

pub fn round_trip(id: u64) -> Result<Core0, Error> {
    let text = serde_json::to_string(&Core0::make(id))?;
    Ok(serde_json::from_str(&text)?)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_record_survives_json() {
        assert_eq!(round_trip(7).unwrap(), Core0::make(7));
        assert_eq!(Core0::tag(), "Core0");
    }
}
'''))

    put("app/crates/store/Cargo.toml", manifest("store", [DEPS["serde"], DEPS["regex"], path_dep("core_types", "../core"), path_dep("macros", "../macros")]))
    put("app/crates/store/src/lib.rs", lib("Row", weight, "use core_types::Core0;\n", '''
pub fn find(pattern: &str, upto: u64) -> Vec<Core0> {
    let wanted = regex::Regex::new(pattern).expect("a valid pattern");
    (0..upto).map(Core0::make).filter(|c| wanted.is_match(&c.name)).collect()
}

#[cfg(test)]
mod tests {
    #[test]
    fn finds_by_pattern() {
        assert_eq!(super::find("-1[0-9]$", 30).len(), 10);
    }
}
'''))

    put("app/crates/engine/Cargo.toml", manifest("engine", [DEPS["serde"], DEPS["tokio"], path_dep("core_types", "../core"), path_dep("store", "../store"), path_dep("macros", "../macros")]))
    put("app/crates/engine/src/lib.rs", lib("Job", weight, "", '''
pub async fn total(pattern: String, upto: u64) -> usize {
    let (send, mut recv) = tokio::sync::mpsc::channel(8);
    let worker = tokio::spawn(async move {
        for found in store::find(&pattern, upto) {
            if send.send(found.weight()).await.is_err() {
                break;
            }
        }
    });
    let mut sum = 0;
    while let Some(weight) = recv.recv().await {
        sum += weight;
    }
    worker.await.expect("the worker ends");
    sum + core_types::OWN as usize + store::OWN as usize - 2
}

#[cfg(test)]
mod tests {
    #[tokio::test]
    async fn adds_up() {
        assert!(super::total("-1[0-9]$".into(), 30).await > 0);
    }
}
'''))

    put("app/crates/cli/Cargo.toml", manifest("cli", [DEPS["clap"], DEPS["tokio"], path_dep("engine", "../engine")]))
    put("app/crates/cli/src/main.rs", '''use clap::Parser;

const OWN: u64 = 1;

/// The qualification app.
#[derive(Parser)]
struct Args {
    #[arg(long, default_value = "-1[0-9]$")]
    pattern: String,
    #[arg(long, default_value_t = 30)]
    upto: u64,
}

#[tokio::main]
async fn main() {
    let args = Args::parse();
    println!("{}", engine::total(args.pattern, args.upto).await + OWN as usize - 1);
}
''')
    put("app/crates/cli/tests/runs.rs", '''#[test]
fn the_program_prints_a_number() {
    let out = std::process::Command::new(env!("CARGO_BIN_EXE_cli")).output().unwrap();
    assert!(out.status.success());
    let text = String::from_utf8(out.stdout).unwrap();
    assert!(text.trim().parse::<usize>().unwrap() > 0, "{text}");
}
''')
    put("app/pack.cmake", PACK)

    put("tools/Cargo.toml", '[workspace]\nresolver = "2"\nmembers = ["tool"]\n')
    put("tools/tool/Cargo.toml", manifest("tool", [DEPS["clap"], DEPS["serde"], DEPS["serde_json"], path_dep("core_types", "../../app/crates/core"), path_dep("macros", "../../app/crates/macros")]))
    put("tools/tool/src/main.rs", lib("Tool", max(weight // 3, 2), "use clap::Parser;\n", '''
/// Prints a record as JSON.
#[derive(Parser)]
struct Args {
    #[arg(long, default_value_t = 7)]
    id: u64,
}

fn main() {
    let args = Args::parse();
    let record = core_types::round_trip(args.id).expect("a record");
    println!("{}", serde_json::to_string(&record).expect("JSON"));
    let _ = Tool0::make(args.id).weight();
}

#[cfg(test)]
mod tests {
    #[test]
    fn a_tool_record_has_weight() {
        assert!(super::Tool0::make(3).weight() > 0);
    }
}
'''))
    put("desk/web/index.src", "the screen\n")
    put("desk/bundle.py", BUNDLE)
    put("desk/src-tauri/Cargo.toml", '[workspace]\n\n' + manifest("desk", [DEPS["serde"], DEPS["serde_json"], path_dep("core_types", "../../app/crates/core"),
                                                                         path_dep("macros", "../../app/crates/macros")]))
    put("desk/src-tauri/src/main.rs", lib("Desk", max(weight // 3, 2), "", '''
fn main() {
    let record = core_types::round_trip(OWN).expect("a record");
    println!("{}{}", include_str!("../../dist/index.txt").trim(), record.weight() + Desk0::make(OWN).weight());
}
'''))
    put("gate.json", json.dumps(steps(), indent=1) + "\n")


def steps(one_pass=False):
    """The step list, as STANDARD.md says an app writes it. With one_pass, as it says a one-pass app writes it:
    no clippy step, and every crate compiled by clippy's own compiler."""
    # The standard's own check, as the standard says an app has it: named, and run by the gate as the machine pins it.
    checks = [{"id": "standard", "standard": True}]
    spaces = []
    shared = ["app/crates/core", "app/crates/macros"]
    for ws, reads, at in (("app", ["app"], ""), ("tools", ["tools"] + shared, ""), ("desk", ["desk"] + shared, " --manifest-path src-tauri/Cargo.toml")):
        checks.append({"id": ws + "-format", "cmd": "cargo fmt --all%s -- --check" % at, "dir": ws, "reads": reads})
        checks.append({"id": ws + "-lock", "cmd": "cargo metadata --locked --offline --format-version 1 --no-deps" + at, "dir": ws, "reads": reads})
        flags = FLAGS + at
        space = {"id": ws, "dir": ws, "reads": reads,
                 "b": ["cargo clippy %s --all-targets -- -D warnings" % flags, "cargo test %s --no-run" % flags],
                 "build": ["cargo build %s" % flags],
                 "tests": ["cargo test %s --no-fail-fast %s--bins --tests" % (flags, "--lib " if ws == "app" else "")]}
        if one_pass:
            space["one_pass"], space["b"] = True, space["b"][1:]
        if ws == "app":
            space["package"] = [{"cmd": "cmake -P pack.cmake", "outputs": ["package"]}]
        if ws == "desk":
            space["setup"] = [{"cmd": "%s bundle.py" % PY, "reads": ["desk/web", "desk/bundle.py"], "outputs": ["dist"]}]
        spaces.append(space)
    return {"checks": checks, "workspaces": spaces}


def prepare(root, env=None):
    """Resolve, fetch and format. Needs the network."""
    for ws in ("app", "tools", "desk/src-tauri"):
        for cmd in (["cargo", "generate-lockfile"], ["cargo", "fetch", "--locked"], ["cargo", "fmt", "--all"]):
            subprocess.run(cmd, cwd=str(pathlib.Path(root, ws)), env=env, check=True)


if __name__ == "__main__":
    write(sys.argv[1], int(sys.argv[2]) if len(sys.argv) > 2 else 24)
    prepare(sys.argv[1])
