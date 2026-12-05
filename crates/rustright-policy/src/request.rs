//! Build-request normalisation and managed-agent redirect rejection

use std::collections::BTreeMap;

use serde_json::{Map, Value};

use crate::error::{PolicyError, PolicyResult, RK_REDIRECT_REFUSED};
use crate::paths::{basename, is_absolute, normalize, path_escapes_root};

/// Registered frontends.
pub const FRONTENDS: [&str; 8] = ["cargo", "swiftpm", "node-pnpm", "node-gyp", "cmake", "make", "raw-compiler", "adapter"];

/// Local definition of the request profile. The protocol
/// crate owns the wire type; this copy keeps policy self-contained.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum Profile {
    ManagedAgent,
    StrictSystem,
}

impl Profile {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::ManagedAgent => "MANAGED_AGENT",
            Self::StrictSystem => "STRICT_SYSTEM",
        }
    }
}

/// Executables that name managed toolchain entry points.
pub const MANAGED_TOOL_NAMES: [&str; 14] = ["cargo", "rustup", "rustc", "rustdoc", "swift", "cmake", "make", "cc", "clang", "gcc", "node", "node-gyp", "pnpm", "npm"];

/// Caller-supplied build request before normalisation.
#[derive(Debug, Clone, Default, PartialEq)]
pub struct BuildRequestInput {
    pub frontend: String,
    pub argv: Vec<String>,
    pub workspace: String,
    pub environment: Vec<(String, String)>,
    pub profile: Option<Profile>,
    /// Must be a JSON object when present.
    pub configuration: Option<Value>,
    pub managed_tool_root: Option<String>,
}

/// Normalised request. `configuration` is populated only for `ManagedAgent`.
#[derive(Debug, Clone, PartialEq)]
pub struct BuildRequest {
    pub frontend: String,
    pub argv: Vec<String>,
    pub workspace: String,
    pub environment: BTreeMap<String, String>,
    pub profile: Option<Profile>,
    pub configuration: Option<Value>,
    pub managed_tool_root: Option<String>,
}

pub fn normalize_build_request(input: BuildRequestInput) -> PolicyResult<BuildRequest> {
    if !FRONTENDS.contains(&input.frontend.as_str()) {
        return Err(PolicyError::plain("registered frontend is required"));
    }
    if input.argv.iter().any(|value| value.is_empty()) {
        return Err(PolicyError::plain("argv must contain non-empty strings"));
    }
    if !is_absolute(&input.workspace) {
        return Err(PolicyError::plain("workspace must be absolute"));
    }
    if input.profile == Some(Profile::ManagedAgent) {
        reject_managed_agent_redirects(&input)?;
    }
    let managed = input.profile == Some(Profile::ManagedAgent);
    // GB-01: Cargo's standard aliases are expanded before anything judges or spawns the argv (the change is recorded by the
    // broker as `request-normalisation`), so classification, the carried and grant allowlists and the spawned command agree.
    let argv = if input.frontend == "cargo" { crate::cargo_argv::expand_cargo_aliases(&input.argv) } else { input.argv.clone() };
    let configuration = if managed { Some(input.configuration.clone().unwrap_or_else(|| Value::Object(Map::new()))) } else { None };
    let managed_tool_root = if managed { input.managed_tool_root.as_deref().filter(|s| !s.is_empty()).map(normalize) } else { None };
    Ok(BuildRequest {
        frontend: input.frontend,
        argv,
        workspace: normalize(&input.workspace),
        environment: input.environment.into_iter().collect(),
        profile: input.profile,
        configuration,
        managed_tool_root,
    })
}

/// Forces the managed-agent profile.
pub fn normalize_managed_agent_request(mut input: BuildRequestInput) -> PolicyResult<BuildRequest> {
    input.profile = Some(Profile::ManagedAgent);
    normalize_build_request(input)
}

