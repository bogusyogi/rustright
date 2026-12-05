//! Android builds through `rustright cargo ndk ...` (Orthic-Labs/rustright#8, first consumer HeardRight Android).
//!
//! `cargo ndk -t arm64-v8a -t x86_64 --platform 28 -o <jniLibs> build -p example-android` is one broker job: the
//! cargo-ndk executable is a digest-registered external command, and the Cargo it drives runs inside that job.
//! This module holds what the policy decides about it: the two Android targets, the argv shape, where `-o` may
//! write, and the environment cargo-ndk reads and sets. Build profiles are not decided here: `build_rules`
//! reads the whole argv, so `--release` and shipping `--profile`s after the Cargo subcommand are refused as for
//! any other build.

use std::path::{Path, PathBuf};

use crate::command_policy::command_index;
use crate::error::{PolicyError, PolicyResult, RK_COMMAND_DENIED};
use crate::paths::{is_absolute, join, normalize, path_escapes_root};
use crate::request::is_redirect_argument;

pub const RK_NDK_OUTPUT_DENIED: &str = "RK_NDK_OUTPUT_DENIED";

/// The Rust targets Android builds may use, with `cargo ndk -t` ABI names `arm64-v8a` and `x86_64`.
pub const ANDROID_TRIPLES: [&str; 2] = ["aarch64-linux-android", "x86_64-linux-android"];
const ABIS: [(&str, &str); 2] = [("arm64-v8a", "aarch64-linux-android"), ("x86_64", "x86_64-linux-android")];

/// Cargo subcommands cargo-ndk may run. `test` and `run` execute on a device, and `bench` and `install` build
/// release-like profiles.
pub const NDK_CARGO_SUBCOMMANDS: [&str; 4] = ["build", "check", "clippy", "rustc"];

/// The variables that name the NDK root.
pub const NDK_ROOT_KEYS: [&str; 2] = ["ANDROID_NDK_HOME", "NDK_HOME"];

pub fn is_android_triple(triple: &str) -> bool {
    ANDROID_TRIPLES.contains(&triple)
}

/// The Rust target of a cargo-ndk ABI name.
pub fn abi_triple(abi: &str) -> Option<&'static str> {
    ABIS.iter().find(|(name, _)| *name == abi).map(|(_, triple)| *triple)
}

/// Whether `key` (any case) names the NDK root.
pub fn is_ndk_root_key(key: &str) -> bool {
    NDK_ROOT_KEYS.iter().any(|name| name.eq_ignore_ascii_case(key))
}

fn denied(reason: impl std::fmt::Display) -> PolicyError {
    PolicyError::coded(RK_COMMAND_DENIED, format!("denied managed command: cargo ndk ({reason})"))
}

/// A parsed `cargo ndk` command line.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct NdkInvocation {
    /// `-t` ABI names, in order.
    pub abis: Vec<String>,
    /// The Rust targets of `abis`.
    pub triples: Vec<&'static str>,
    pub platform: Option<String>,
    /// `-o`: where cargo-ndk copies the shared libraries.
    pub output_dir: Option<String>,
    /// The Cargo subcommand cargo-ndk runs for each target.
    pub cargo_subcommand: String,
}

