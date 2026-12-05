//! Cross-target checks (Adrian, 2026-11-02: every gate run on every host checks every crate for Linux, macOS and Windows).
//!
//! The host builds and tests its own OS; for the other two the gate sends `cargo clippy --target <triple> ...` (or `cargo check`). Crates with C code
//! (ring, libsqlite3-sys, aws-lc-sys) compile it in their build scripts for the target, so the broker hands those jobs a cross C toolchain: the zig
//! wrappers RightKit `scripts/ci/provision-zig.mjs` writes, named by the broker's own config (`defaults.crossCcDir`), never by the request. A cross
//! target only checks: it never builds, tests or runs, because nothing it would produce can run on this host.

use std::path::Path;

/// The three OS targets of the gate's cross checks.
pub const CROSS_TARGETS: [&str; 3] = ["x86_64-unknown-linux-gnu", "aarch64-apple-darwin", "x86_64-pc-windows-gnu"];

/// The Cargo subcommands a cross target may run.
pub const CROSS_SUBCOMMANDS: [&str; 2] = ["check", "clippy"];

/// The wrapper tools, by the `cc` crate's variable prefix and the file stem `provision-zig.mjs` uses.
const TOOLS: [(&str, &str); 3] = [("CC", "cc"), ("CXX", "cxx"), ("AR", "ar")];

/// Whether `triple` is one of [`CROSS_TARGETS`] and not the host's own target `native` (a host checks its own OS natively).
pub fn is_cross_target(triple: &str, native: Option<&str>) -> bool {
    CROSS_TARGETS.contains(&triple) && native != Some(triple)
}

/// The [`CROSS_TARGETS`] triple of this host's own OS: the gate builds and tests that OS natively, so it never sends it as a cross check.
pub fn host_os_target() -> &'static str {
    if cfg!(windows) {
        "x86_64-pc-windows-gnu"
    } else if cfg!(target_os = "macos") {
        "aarch64-apple-darwin"
    } else {
        "x86_64-unknown-linux-gnu"
    }
}

/// The cross targets the gate checks on this host: the two of [`CROSS_TARGETS`] for the other OSes. The capability needs exactly these.
pub fn required_cross_targets(native: Option<&str>) -> Vec<&'static str> {
    CROSS_TARGETS.iter().copied().filter(|triple| is_cross_target(triple, native) && *triple != host_os_target()).collect()
}

/// The Rust targets a `cargo`, `rustc` or `rustdoc` argv names with `--target`, each once in the order first named (before `--`).
/// Several distinct targets are accepted for `cargo check` and `cargo clippy` only: one cargo process type-checks every named target, so
/// the gate sends one command per stage instead of one per triple (Adrian, 2026-11-06; GATE-CONTRACT NN42;
/// `docs/contracts/cargo-targets.fixtures.json`). Any other command names at most one, and an empty value is refused, both with
/// `RK_TARGET_INVALID`. `cargo tree --target` filters a graph and compiles nothing, so it names no target here (rustright#138).
pub fn requested_targets(shim: &str, argv: &[String]) -> crate::error::PolicyResult<Vec<String>> {
    if !matches!(shim, "cargo" | "rustc" | "rustdoc") {
        return Ok(Vec::new());
    }
    let subcommand = if shim == "cargo" { crate::build_rules::cargo_subcommand(argv) } else { None };
    if subcommand == Some("tree") {
        return Ok(Vec::new());
    }
    let mut targets: Vec<String> = Vec::new();
    let mut index = 0;
    while index < argv.len() && argv[index] != "--" {
        let value = &argv[index];
        let found = if value == "--target" {
            index += 1;
            argv.get(index).cloned().or_else(|| Some(String::new()))
        } else {
            value.strip_prefix("--target=").map(str::to_owned)
        };
        if let Some(found) = found {
            if found.is_empty() {
                return Err(crate::error::PolicyError::coded("RK_TARGET_INVALID", "--target names an empty Cargo target"));
            }
            if !targets.contains(&found) {
                targets.push(found);
            }
        }
        index += 1;
    }
    if targets.len() > 1 && !matches!(subcommand, Some("check" | "clippy")) {
        return Err(crate::error::PolicyError::coded(
            "RK_TARGET_INVALID",
            format!(
                "several Cargo targets ({}) in one invocation are accepted for cargo check and cargo clippy only; this is {shim} {}",
                targets.join(", "),
                subcommand.unwrap_or("without a subcommand")
            ),
        ));
    }
    Ok(targets)
}