fn reject_managed_agent_redirects(input: &BuildRequestInput) -> PolicyResult<()> {
    if let Some(root) = &input.managed_tool_root {
        if !is_absolute(root) {
            return Err(PolicyError::plain("managed tool root must be absolute"));
        }
    }
    let root = input.managed_tool_root.as_deref();
    // External Cargo subcommands with flags of their own (`cargo about generate --config about.toml`): only the
    // arguments before the subcommand are Cargo's, so only those can redirect Cargo.
    let own_flags_from =
        (input.frontend == "cargo").then(|| input.argv.iter().position(|arg| !arg.starts_with('-'))).flatten().filter(|&index| OWN_FLAG_SUBCOMMANDS.contains(&input.argv[index].as_str()));
    // The `cmake` frontend and the adapter frontend (which carries the native CMake adapter, whose argv names no tool) judge `--config` by the native grammar.
    let cmake_config = matches!(input.frontend.as_str(), "cmake" | "adapter") && crate::native_adapters::cmake_config_call_admitted(&input.argv);
    let tauri_config = tauri_inline_config_index(input)?;
    for (index, argument) in input.argv.iter().enumerate() {
        if argument == "--" {
            break;
        }
        let cargo_flag = own_flags_from.is_none_or(|from| index < from);
        // `--config` is Cargo's configuration override, CMake's build configuration or Tauri's inline bundle overlay. Only the native CMake
        // grammar or the narrow Tauri overlay check grants an exemption; every other listed flag stays a redirect, and Cargo is never exempt.
        let native_configuration = (cmake_config && (argument == "--config" || argument.starts_with("--config="))) || tauri_config == Some(index);
        let redirect = cargo_flag && ((is_redirect_argument(argument) && !native_configuration) || (input.frontend == "cargo" && is_cargo_redirect_at(&input.argv, index)));
        if redirect || argument.starts_with('+') || is_unmanaged_tool_path(argument, root) {
            return Err(PolicyError::coded(RK_REDIRECT_REFUSED, "managed agent request cannot redirect cache, build, toolchain, temp, or tool path"));
        }
    }
    // cargo-ndk's RUSTFLAGS are not a redirect when they are linker arguments under the NDK root the request names.
    let ndk_root = crate::ndk::ndk_root_from(&input.environment).ok().flatten();
    let android_ok = |key: &str, value: &str| matches!(crate::ndk::android_entry(key, value, ndk_root.as_deref()), Some(Ok(_)));
    // `RUSTDOCFLAGS=-D warnings` is the one value a `cargo doc` / `cargo rustdoc` request may carry (BROKER-CONTRACT); any other value or subcommand stays a redirect.
    let cargo_command = (input.frontend == "cargo").then(|| crate::command_policy::command_for_cargo(&input.argv)).flatten();
    let rustdoc_ok = |key: &str, value: &str| key.eq_ignore_ascii_case("RUSTDOCFLAGS") && crate::environment::is_rustdoc_deny_warnings(cargo_command, value);
    if input.environment.iter().any(|(key, value)| is_redirect_environment(&key.to_ascii_uppercase()) && !android_ok(key, value) && !rustdoc_ok(key, value)) {
        return Err(PolicyError::coded(RK_REDIRECT_REFUSED, "managed agent request cannot set redirecting environment"));
    }
    let empty = Value::Object(Map::new());
    let configuration = input.configuration.as_ref().unwrap_or(&empty);
    let Value::Object(table) = configuration else {
        return Err(PolicyError::plain("configuration must be an object"));
    };
    let mut keys = Vec::new();
    configuration_keys(table, "", &mut keys);
    if keys.iter().any(|key| is_redirect_config(key)) {
        return Err(PolicyError::plain("managed agent request cannot set redirecting configuration"));
    }
    Ok(())
}

/// Exempt only the inline bundle overlay used by RightKit's native Tauri build. The registered adapter still judges the whole argv;
/// neither a pnpm option's value nor a Cargo command containing `tauri` can acquire this exemption. Cargo's tail after `--` is unchanged.
fn tauri_inline_config_index(input: &BuildRequestInput) -> PolicyResult<Option<usize>> {
    if !matches!(input.frontend.as_str(), "adapter" | "node-pnpm")
        || input.argv.first().map(String::as_str) != Some("exec")
        || input.argv.get(1).map(String::as_str) != Some("tauri")
        || !matches!(input.argv.get(2).map(String::as_str), Some("build" | "bundle"))
    {
        return Ok(None);
    }
    let refused = || PolicyError::coded(RK_REDIRECT_REFUSED, "managed Tauri config must be one inline nonredirecting bundle overlay");
    let mut config = None;
    for (index, argument) in input.argv.iter().enumerate().skip(3).take_while(|(_, argument)| argument.as_str() != "--") {
        // Tauri's short config alias (including short clusters) must not bypass the long-option check.
        if argument.strip_prefix('-').is_some_and(|short| !short.starts_with('-') && short.contains('c')) {
            return Err(refused());
        }
        let value = if argument == "--config" {
            input.argv.get(index + 1).map(String::as_str)
        } else if let Some(value) = argument.strip_prefix("--config=") {
            Some(value)
        } else {
            continue;
        };
        if config.is_some() || !value.is_some_and(tauri_bundle_overlay_admitted) {
            return Err(refused());
        }
        config = Some(index);
    }
    Ok(config)
}