/// Parses the arguments of a `cargo ndk` invocation: `ndk`, cargo-ndk's own options, the Cargo subcommand and
/// its arguments. Unknown cargo-ndk options, ABIs other than `arm64-v8a` and `x86_64`, a Cargo subcommand
/// outside [`NDK_CARGO_SUBCOMMANDS`], and `--target` or a Cargo redirect among the Cargo arguments are refused.
pub fn parse_ndk_argv(argv: &[String]) -> PolicyResult<NdkInvocation> {
    let start = command_index(argv).filter(|&index| argv[index] == "ndk").ok_or_else(|| denied("not a cargo ndk invocation"))?;
    let mut abis: Vec<String> = Vec::new();
    let mut triples: Vec<&'static str> = Vec::new();
    let mut platform = None;
    let mut output_dir: Option<String> = None;
    let mut index = start + 1;
    while index < argv.len() {
        let argument = argv[index].as_str();
        if !argument.starts_with('-') {
            break;
        }
        if argument == "--" {
            return Err(denied("a Cargo subcommand must come before `--`"));
        }
        let (name, inline) = match argument.split_once('=') {
            Some((name, value)) if name.starts_with("--") => (name, Some(value)),
            _ => (argument, None),
        };
        match name {
            "--no-strip" | "--link-builtins" | "--link-libcxx-shared" | "--bindgen" if inline.is_none() => {}
            "-t" | "--target" | "-p" | "--platform" | "-o" | "--output-dir" | "--manifest-path" => {
                let value = match inline {
                    Some(value) => value,
                    None => {
                        index += 1;
                        argv.get(index).map(String::as_str).filter(|value| !value.starts_with('-')).ok_or_else(|| denied(format!("{name} needs a value")))?
                    }
                };
                if value.is_empty() {
                    return Err(denied(format!("{name} needs a value")));
                }
                match name {
                    "-t" | "--target" => {
                        let triple = abi_triple(value).ok_or_else(|| denied(format!("ABI {value} is not allowed: only arm64-v8a and x86_64")))?;
                        if !abis.iter().any(|known| known == value) {
                            abis.push(value.to_owned());
                            triples.push(triple);
                        }
                    }
                    "-p" | "--platform" => {
                        if value.len() > 3 || !value.bytes().all(|b| b.is_ascii_digit()) {
                            return Err(denied(format!("--platform must be an Android API level, not {value}")));
                        }
                        platform = Some(value.to_owned());
                    }
                    "-o" | "--output-dir" => {
                        if output_dir.is_some() {
                            return Err(denied("the output directory is given once"));
                        }
                        output_dir = Some(value.to_owned());
                    }
                    _ => {}
                }
            }
            _ => return Err(denied(format!("unsupported cargo-ndk option {argument}"))),
        }
        index += 1;
    }
    let Some(subcommand) = argv.get(index) else {
        return Err(denied(format!("name a Cargo subcommand ({})", NDK_CARGO_SUBCOMMANDS.join(", "))));
    };
    if !NDK_CARGO_SUBCOMMANDS.contains(&subcommand.as_str()) {
        return Err(denied(format!("cargo ndk {subcommand} is not allowed: only {}", NDK_CARGO_SUBCOMMANDS.join(", "))));
    }
    if abis.is_empty() {
        return Err(denied("name the ABIs to build with -t (arm64-v8a, x86_64)"));
    }
    for argument in argv[index + 1..].iter().map(String::as_str).take_while(|argument| *argument != "--") {
        if argument == "--target" || argument.starts_with("--target=") {
            return Err(denied("cargo ndk selects its targets with -t, not --target"));
        }
        if is_redirect_argument(argument) {
            return Err(denied(format!("{argument} would redirect the managed build")));
        }
    }
    Ok(NdkInvocation { abis, triples, platform, output_dir, cargo_subcommand: subcommand.clone() })
}

fn contained(root: &str, candidate: &str) -> bool {
    if cfg!(windows) {
        !path_escapes_root(&root.to_ascii_lowercase(), &candidate.to_ascii_lowercase())
    } else {
        !path_escapes_root(root, candidate)
    }
}

fn same_path(a: &str, b: &str) -> bool {
    let (mut left, mut right) = (Path::new(a).components(), Path::new(b).components());
    loop {
        match (left.next(), right.next()) {
            (None, None) => return true,
            (Some(x), Some(y)) => {
                let (x, y) = (x.as_os_str().to_string_lossy(), y.as_os_str().to_string_lossy());
                let same = if cfg!(windows) { x.eq_ignore_ascii_case(&y) } else { x == y };
                if !same {
                    return false;
                }
            }
            _ => return false,
        }
    }
}

/// The most entries of an ABI directory the check reads: cargo-ndk puts a few libraries there.
const MAX_ABI_ENTRIES: usize = 4096;

/// Why `leaf` (`<output>/<abi>`, where cargo-ndk copies the libraries of one ABI) cannot be written: an existing one must be a real directory inside
/// `real_root`, and no entry in it may be a link (the copy would follow it and write where it points).
fn abi_directory_problem(leaf: &Path, real_root: &Path) -> Option<String> {
    let meta = match std::fs::symlink_metadata(leaf) {
        Ok(meta) => meta,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return None,
        Err(e) => return Some(format!("{} cannot be read: {e}", leaf.display())),
    };
    if meta.file_type().is_symlink() {
        return Some(format!("{} is a link", leaf.display()));
    }
    if !meta.is_dir() {
        return Some(format!("{} is not a directory", leaf.display()));
    }
    match std::fs::canonicalize(leaf) {
        Ok(real) if contained(&real_root.to_string_lossy(), &real.to_string_lossy()) => {}
        _ => return Some(format!("{} resolves outside the workspace", leaf.display())),
    }
    let Ok(entries) = std::fs::read_dir(leaf) else { return Some(format!("{} cannot be listed", leaf.display())) };
    for (seen, entry) in entries.enumerate() {
        let linked = match entry {
            Ok(entry) => entry.file_type().map_or(true, |kind| kind.is_symlink()),
            Err(_) => true,
        };
        if linked || seen >= MAX_ABI_ENTRIES {
            return Some(format!("{} holds a link or too many entries", leaf.display()));
        }
    }
    None
}