/// The refusal for a cross-target request that is not a check, or `None` when it may run.
pub fn cross_subcommand_problem(subcommand: Option<&str>) -> Option<String> {
    match subcommand {
        Some(command) if CROSS_SUBCOMMANDS.contains(&command) => None,
        other => Some(format!("a cross target only checks (cargo {}), not cargo {}", CROSS_SUBCOMMANDS.join(" or cargo "), other.unwrap_or("without a subcommand"))),
    }
}

fn wrapper(dir: &str, stem: &str, triple: &str, windows_host: bool) -> String {
    let name = if windows_host { format!("{stem}-{triple}.cmd") } else { format!("{stem}-{triple}") };
    Path::new(dir).join(name).to_string_lossy().into_owned()
}

/// What the broker sets for a cross-target job: `CC_<triple>`, `CXX_<triple>` and `AR_<triple>` with the triple lower-case and `-` as `_`, as the `cc`
/// crate reads them, each naming its wrapper in `dir`.
///
/// It also names the type-check-only stand-ins RightKit provisions beside the wrappers (GATE-CONTRACT GC-A14, Adrian 2026-11-05;
/// rustright#230): `PKG_CONFIG_<triple>` and `PKG_CONFIG_ALLOW_CROSS_<triple>=1` when `pkg-config-cross` exists, and `RC_<triple>` for a
/// `*-windows-gnu` triple when `windres-cross` exists. A stand-in that is absent is not named, so a host without one behaves as before.
pub fn cross_cc_environment(triple: &str, dir: &str, windows_host: bool) -> Vec<(String, String)> {
    let key_triple = triple.replace('-', "_");
    let mut pairs: Vec<(String, String)> = TOOLS.iter().map(|(prefix, stem)| (format!("{prefix}_{key_triple}"), wrapper(dir, stem, triple, windows_host))).collect();
    if let Some(pkg_config) = stand_in(dir, "pkg-config-cross", windows_host) {
        pairs.push((format!("PKG_CONFIG_{key_triple}"), pkg_config));
        pairs.push((format!("PKG_CONFIG_ALLOW_CROSS_{key_triple}"), "1".to_owned()));
    }
    if triple.ends_with("-windows-gnu") {
        if let Some(windres) = stand_in(dir, "windres-cross", windows_host) {
            pairs.push((format!("RC_{key_triple}"), windres));
        }
    }
    pairs
}

/// The Tauri configuration patch the broker sets on a cross-target check (GB-112): no bundled helper programs. tauri-build checks that every
/// `bundle.externalBin` helper exists for the target triple, while the gate stages helpers for the host only; a cross row only type-checks,
/// never links or bundles, so it needs none. `TAURI_CONFIG` is tauri-build's own merge-patch override (its build script declares
/// `rerun-if-env-changed=TAURI_CONFIG`); a crate that is not a Tauri app never reads it.
pub const TAURI_CROSS_CONFIG: &str = r#"{"bundle":{"externalBin":[]}}"#;

/// `TAURI_CONFIG` for a cargo job, or `None`: set only on `cargo check` or `cargo clippy` whose every named target is a cross target. A job that
/// also names the host's target, names none, or builds, tests or documents gets nothing, so a host build always bundles its helpers and a host
/// check's build-script fingerprint is never changed by it.
pub fn tauri_cross_config(subcommand: Option<&str>, triples: &[String], native: Option<&str>) -> Option<(String, String)> {
    let all_cross = !triples.is_empty() && triples.iter().all(|triple| is_cross_target(triple, native));
    (matches!(subcommand, Some("check" | "clippy")) && all_cross).then(|| ("TAURI_CONFIG".to_owned(), TAURI_CROSS_CONFIG.to_owned()))
}