fn tauri_bundle_overlay_admitted(value: &str) -> bool {
    if !value.starts_with('{') {
        return false;
    }
    // Typed objects reject unknown fields, duplicate JSON keys and file paths. No build hooks, resources, external binaries,
    // signing commands or identity/path overrides are admitted. RightKit signs the resulting app after this ad-hoc Tauri bundle.
    #[derive(serde::Deserialize)]
    #[serde(deny_unknown_fields)]
    struct Overlay {
        bundle: Bundle,
    }
    #[derive(serde::Deserialize)]
    #[serde(deny_unknown_fields)]
    struct Bundle {
        #[serde(rename = "createUpdaterArtifacts")]
        _create_updater_artifacts: bool,
        #[serde(rename = "macOS", default)]
        mac_os: MacOs,
        #[serde(rename = "windows", default)]
        _windows: Windows,
    }
    #[derive(serde::Deserialize)]
    #[serde(deny_unknown_fields)]
    struct MacOs {
        #[serde(rename = "signingIdentity")]
        signing_identity: SigningIdentity,
    }
    #[derive(serde::Deserialize)]
    #[serde(untagged)]
    enum SigningIdentity {
        AdHoc(String),
        Disabled(()),
    }
    #[derive(Default, serde::Deserialize)]
    #[serde(deny_unknown_fields)]
    struct Windows {
        #[serde(rename = "nsis", default)]
        _nsis: Nsis,
        #[serde(rename = "signCommand", default)]
        _sign_command: (),
    }
    #[derive(Default, serde::Deserialize)]
    #[serde(deny_unknown_fields)]
    struct Nsis {
        #[serde(rename = "installMode")]
        _install_mode: InstallMode,
    }
    #[derive(Default, serde::Deserialize)]
    enum InstallMode {
        #[default]
        #[serde(rename = "currentUser")]
        CurrentUser,
        #[serde(rename = "perMachine")]
        PerMachine,
    }
    impl Default for MacOs {
        fn default() -> Self {
            Self { signing_identity: SigningIdentity::AdHoc("-".into()) }
        }
    }
    serde_json::from_str::<Overlay>(value).is_ok_and(|overlay| match overlay.bundle.mac_os.signing_identity {
        SigningIdentity::AdHoc(identity) => identity == "-",
        SigningIdentity::Disabled(()) => true,
    })
}

fn is_unmanaged_tool_path(argument: &str, managed_tool_root: Option<&str>) -> bool {
    let tool_name = basename(argument).to_ascii_lowercase();
    let tool_name = tool_name.strip_suffix(".exe").unwrap_or(&tool_name);
    if !is_absolute(argument) || !MANAGED_TOOL_NAMES.contains(&tool_name) {
        return false;
    }
    match managed_tool_root {
        None => true,
        Some(root) => path_escapes_root(root, argument),
    }
}

/// Dotted paths of every key, including the paths of nested tables.
fn configuration_keys(table: &Map<String, Value>, prefix: &str, out: &mut Vec<String>) {
    for (key, value) in table {
        let path = if prefix.is_empty() { key.clone() } else { format!("{prefix}.{key}") };
        out.push(path.clone());
        if let Value::Object(nested) = value {
            configuration_keys(nested, &path, out);
        }
    }
}

/// `--target-dir`, `--config`, ... and `-Zbuild-std` / `-Zconfig`.
/// External Cargo subcommands whose arguments are their own, not Cargo's (`cargo-about -c/--config` names its
/// about.toml). `nextest` is not here: its `--target-dir` is Cargo's.
const OWN_FLAG_SUBCOMMANDS: [&str; 5] = ["about", "outdated", "audit", "deny", "machete"];