/// `-o` must stay strictly inside `root` (the workspace): not the workspace itself, not inside `.git`, and not through a link. A relative path is taken
/// from `cwd`, the directory cargo-ndk runs in. The check is lexical, then repeated on the real path of every component that exists (a link on the way,
/// a dangling one included, that leaves the workspace is refused), and on the nested directories cargo-ndk writes below it, `<output>/<abi>` for both
/// allowed ABIs, and their entries (a link there would be followed by the copy). It fails closed: a workspace root that cannot be resolved refuses.
pub fn check_output_dir(output: &str, cwd: &str, root: &str) -> PolicyResult<()> {
    let refuse = |why: &str| PolicyError::coded(RK_NDK_OUTPUT_DENIED, format!("{RK_NDK_OUTPUT_DENIED}: cargo ndk -o {output} {why}; write the libraries under the workspace {root}"));
    if output.is_empty() || output.contains('\0') {
        return Err(refuse("is not a path"));
    }
    let resolved = if is_absolute(output) { normalize(output) } else { join(&[cwd, output]) };
    let root = normalize(root);
    if !contained(&root, &resolved) {
        return Err(refuse("is outside the workspace"));
    }
    if same_path(&root, &resolved) {
        return Err(refuse("is the workspace itself, not a directory in it"));
    }
    let depth = Path::new(&root).components().count();
    if Path::new(&resolved).components().skip(depth).any(|part| part.as_os_str().to_string_lossy().eq_ignore_ascii_case(".git")) {
        return Err(refuse("is inside .git"));
    }
    let real_root = rustright_core::canonicalize(&root).map_err(|_| refuse("cannot be judged: the workspace root cannot be resolved"))?;
    let mut prefix = PathBuf::from(&root);
    for part in Path::new(&resolved).components().skip(depth) {
        prefix.push(part);
        match std::fs::symlink_metadata(&prefix) {
            Ok(_) => match rustright_core::canonicalize(&prefix) {
                Ok(real) if contained(&real_root.to_string_lossy(), &real.to_string_lossy()) => {}
                Ok(_) => return Err(refuse("resolves outside the workspace")),
                Err(_) => return Err(refuse("goes through a link that does not resolve")),
            },
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => break,
            Err(_) => return Err(refuse("cannot be read")),
        }
    }
    for (abi, _) in ABIS {
        if let Some(why) = abi_directory_problem(&Path::new(&resolved).join(abi), Path::new(&real_root)) {
            return Err(refuse(&why));
        }
    }
    Ok(())
}

/// An NDK root is an absolute path with no `..` segment and no NUL. Returns it normalised.
pub fn validate_ndk_root(value: &str) -> PolicyResult<String> {
    if value.is_empty() || value.contains('\0') || !is_absolute(value) || value.split(['/', '\\']).any(|segment| segment == "..") {
        return Err(PolicyError::plain("the NDK root must be an absolute path without `..`"));
    }
    Ok(normalize(value))
}

/// The NDK root a set of variables names (`ANDROID_NDK_HOME`, `NDK_HOME`): `None` when neither is present, an
/// error when one is not a valid root or the two name different roots.
pub fn ndk_root_from(pairs: &[(String, String)]) -> PolicyResult<Option<String>> {
    let mut root: Option<String> = None;
    for (key, value) in pairs.iter().filter(|(key, _)| is_ndk_root_key(key)) {
        let checked = validate_ndk_root(value).map_err(|e| PolicyError::plain(format!("request environment {} is invalid: {}", key.to_ascii_uppercase(), e.message)))?;
        match &root {
            Some(known) if !same_text(known, &checked) => return Err(PolicyError::plain("request environment ANDROID_NDK_HOME and NDK_HOME name different roots")),
            Some(_) => {}
            None => root = Some(checked),
        }
    }
    Ok(root)
}

fn same_text(a: &str, b: &str) -> bool {
    if cfg!(windows) {
        a.eq_ignore_ascii_case(b)
    } else {
        a == b
    }
}

/// What cargo-ndk sets for an Android target.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum AndroidKey {
    /// `CARGO_TARGET_<TRIPLE>_LINKER`
    Linker,
    /// `CC_<triple>`
    Cc,
    /// `AR_<triple>`
    Ar,
    /// `RUSTFLAGS`
    Rustflags,
    /// `CARGO_ENCODED_RUSTFLAGS` (newer cargo-ndk; arguments separated by U+001F)
    EncodedRustflags,
}

