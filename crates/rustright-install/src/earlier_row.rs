//! A program the gate did not rebuild for HEAD is vouched for by an earlier compile of the same sources (BROKER-CONTRACT GB-110).
//!
//! The gate records a program's digest only in the run that built it. When a later commit changes nothing the program is built from, the gate
//! answers that unit from its cache, the program on disk is still the one it built, and HEAD's receipt has no row for it. `gate-output` then refused
//! an install although nothing was wrong: on 17 November three receipts in a row lacked `rustright-watchdog` for that reason, each after a commit
//! that touched no file of it.
//!
//! This module finds, among the receipts of this repository, one whose compile built that program and proves that the program's inputs are the
//! same in that commit and in HEAD. The inputs are not a list of folders somebody believes in. They are what the compiler said it read: the
//! dep-info files Cargo writes beside its outputs, for the program's crate and every workspace crate it depends on (Cargo.lock names those).
//! Anything that cannot be established refuses, and the caller falls back to its own refusal.
//!
//! The functions here are pure (text in, answer out); `gate_output` reads the files and asks git.

use std::collections::{BTreeMap, BTreeSet};

/// A build file: a change to one can change any program, whatever the compiler read.
pub(crate) fn is_build_file(path: &str) -> bool {
    let name = path.rsplit('/').next().unwrap_or(path);
    matches!(name, "Cargo.toml" | "Cargo.lock" | "build.rs" | "rust-toolchain" | "rust-toolchain.toml") || path.split('/').any(|part| part == ".cargo")
}

/// The crate name as Cargo writes it in file names: `rustright-service` is `rustright_service`.
pub(crate) fn file_stem_of(name: &str) -> String {
    name.replace('-', "_")
}

/// Whether `file` is the dep-info of a build of the crate or program `name`: `<name with underscores>-<16 hex>.d`.
pub(crate) fn is_dep_info_of(file: &str, name: &str) -> bool {
    let Some(rest) = file.strip_prefix(&file_stem_of(name)).and_then(|rest| rest.strip_prefix('-')).and_then(|rest| rest.strip_suffix(".d")) else {
        return false;
    };
    rest.len() == 16 && rest.bytes().all(|byte| byte.is_ascii_digit() || (b'a'..=b'f').contains(&byte))
}

/// What one dep-info file says the compiler read: the source paths as written, and whether it also names an environment variable.
pub(crate) struct DepInfo {
    pub sources: Vec<String>,
    pub reads_environment: bool,
}

/// Reads a dep-info file. Every input is written once more as a rule of its own, `<path>:` alone on a line, with spaces escaped as `\ `; those
/// lines are the list. A `# env-dep:` line means the output also depends on an environment variable, except the `CLIPPY_*` ones clippy-driver
/// adds to the dep-info of its own check runs, which share the folder with the release build and produce no program.
pub(crate) fn dep_info(text: &str) -> DepInfo {
    let mut sources = Vec::new();
    let mut reads_environment = false;
    for line in text.lines() {
        if let Some(variable) = line.strip_prefix("# env-dep:") {
            // `CARGO_PKG_*` is set by cargo from the package's manifest, a read of `Cargo.toml`, and any changed `Cargo.toml` already
            // refuses (`is_build_file`).
            reads_environment |= !variable.starts_with("CLIPPY_") && !variable.starts_with("CARGO_PKG_");
        } else if let Some(path) = line.strip_suffix(':').filter(|path| !path.is_empty() && !path.starts_with('#') && !path.contains(": ")) {
            sources.push(path.replace("\\ ", " "));
        }
    }
    DepInfo { sources, reads_environment }
}

/// A path the compiler wrote, relative to the workspace root, as git names it: `/` between parts, no `.` and no `..`. `None` for a path that is
/// absolute or leaves the root.
pub(crate) fn repository_path(written: &str) -> Option<String> {
    let written = if cfg!(windows) { written.replace('\\', "/") } else { written.to_owned() };
    if written.starts_with('/') || written.as_bytes().get(1) == Some(&b':') {
        return None;
    }
    let mut parts: Vec<&str> = Vec::new();
    for part in written.split('/') {
        match part {
            "" | "." => {}
            ".." => {
                parts.pop()?;
            }
            other => parts.push(other),
        }
    }
    (!parts.is_empty()).then(|| parts.join("/"))
}