/// `-Z` values that redirect or rebuild the toolchain: `build-std` and `config`, bare or with `=value`.
fn is_redirect_z_value(value: &str) -> bool {
    ["build-std", "config"].iter().any(|flag| value == *flag || value.strip_prefix(flag).is_some_and(|rest| rest.starts_with('=')))
}

/// Cargo spellings `is_redirect_argument` cannot see from one word (E2E L7-02): the `-Z` value as the next word
/// (`-Z build-std`), a short-flag cluster carrying `-Z` (`-vZbuild-std`, `-qZ config`), and the unstable output flags
/// `--artifact-dir`, `--out-dir` and `--lockfile-path`, which write outside the managed target. `index` is the position of
/// the word in `argv`; the caller has already stopped at `--`.
fn is_cargo_redirect_at(argv: &[String], index: usize) -> bool {
    let argument = argv[index].as_str();
    if ["--artifact-dir", "--out-dir", "--lockfile-path"].iter().any(|flag| argument == *flag || argument.strip_prefix(flag).is_some_and(|rest| rest.starts_with('='))) {
        return true;
    }
    let Some(cluster) = argument.strip_prefix('-').filter(|rest| !rest.starts_with('-')) else { return false };
    for (at, c) in cluster.char_indices() {
        match c {
            'Z' => {
                // clap reads `-Z=build-std` and `-vZ=config` as the value without the `=`.
                let attached = cluster[at + 1..].strip_prefix('=').unwrap_or(&cluster[at + 1..]);
                let attached_word = attached.len() != cluster.len() - at - 1 || !attached.is_empty();
                let value = if attached_word { Some(attached) } else { argv.get(index + 1).map(String::as_str) };
                return value.is_some_and(is_redirect_z_value);
            }
            // A short flag that takes a value ends the cluster: the rest of the word is that value.
            'j' | 'p' | 'F' | 'C' => return false,
            _ => {}
        }
    }
    false
}

pub fn is_redirect_argument(argument: &str) -> bool {
    const LONG: [&str; 6] = ["--target-dir", "--config", "--cache-dir", "--build-dir", "--toolchain", "--temp-dir"];
    const Z: [&str; 2] = ["-Zbuild-std", "-Zconfig"];
    LONG.iter().chain(Z.iter()).any(|flag| argument == *flag || argument.strip_prefix(flag).is_some_and(|rest| rest.starts_with('=')))
}

/// A dotted key whose last segment names a cache, build, target,
/// toolchain, temp, or home location (case-insensitive, `.`/`_`/`-` separators).
pub fn is_redirect_config(key: &str) -> bool {
    const SUFFIXES: [&str; 23] = [
        "target",
        "targetdir",
        "target_dir",
        "target-dir",
        "build",
        "builddir",
        "build_dir",
        "build-dir",
        "cache",
        "cachedir",
        "cache_dir",
        "cache-dir",
        "toolchain",
        "rustc",
        "rustdoc",
        "temp",
        "tempdir",
        "temp_dir",
        "temp-dir",
        "home",
        "cargo_target_dir",
        "cargo_build_build_dir",
        "cargo_install_root",
    ];
    let lower = key.to_ascii_lowercase();
    SUFFIXES.iter().any(|suffix| lower.ends_with(suffix) && (lower.len() == suffix.len() || matches!(lower.as_bytes()[lower.len() - suffix.len() - 1], b'.' | b'_' | b'-')))
}