/// Which cargo-ndk variable `key` is, for the two Android triples. The triple in `CC_` and `AR_` may use `-` or
/// `_`; the name is matched in any case.
pub fn android_environment_key(key: &str) -> Option<AndroidKey> {
    let upper = key.to_ascii_uppercase();
    match upper.as_str() {
        "RUSTFLAGS" => return Some(AndroidKey::Rustflags),
        "CARGO_ENCODED_RUSTFLAGS" => return Some(AndroidKey::EncodedRustflags),
        _ => {}
    }
    let underscored = |triple: &str| triple.to_ascii_uppercase().replace('-', "_");
    if let Some(middle) = upper.strip_prefix("CARGO_TARGET_").and_then(|rest| rest.strip_suffix("_LINKER")) {
        return ANDROID_TRIPLES.iter().any(|triple| underscored(triple) == middle).then_some(AndroidKey::Linker);
    }
    for (prefix, kind) in [("CC_", AndroidKey::Cc), ("AR_", AndroidKey::Ar)] {
        if let Some(rest) = upper.strip_prefix(prefix) {
            let rest = rest.replace('-', "_");
            if ANDROID_TRIPLES.iter().any(|triple| underscored(triple) == rest) {
                return Some(kind);
            }
        }
    }
    None
}

/// Judges one request-environment entry against the NDK root the same request names. `None`: it is not a
/// cargo-ndk Android entry, or no NDK root is named, so the ordinary environment rules apply. `Some(Ok)`: it is
/// one, and valid. `Some(Err)`: it is one and breaks the rule.
pub fn android_entry(key: &str, value: &str, ndk_root: Option<&str>) -> Option<Result<AndroidKey, String>> {
    let root = ndk_root?;
    let kind = android_environment_key(key)?;
    let checked = match kind {
        AndroidKey::Linker | AndroidKey::Cc | AndroidKey::Ar => under_root(value, root),
        AndroidKey::Rustflags => flags_under_root(value.split_whitespace(), root),
        AndroidKey::EncodedRustflags => flags_under_root(value.split('\u{1f}').filter(|flag| !flag.is_empty()), root),
    };
    Some(checked.map(|()| kind))
}

/// An absolute path below `root`, not `root` itself, with no `..` segment.
fn under_root(value: &str, root: &str) -> Result<(), String> {
    if value.is_empty() || value.contains('\0') || !is_absolute(value) || value.split(['/', '\\']).any(|segment| segment == "..") {
        return Err("a tool path must be absolute without `..`".into());
    }
    let normalized = normalize(value);
    if same_text(&normalized, root) || !contained(root, &normalized) {
        return Err(format!("{value} is not under the NDK root {root}"));
    }
    Ok(())
}

/// cargo-ndk's `RUSTFLAGS` carry linker arguments only: `-C link-arg(s)=...` and `-L [kind=]<dir>`, with every
/// path under the NDK root.
fn flags_under_root<'a>(flags: impl Iterator<Item = &'a str>, root: &str) -> Result<(), String> {
    let flags: Vec<&str> = flags.collect();
    let mut index = 0;
    while index < flags.len() {
        let flag = flags[index];
        index += 1;
        let link_arg = if flag == "-C" {
            let next = flags.get(index).copied().unwrap_or("");
            index += 1;
            next.strip_prefix("link-arg=").or_else(|| next.strip_prefix("link-args="))
        } else {
            flag.strip_prefix("-Clink-arg=").or_else(|| flag.strip_prefix("-Clink-args="))
        };
        if let Some(argument) = link_arg {
            for part in argument.split_whitespace() {
                link_argument(part, root)?;
            }
            if argument.trim().is_empty() {
                return Err("an empty link argument".into());
            }
            continue;
        }
        let search = if flag == "-L" {
            let next = flags.get(index).copied().unwrap_or("");
            index += 1;
            Some(next)
        } else {
            flag.strip_prefix("-L")
        };
        if let Some(search) = search {
            let path = search.split_once('=').filter(|(kind, _)| ["native", "dependency", "crate", "framework", "all"].contains(kind)).map_or(search, |(_, path)| path);
            under_root(path, root)?;
            continue;
        }
        return Err(format!("{flag:?} is not a linker argument"));
    }
    Ok(())
}

fn link_argument(argument: &str, root: &str) -> Result<(), String> {
    let plain = |text: &str| !text.is_empty() && text.bytes().all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'=' | b',' | b'.' | b'+' | b'-' | b':'));
    if let Some(rest) = argument.strip_prefix("-Wl,") {
        return if plain(rest) { Ok(()) } else { Err(format!("{argument:?} is not a plain linker option")) };
    }
    if let Some(rest) = argument.strip_prefix("-L") {
        return under_root(rest, root);
    }
    if let Some(rest) = argument.strip_prefix("-l") {
        return if plain(rest) { Ok(()) } else { Err(format!("{argument:?} is not a library name")) };
    }
    if is_absolute(argument) {
        return under_root(argument, root);
    }
    Err(format!("{argument:?} is not a link argument the NDK needs"))
}