/// The workspace packages `package` is built from, itself included, read from `Cargo.lock`: a package with no `source` is one of the
/// workspace's own, and only those can depend on one another. `None` when the lock does not name `package` as a workspace package.
pub(crate) fn workspace_closure(lock: &str, package: &str) -> Option<BTreeSet<String>> {
    let mut own: BTreeMap<String, Vec<String>> = BTreeMap::new();
    let (mut name, mut external, mut dependencies, mut in_dependencies) = (None::<String>, false, Vec::new(), false);
    let mut close = |name: &mut Option<String>, external: &mut bool, dependencies: &mut Vec<String>| {
        if let Some(name) = name.take() {
            if !*external {
                own.insert(name, std::mem::take(dependencies));
            }
        }
        *external = false;
        dependencies.clear();
    };
    for line in lock.lines() {
        let line = line.trim();
        if line == "[[package]]" {
            close(&mut name, &mut external, &mut dependencies);
            in_dependencies = false;
        } else if in_dependencies {
            match line.strip_prefix('"') {
                // An entry is `"name"`, `"name version"` or `"name version (source)"`.
                Some(entry) => dependencies.push(entry.split([' ', '"']).next().unwrap_or_default().to_owned()),
                None => in_dependencies = false,
            }
        } else if let Some(value) = line.strip_prefix("name = \"") {
            name = Some(value.trim_end_matches('"').to_owned());
        } else if line.starts_with("source = ") {
            external = true;
        } else if let Some(inline) = line.strip_prefix("dependencies = [") {
            // Cargo writes one entry a line; an array closed on its own line is read all the same.
            in_dependencies = !inline.ends_with(']');
            dependencies.extend(inline.trim_end_matches(']').split(',').filter_map(|entry| entry.trim().strip_prefix('"')).map(|entry| entry.split([' ', '"']).next().unwrap_or_default().to_owned()));
        }
    }
    close(&mut name, &mut external, &mut dependencies);
    if !own.contains_key(package) {
        return None;
    }
    let mut closure = BTreeSet::new();
    let mut queue = vec![package.to_owned()];
    while let Some(next) = queue.pop() {
        if let Some(dependencies) = own.get(&next) {
            if closure.insert(next) {
                queue.extend(dependencies.iter().filter(|dependency| own.contains_key(*dependency)).cloned());
            }
        }
    }
    Some(closure)
}

/// The `[package]` name in a `Cargo.toml`.
pub(crate) fn package_name(manifest: &str) -> Option<String> {
    let mut in_package = false;
    for line in manifest.lines() {
        let line = line.trim();
        if line.starts_with('[') {
            in_package = line == "[package]";
        } else if in_package {
            if let Some(value) = line.strip_prefix("name").map(str::trim_start).and_then(|rest| rest.strip_prefix('=')) {
                return Some(value.trim().trim_matches('"').to_owned()).filter(|name| !name.is_empty());
            }
        }
    }
    None
}

/// The first changed path that can change a program built from `inputs`: a build file, or one of the inputs. `None` when none can.
pub(crate) fn blocking_change<'a>(changed: &'a [String], inputs: &BTreeSet<String>) -> Option<&'a str> {
    changed.iter().map(String::as_str).find(|path| is_build_file(path) || inputs.contains(*path))
}

#[cfg(test)]
mod tests {
    use super::*;

    const LOCK: &str = r#"
version = 4

[[package]]
name = "libc"
version = "0.2.1"
source = "registry+https://github.com/rust-lang/crates.io-index"
checksum = "aa"

[[package]]
name = "rustright-core"
version = "0.1.1"
dependencies = [
 "serde",
]

[[package]]
name = "rustright-install"
version = "0.1.1"
dependencies = [
 "rustright-core",
 "rustright-protocol",
]

[[package]]
name = "rustright-process"
version = "0.1.1"
dependencies = [
 "libc",
 "rustright-core",
 "windows-sys 0.59.0",
]

[[package]]
name = "rustright-protocol"
version = "0.1.1"
dependencies = ["serde", "rustright-core"]

[[package]]
name = "rustright-service"
version = "0.1.1"
dependencies = [
 "libc",
 "rustright-core",
 "rustright-process",
 "rustright-protocol",
 "windows-sys 0.59.0 (registry+https://github.com/rust-lang/crates.io-index)",
]

[[package]]
name = "serde"
version = "1.0.0"
source = "registry+https://github.com/rust-lang/crates.io-index"
"#;

    fn names(list: &[&str]) -> BTreeSet<String> {
        list.iter().map(|name| (*name).to_owned()).collect()
    }