/// Whether an environment key is a redirect. `key` must already be upper-cased.
pub fn is_redirect_environment(key: &str) -> bool {
    const EXACT: &[&str] = &[
        "CARGO_HOME",
        "CARGO_TARGET_DIR",
        "CARGO_BUILD_TARGET_DIR",
        "CARGO_BUILD_BUILD_DIR",
        "CARGO_BUILD_RUSTC",
        "CARGO_BUILD_RUSTDOC",
        "CARGO_BUILD_RUSTC_WRAPPER",
        "CARGO_BUILD_RUSTC_WORKSPACE_WRAPPER",
        "CARGO_BUILD_RUSTFLAGS",
        "CARGO_ENCODED_RUSTFLAGS",
        "CARGO_INSTALL_ROOT",
        "RUSTUP_HOME",
        "RUSTC",
        "RUSTDOC",
        "RUSTFLAGS",
        "RUSTDOCFLAGS",
        "RUSTC_WRAPPER",
        "RUSTC_WORKSPACE_WRAPPER",
        "TMPDIR",
        "TMP",
        "TEMP",
        "TEMP_DIR",
        "PNPM_HOME",
        "NPM_CONFIG_CACHE",
        "NPM_CONFIG_STORE_DIR",
        "NPM_CONFIG_STATE_DIR",
        "NPM_CONFIG_VIRTUAL_STORE_DIR",
        "NPM_CONFIG_PREFIX",
        "NPM_CONFIG_NODE_GYP",
        "NPM_CONFIG_TMP",
        "NPM_CONFIG_USERCONFIG",
        "NPM_CONFIG_GLOBALCONFIG",
        "NPM_CONFIG_NODEDIR",
        "NPM_CONFIG_DEV_DIR",
        "NPM_CONFIG_PYTHON",
        "NODE_GYP",
        "NODE_PATH",
        "CC",
        "CXX",
        "CMAKE_BUILDPATH",
        "CMAKE_BUILD_PATH",
        "CMAKE_INSTALLPATH",
        "CMAKE_INSTALL_PATH",
        "CMAKE_PREFIXPATH",
        "CMAKE_PREFIX_PATH",
        "SWIFTPM_CACHE_PATH",
        "SWIFTPM_BUILD_PATH",
        "SWIFTPM_MODULECACHE_PATH",
    ];
    EXACT.contains(&key)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn workspace() -> String {
        if cfg!(windows) {
            "C:\\work\\app".into()
        } else {
            "/work/app".into()
        }
    }

    fn cargo_request(argv: &[&str], flags: &str) -> PolicyResult<BuildRequest> {
        normalize_managed_agent_request(BuildRequestInput {
            frontend: "cargo".into(),
            argv: argv.iter().map(|value| (*value).to_owned()).collect(),
            workspace: workspace(),
            environment: vec![("RUSTDOCFLAGS".into(), flags.into())],
            ..Default::default()
        })
    }

    #[test]
    fn rustdocflags_deny_warnings_is_admitted_on_doc_and_rustdoc_only() {
        for argv in [&["doc", "--no-deps"][..], &["rustdoc"][..], &["d"][..], &["-q", "doc"][..]] {
            let request = cargo_request(argv, "-D warnings").unwrap_or_else(|error| panic!("{argv:?}: {error}"));
            assert_eq!(request.environment.get("RUSTDOCFLAGS").map(String::as_str), Some("-D warnings"));
        }
        assert!(cargo_request(&["doc"], "  -D warnings\t").is_ok(), "surrounding whitespace is trimmed");
    }

    #[test]
    fn any_other_rustdocflags_value_or_subcommand_stays_refused() {
        for flags in ["-D warnings --cfg x", "-Dwarnings", "", "  ", "-D  warnings", "--cfg x", "-D warnings -D warnings"] {
            let error = cargo_request(&["doc"], flags).expect_err(flags);
            assert_eq!(error.node_code, Some(RK_REDIRECT_REFUSED), "{flags:?}");
            assert!(cargo_request(&["rustdoc"], flags).is_err(), "{flags:?}");
        }
        for argv in [&["build"][..], &["check"][..], &["test", "--doc"][..], &["clippy"][..], &["run"][..]] {
            let error = cargo_request(argv, "-D warnings").expect_err(&format!("{argv:?}"));
            assert_eq!(error.node_code, Some(RK_REDIRECT_REFUSED), "{argv:?}");
        }
    }

    #[test]
    fn rustdocflags_is_admitted_for_cargo_only() {
        let error = normalize_managed_agent_request(BuildRequestInput {
            frontend: "node-pnpm".into(),
            argv: vec!["doc".into()],
            workspace: workspace(),
            environment: vec![("RUSTDOCFLAGS".into(), "-D warnings".into())],
            ..Default::default()
        })
        .expect_err("not cargo");
        assert_eq!(error.node_code, Some(RK_REDIRECT_REFUSED));
    }
}