/// The stand-in `stem` in `dir` when it is a regular file (`<stem>.cmd` first on a Windows host), else `None`.
fn stand_in(dir: &str, stem: &str, windows_host: bool) -> Option<String> {
    let names: &[String] = &if windows_host { vec![format!("{stem}.cmd"), stem.to_owned()] } else { vec![stem.to_owned()] };
    names.iter().map(|name| Path::new(dir).join(name)).find(|path| std::fs::symlink_metadata(path).is_ok_and(|meta| meta.is_file())).map(|path| path.to_string_lossy().into_owned())
}

/// Why the cross toolchain in `dir` is not complete, or `None` when every wrapper of every [`required_cross_targets`] triple is a regular file (a link
/// is refused: the broker names what it runs). The broker advertises the capability only when this is `None`.
pub fn cross_toolchain_problem(dir: &str, native: Option<&str>, windows_host: bool) -> Option<String> {
    for triple in required_cross_targets(native) {
        for (_, stem) in TOOLS {
            let path = wrapper(dir, stem, triple, windows_host);
            match std::fs::symlink_metadata(&path) {
                Ok(meta) if meta.is_file() => {}
                Ok(_) => return Some(format!("{path} is not a regular file")),
                Err(error) => return Some(format!("{path}: {error}")),
            }
        }
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn tauri_helpers_are_switched_off_only_for_a_check_whose_every_target_is_cross() {
        let mac = Some("aarch64-apple-darwin");
        let triples = |list: &[&str]| list.iter().map(|triple| (*triple).to_owned()).collect::<Vec<String>>();
        let cross = triples(&["x86_64-unknown-linux-gnu", "x86_64-pc-windows-gnu"]);
        let expected = Some(("TAURI_CONFIG".to_owned(), TAURI_CROSS_CONFIG.to_owned()));
        assert_eq!(tauri_cross_config(Some("check"), &cross, mac), expected);
        assert_eq!(tauri_cross_config(Some("clippy"), &cross[..1], mac), expected);
        // The host's own target, alone or beside a cross one, keeps its helpers and its fingerprint.
        assert_eq!(tauri_cross_config(Some("clippy"), &triples(&["aarch64-apple-darwin"]), mac), None);
        assert_eq!(tauri_cross_config(Some("clippy"), &triples(&["aarch64-apple-darwin", "x86_64-unknown-linux-gnu"]), mac), None);
        assert_eq!(tauri_cross_config(Some("clippy"), &[], mac), None);
        // Anything that builds, tests or documents gets nothing, cross or not.
        for command in ["build", "test", "doc", "run", "rustc"] {
            assert_eq!(tauri_cross_config(Some(command), &cross, mac), None, "{command}");
        }
        assert_eq!(tauri_cross_config(None, &cross, mac), None);
        assert_eq!(serde_json::from_str::<serde_json::Value>(TAURI_CROSS_CONFIG).unwrap(), serde_json::json!({"bundle": {"externalBin": []}}));
    }

    #[test]
    fn stand_ins_are_named_only_when_present() {
        let dir = std::env::temp_dir().join(format!("rr-cross-stand-in-{}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        let text = dir.to_string_lossy().into_owned();
        let keys = |triple: &str| cross_cc_environment(triple, &text, false).into_iter().map(|(key, _)| key).collect::<Vec<_>>();
        assert_eq!(keys("x86_64-pc-windows-gnu"), ["CC_x86_64_pc_windows_gnu", "CXX_x86_64_pc_windows_gnu", "AR_x86_64_pc_windows_gnu"]);
        std::fs::write(dir.join("pkg-config-cross"), "").unwrap();
        std::fs::write(dir.join("windres-cross"), "").unwrap();
        let windows = cross_cc_environment("x86_64-pc-windows-gnu", &text, false);
        assert!(windows.contains(&("PKG_CONFIG_ALLOW_CROSS_x86_64_pc_windows_gnu".to_owned(), "1".to_owned())));
        assert!(windows.iter().any(|(key, value)| key == "RC_x86_64_pc_windows_gnu" && value.ends_with("windres-cross")));
        assert!(windows.iter().any(|(key, value)| key == "PKG_CONFIG_x86_64_pc_windows_gnu" && value.ends_with("pkg-config-cross")));
        assert!(!keys("x86_64-unknown-linux-gnu").iter().any(|key| key.starts_with("RC_")), "windres is for windows-gnu only");
        std::fs::remove_dir_all(&dir).unwrap();
    }
}