    #[test]
    fn the_closure_is_the_workspace_crates_a_program_is_built_from_and_no_other() {
        assert_eq!(workspace_closure(LOCK, "rustright-service"), Some(names(&["rustright-core", "rustright-process", "rustright-protocol", "rustright-service"])));
        assert_eq!(workspace_closure(LOCK, "rustright-core"), Some(names(&["rustright-core"])));
        // The installer is not something the watchdog is built from: a change to it does not touch the watchdog.
        assert!(!workspace_closure(LOCK, "rustright-service").unwrap().contains("rustright-install"));
        // A registry crate, and a name the lock does not hold, are not workspace packages.
        assert_eq!(workspace_closure(LOCK, "serde"), None);
        assert_eq!(workspace_closure(LOCK, "absent"), None);
    }

    #[test]
    fn dep_info_lists_what_the_compiler_read() {
        let text = "/out/deps/rustright_broker-0123456789abcdef.d: crates/rustright-broker/src/main.rs crates/rustright-broker/src/job_service/../../../../docs/contracts/lease\\ status.json\n\ncrates/rustright-broker/src/main.rs:\ncrates/rustright-broker/src/job_service/../../../../docs/contracts/lease\\ status.json:\n";
        let read = dep_info(text);
        assert_eq!(read.sources, vec!["crates/rustright-broker/src/main.rs", "crates/rustright-broker/src/job_service/../../../../docs/contracts/lease status.json"]);
        assert!(!read.reads_environment);
        assert!(dep_info("a.rs:\n# env-dep:FLAVOUR=x\n").reads_environment);
        assert!(!dep_info("a.rs:\n# env-dep:CARGO_PKG_VERSION=0.1.1\n").reads_environment);
        // What clippy-driver records of itself is not something the program read.
        assert!(!dep_info("a.rs:\n# env-dep:CLIPPY_ARGS=--no-deps\n# env-dep:CLIPPY_CONF_DIR\n").reads_environment);
        // A file outside the crate that the source includes is an input like any other, under the name git gives it.
        assert_eq!(repository_path("crates/rustright-broker/src/job_service/../../../../docs/contracts/lease status.json").as_deref(), Some("docs/contracts/lease status.json"));
        assert_eq!(repository_path("./crates/a/src/lib.rs").as_deref(), Some("crates/a/src/lib.rs"));
        assert_eq!(repository_path("/abs/registry/src/lib.rs"), None);
        assert_eq!(repository_path("crates/../../outside.rs"), None);
    }

    #[test]
    fn a_dep_info_file_is_matched_to_its_crate_by_its_whole_name() {
        assert!(is_dep_info_of("rustright_service-02c5cefd435a8160.d", "rustright-service"));
        assert!(is_dep_info_of("rustright_watchdog-165f4319c544cf89.d", "rustright-watchdog"));
        assert!(!is_dep_info_of("rustright_service_extra-02c5cefd435a8160.d", "rustright-service"));
        assert!(!is_dep_info_of("rustright_service-02c5cefd435a8160.rlib", "rustright-service"));
        assert!(!is_dep_info_of("rustright_service-02c5.d", "rustright-service"));
    }

    #[test]
    fn a_change_blocks_only_when_it_is_a_build_file_or_something_the_compiler_read() {
        let inputs = names(&["crates/rustright-service/src/bin/rustright-watchdog.rs", "crates/rustright-process/src/tree.rs", "docs/contracts/receipt-vectors.v1.json"]);
        let changed = |list: &[&str]| list.iter().map(|path| (*path).to_owned()).collect::<Vec<String>>();
        // Documentation, another program's sources, a tool: none of them is in the watchdog.
        assert_eq!(blocking_change(&changed(&["docs/audits/loop/06-code-audit.md", "crates/rustright-install/src/gate_output.rs", "tools/install/README.md"]), &inputs), None);
        assert_eq!(blocking_change(&changed(&["docs/a.md", "crates/rustright-process/src/tree.rs"]), &inputs), Some("crates/rustright-process/src/tree.rs"));
        assert_eq!(blocking_change(&changed(&["docs/contracts/receipt-vectors.v1.json"]), &inputs), Some("docs/contracts/receipt-vectors.v1.json"));
        for build_file in ["Cargo.lock", "Cargo.toml", "crates/rustright-install/Cargo.toml", "crates/x/build.rs", "rust-toolchain.toml", ".cargo/config.toml"] {
            assert_eq!(blocking_change(&changed(&[build_file]), &inputs), Some(build_file), "{build_file}");
        }
        assert_eq!(package_name("[package]\nname = \"rustright-service\"\nversion = \"0.1.1\"\n\n[[bin]]\nname = \"other\"\n").as_deref(), Some("rustright-service"));
        assert_eq!(package_name("[workspace]\nmembers = []\n"), None);
    }
}
