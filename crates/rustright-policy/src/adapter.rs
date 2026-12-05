//! Broker-registered adapters: non-Cargo runners (`docs/contracts/attested-runs.md`, section 2).
//!
//! The client names only an adapter id and its arguments. Everything else (the launcher, an interpreter's
//! script, the fixed leading arguments, the flags allowed, the environment keys allowed, the time limit) is
//! the broker's configuration.

use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;
use std::path::{Path, PathBuf};

/// What a flag accepts.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub enum ValueKind {
    /// No value: `-q`.
    None,
    /// Any value: `-k expr`, `--name=value`.
    Any,
    /// A decimal integer.
    Int,
    /// SwiftPM build configuration.
    SwiftConfiguration,
    /// A supported native Swift architecture.
    SwiftArch,
    /// A relative path with no `..`, no NUL, no leading `/` or drive.
    Relpath,
    /// An absolute path inside a scratch child (`scratchRoot/rk-local-publish-*/...`). Shape (absolute, no `..`, no NUL) is checked by
    /// `value_ok`; the canonical containment check needs the filesystem and runs in `check_argv` (`scratch_canonical_ok`).
    ScratchPath,
    /// Either a `Relpath` or a `ScratchPath`.
    RelpathOrScratchPath,
    /// A `ScratchPath` that is an existing directory holding no `*.tgz` entry (`pnpm pack --pack-destination`: nothing is overwritten).
    ScratchPackDir,
    /// A bare name: `-configuration Debug`, `-sdk iphoneos`, `--console plain` (GB-51).
    Identifier,
    /// A Gradle task path (`:app:assembleDebug`); never a publish or upload task, nor a Release assemble, bundle or install task (GB-51).
    GradleTask,
    /// An xcodebuild positional: one action word or one `NAME=value` build setting that is not a path-redirecting or signing one (GB-51).
    ActionOrBuildSetting,
    /// A `NAME=value` Xcode build setting, never a path-redirecting or signing one (GB-51).
    BuildSetting,
    /// A CMake cache entry `NAME[:TYPE]=value`, never one that runs or loads code from a path the caller names (GB-51).
    CmakeDefine,
}

/// The name prefix every child of a scratch root must carry for a `ScratchPath` to be accepted inside it.
pub const SCRATCH_CHILD_PREFIX: &str = "rk-local-publish-";

fn is_false(value: &bool) -> bool {
    !*value
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct FlagRule {
    pub name: String,
    pub value: ValueKind,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct ScriptPin {
    pub path: String,
    pub sha256: String,
}

/// One registry entry, as written in the broker config under `adapters.<id>`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct AdapterSpec {
    /// A tool id in the digest-pinned tool registry: the native binary or the interpreter.
    pub tool: String,
    /// For an interpreter: the launcher script or module entry it runs, pinned by digest.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub script: Option<ScriptPin>,
    /// Fixed arguments placed before the script path and the caller's arguments.
    #[serde(default)]
    pub args_prefix: Vec<String>,
    /// `TEST`, `BUILD` or `ANALYSIS`.
    pub lane: String,
    /// When set, the caller's first argument must be one of these.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub subcommands: Option<Vec<String>>,
    #[serde(default)]
    pub flags: Vec<FlagRule>,
    /// Flags whose value follows the prefix in the same word (`-DNAME=value`): prefix to the kind of the rest of the word (GB-51).
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub flag_prefixes: BTreeMap<String, ValueKind>,
    /// What positional arguments may be: `none`, `relpath` or `any`.
    pub positionals: ValueKind,
    /// With positionals of kind `actionOrBuildSetting`: the action words allowed (a `NAME=value` setting is judged by its own kind) (GB-51).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub positional_values: Option<Vec<String>>,
    /// Request environment keys the caller may set.
    #[serde(default)]
    pub env: Vec<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub timeout_ms: Option<u64>,
    /// When true the adapter is a compile for admission purposes (rightkit#1241): it is classified `compile: true` with write access to the
    /// workspace, so it takes the same class A check admission, per-repository claim, START freshness and in-place freeze as a cargo build.
    /// Not valid with lane `ANALYSIS`, nor under an id that names a cargo cost class (`check`, `clippy`, `test`, `bench`, `nextest`).
    #[serde(default, skip_serializing_if = "is_false")]
    pub compile: bool,
    /// Absolute scratch root for `ScratchPath` kinds. Config only; a request can never name it. Required when any flag or the positionals use a scratch kind.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub scratch_root: Option<String>,
    /// The caller's first positional is a script path run by the interpreter (`node <script> ...`): it must be relative, and in the broker
    /// (`check_script_positional`) resolve, symlinks included, to a file inside the job workspace. Every argument after it is the script's own
    /// and is opaque. Needs positionals other than `none`, no pinned `script`, and no flag that loads other code (see `SCRIPT_RUNNER_DENIED_FLAGS`).
    #[serde(default, skip_serializing_if = "is_false")]
    pub script_positional: bool,
    /// Registered launcher subcommands whose arguments after their required target belong to that target.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub opaque_after_target: Vec<String>,
    /// GB-03: for a launcher subcommand named here (it must be in `opaqueAfterTarget`), the only targets it admits: `{"exec": ["tauri"]}` lets
    /// `exec tauri build --debug` through and refuses `exec node -e ...`. A subcommand not named is unrestricted (`run <script>` names a
    /// committed package script). Without this an opaque `exec` would admit any executable.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub opaque_targets: BTreeMap<String, Vec<String>>,
    /// A compile adapter whose calls may be bound to a checked snapshot (rustright#190): a carrier or stage-grant request runs from the snapshot,
    /// and its final spawn argv is judged by `snapshot_argv_check`. Needs `compile`. The broker names no adapter; this field is the qualification.
    #[serde(default, skip_serializing_if = "is_false")]
    pub snapshot: bool,
    /// With `snapshot`: the command tokens a snapshot-bound call may use (the registered subcommand `scan` selects: the first non-flag argument, after
    /// leading global flags such as `-r`, `--workspace-concurrency=1` or `--dir x`). `None` means no restriction.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub snapshot_subcommands: Option<Vec<String>>,
}

/// The registry: adapter id to entry.
pub type AdapterRegistry = BTreeMap<String, AdapterSpec>;

pub const RK_ADAPTER_UNKNOWN: &str = "RK_ADAPTER_UNKNOWN";
pub const RK_ADAPTER_ARGV_DENIED: &str = "RK_ADAPTER_ARGV_DENIED";
pub const RK_ADAPTER_ENV_DENIED: &str = "RK_ADAPTER_ENV_DENIED";
pub const RK_ADAPTER_DIGEST_MISMATCH: &str = "RK_ADAPTER_DIGEST_MISMATCH";
/// A native tool whose own identity must be pinned in the commit (a Gradle wrapper without `distributionSha256Sum`) is refused with this code (GB-51).
pub const RK_ADAPTER_PIN_REQUIRED: &str = "RK_ADAPTER_PIN_REQUIRED";

/// Environment keys an adapter may never take from a request, whatever its registry entry lists: the
/// broker's own injections, the job markers, and anything that redirects a loader, an interpreter's
/// startup, or the toolchains. Compared case-insensitively.
const RESERVED_ENV_KEYS: &[&str] = &[
    "PATH",
    "PATHEXT",
    "HOME",
    "USERPROFILE",
    "TMPDIR",
    "TMP",
    "TEMP",
    "SYSTEMROOT",
    "COMSPEC",
    "SHELL",
    "BASH_ENV",
    "ENV",
    "PYTHONPATH",
    "PYTHONHOME",
    "PYTHONSTARTUP",
    "PYTHONUSERBASE",
    "PYTHONEXECUTABLE",
    "PYTHONINSPECT",
    "PYTHONSAFEPATH",
    "NODE_OPTIONS",
    "NODE_PATH",
    "RUBYOPT",
    "RUBYLIB",
    "GEM_HOME",
    "GEM_PATH",
    "PERL5LIB",
    "PERL5OPT",
    "PERLLIB",
    "JAVA_TOOL_OPTIONS",
    "_JAVA_OPTIONS",
    "JDK_JAVA_OPTIONS",
    "CLASSPATH",
    "GOFLAGS",
    "GOROOT",
    "DOTNET_ROOT",
    "DOTNET_STARTUP_HOOKS",
    "DOTNET_ADDITIONAL_DEPS",
    "ERL_FLAGS",
    "ERL_AFLAGS",
    "ERL_ZFLAGS",
    "ELIXIR_ERL_OPTIONS",
];
// legacy RightKit spelling: removed by task L-1
// GB-06: signing material (and the empty value that suppresses signing) never rides an adapter request: signing and the updater seal stay in the provisioned
// signer session, so a build the broker runs for an adapter takes no `TAURI_SIGNING_*` (nor the legacy `TAURI_PRIVATE_KEY` and `TAURI_KEY_PASSWORD`).
const RESERVED_ENV_PREFIXES: &[&str] =
    &["RUSTRIGHT_", "RIGHTKIT_", "LD_", "DYLD_", "CARGO", "RUST", "SCCACHE", "COR_", "CORECLR_", "DOTNET_HOST", "TAURI_SIGNING_", "TAURI_PRIVATE_KEY", "TAURI_KEY_PASSWORD"];

/// Whether `key` is broker-controlled or redirects code loading by its exact name, with no prefix rule.
pub fn is_reserved_env_exact(key: &str) -> bool {
    let upper = key.to_ascii_uppercase();
    upper.is_empty() || upper.contains('=') || RESERVED_ENV_KEYS.contains(&upper.as_str())
}

/// GB-05: the signed-artifact handoff. RightKit's sign step produces a signed binary and its evidence, and the suites that consume them read these
/// two names. They are not broker-owned (`RIGHTKIT_` is reserved only because it was the broker's legacy spelling), so exactly these two may be
/// registered on an adapter (`env`) and forwarded to a Cargo suite (`forwardEnv`); each carries an absolute path (`check_environment`), never
/// a secret. The original unsigned output has no such name and never reaches a consumer.
pub const QA_HANDOFF_ENV: [&str; 2] = ["RIGHTKIT_QA_APP_BINARY", "RIGHTKIT_QA_SIGNING_EVIDENCE"];

/// Whether `key` is one of [`QA_HANDOFF_ENV`] (case-insensitive, like every environment key check here).
pub fn is_qa_handoff_key(key: &str) -> bool {
    QA_HANDOFF_ENV.iter().any(|name| name.eq_ignore_ascii_case(key))
}

/// Whether `key` is broker-controlled or redirects code loading; such a key is never accepted from a request.
pub fn is_reserved_env_key(key: &str) -> bool {
    if is_qa_handoff_key(key) {
        return false;
    }
    let upper = key.to_ascii_uppercase();
    is_reserved_env_exact(key) || RESERVED_ENV_PREFIXES.iter().any(|prefix| upper.starts_with(prefix))
}

fn id_ok(id: &str) -> bool {
    !id.is_empty() && id.len() <= 64 && id.bytes().all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || matches!(b, b'-' | b'_' | b'.'))
}

fn relpath_ok(value: &str) -> bool {
    !value.is_empty()
        && !value.contains('\0')
        && !value.starts_with('/')
        && !value.starts_with('\\')
        && !(value.len() >= 2 && value.as_bytes()[1] == b':')
        && value.split(['/', '\\']).all(|part| part != "..")
}

/// The pure shape of a scratch path: absolute, no NUL, no `..` component (either separator). Says nothing about where it points.
fn scratch_shape_ok(value: &str) -> bool {
    !value.is_empty() && !value.contains('\0') && std::path::Path::new(value).is_absolute() && value.split(['/', '\\']).all(|part| part != "..")
}

/// The pure checks. A scratch kind passes here on shape only; `scratch_canonical_ok` must still pass (`check_argv` runs it).
fn value_ok(kind: ValueKind, value: &str) -> bool {
    match kind {
        ValueKind::None => false,
        ValueKind::Any => !value.contains('\0'),
        ValueKind::Int => !value.is_empty() && value.bytes().all(|b| b.is_ascii_digit()),
        ValueKind::SwiftConfiguration => matches!(value, "debug" | "release"),
        ValueKind::SwiftArch => matches!(value, "arm64" | "x86_64"),
        ValueKind::Relpath => relpath_ok(value),
        ValueKind::ScratchPath | ValueKind::ScratchPackDir => scratch_shape_ok(value),
        ValueKind::RelpathOrScratchPath => relpath_ok(value) || scratch_shape_ok(value),
        ValueKind::Identifier => identifier_ok(value),
        ValueKind::GradleTask => gradle_task_ok(value),
        ValueKind::ActionOrBuildSetting => {
            if value.contains('=') {
                build_setting_ok(value)
            } else {
                identifier_ok(value)
            }
        }
        ValueKind::BuildSetting => build_setting_ok(value),
        ValueKind::CmakeDefine => cmake_define_ok(value),
    }
}

/// `[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}`.
fn identifier_ok(value: &str) -> bool {
    let mut bytes = value.bytes();
    bytes.next().is_some_and(|first| first.is_ascii_alphanumeric()) && value.len() <= 128 && value.bytes().all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'.' | b':' | b'-'))
}

/// `:?[A-Za-z0-9][A-Za-z0-9_:.-]{0,255}`, and not a task that publishes, uploads or assembles, bundles or installs a Release variant.
fn gradle_task_ok(value: &str) -> bool {
    let body = value.strip_prefix(':').unwrap_or(value);
    let shape =
        body.bytes().next().is_some_and(|first| first.is_ascii_alphanumeric()) && body.len() <= 256 && body.bytes().all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b':' | b'.' | b'-'));
    if !shape {
        return false;
    }
    let lower = value.to_ascii_lowercase();
    // `(?:^|:)(?:publish|upload)`: a path segment that starts with `publish` or `upload`.
    if lower.split(':').any(|segment| segment.starts_with("publish") || segment.starts_with("upload")) {
        return false;
    }
    // `(?:bundle|assemble|install)[A-Za-z0-9]*Release`: one of those verbs, then (within one alphanumeric run) the word release.
    !["bundle", "assemble", "install"]
        .iter()
        .any(|verb| lower.match_indices(verb).any(|(at, _)| lower[at + verb.len()..].split(|c: char| !c.is_ascii_alphanumeric()).next().is_some_and(|run| run.contains("release"))))
}

/// Build settings a caller never sets for an Apple build: they redirect where the build writes (the broker owns the output root) or choose the signing identity.
const XCODE_DENIED_SETTINGS: &[&str] = &[
    "SYMROOT",
    "OBJROOT",
    "DSTROOT",
    "BUILD_DIR",
    "BUILD_ROOT",
    "CONFIGURATION_BUILD_DIR",
    "CONFIGURATION_TEMP_DIR",
    "TARGET_BUILD_DIR",
    "SHARED_PRECOMPS_DIR",
    "MODULE_CACHE_DIR",
    "DERIVED_DATA_DIR",
    "CODE_SIGN_IDENTITY",
    "CODE_SIGN_STYLE",
    "OTHER_CODE_SIGN_FLAGS",
    "PROVISIONING_PROFILE",
    "PROVISIONING_PROFILE_SPECIFIER",
    "CODE_SIGN_ENTITLEMENTS",
    "CODE_SIGNING_ALLOWED",
    "CODE_SIGNING_REQUIRED",
];

/// `[A-Z][A-Za-z0-9_]*=[^\0]*`, not a denied setting.
fn build_setting_ok(value: &str) -> bool {
    let Some((name, rest)) = value.split_once('=') else { return false };
    name.bytes().next().is_some_and(|first| first.is_ascii_uppercase())
        && name.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'_')
        && !rest.contains('\0')
        && !XCODE_DENIED_SETTINGS.contains(&name)
}

/// CMake cache entries that run or load code from a path the caller names.
const CMAKE_DENIED_DEFINES: &[&str] = &["CMAKE_COMMAND", "CMAKE_MAKE_PROGRAM", "CMAKE_PROJECT_INCLUDE", "CMAKE_PROJECT_INCLUDE_BEFORE", "CMAKE_MODULE_PATH", "CMAKE_PREFIX_PATH", "CMAKE_PROGRAM_PATH"];

/// `[A-Za-z_][A-Za-z0-9_.+-]*(:[A-Z]+)?=[^\0]*`, not a denied entry (`NAME` or `NAME:TYPE`).
fn cmake_define_ok(value: &str) -> bool {
    let Some((head, rest)) = value.split_once('=') else { return false };
    let (name, kind) = match head.split_once(':') {
        Some((name, kind)) => (name, Some(kind)),
        None => (head, None),
    };
    name.bytes().next().is_some_and(|first| first.is_ascii_alphabetic() || first == b'_')
        && name.bytes().all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'.' | b'+' | b'-'))
        && kind.is_none_or(|kind| !kind.is_empty() && kind.bytes().all(|b| b.is_ascii_uppercase()))
        && !rest.contains('\0')
        && !CMAKE_DENIED_DEFINES.contains(&name)
}

/// Whether a value that passed `value_ok` still needs the canonical scratch check.
fn needs_scratch_check(kind: ValueKind, value: &str) -> bool {
    match kind {
        ValueKind::ScratchPath | ValueKind::ScratchPackDir => true,
        ValueKind::RelpathOrScratchPath => !relpath_ok(value),
        _ => false,
    }
}

/// The canonical containment check of a scratch value (filesystem access). `root` is the adapter's configured `scratchRoot`. The value must exist
/// and, with every component resolved (symlinks; junctions and reparse points on Windows, through `canonicalize`), lie strictly inside a child of
/// the canonical root whose name starts with `rk-local-publish-`: the root itself, the child itself, a sibling (`rk-local-publish-x/../other`,
/// `rk-local-publish-x2` next to a root named differently) and anything resolving outside are refused. `pack_dir` also requires a directory with no `*.tgz` entry.
pub fn scratch_canonical_ok(root: &str, value: &str, pack_dir: bool) -> Result<std::path::PathBuf, String> {
    use std::path::Component;
    if !scratch_shape_ok(value) {
        return Err("must be an absolute path with no '..'".into());
    }
    let root = std::fs::canonicalize(root).map_err(|e| format!("the scratch root cannot be resolved: {e}"))?;
    let canonical = std::fs::canonicalize(value).map_err(|e| format!("cannot be resolved: {e}"))?;
    let rest = canonical.strip_prefix(&root).map_err(|_| "resolves outside the scratch root".to_string())?;
    let mut parts = rest.components();
    let child = match parts.next() {
        Some(Component::Normal(name)) => name.to_string_lossy().into_owned(),
        _ => return Err("is the scratch root itself".into()),
    };
    if !child.starts_with(SCRATCH_CHILD_PREFIX) {
        return Err(format!("is not inside a {SCRATCH_CHILD_PREFIX}* child of the scratch root"));
    }
    if parts.next().is_none() {
        return Err("is the scratch child itself; it must be strictly inside it".into());
    }
    if pack_dir {
        if !canonical.is_dir() {
            return Err("must be an existing directory".into());
        }
        let entries = std::fs::read_dir(&canonical).map_err(|e| format!("cannot be listed: {e}"))?;
        for entry in entries {
            let entry = entry.map_err(|e| format!("cannot be listed: {e}"))?;
            if std::path::Path::new(&entry.file_name()).extension().is_some_and(|extension| extension.eq_ignore_ascii_case("tgz")) {
                return Err(format!("already holds {:?}; a pack never overwrites", entry.file_name()));
            }
        }
    }
    Ok(canonical)
}

/// Flags that make a script runner load or run other code than the caller's script; a `scriptPositional` entry may not register them.
const SCRIPT_RUNNER_DENIED_FLAGS: &[&str] = &["-e", "--eval", "-p", "--print", "-r", "--require", "--import", "--loader", "--experimental-loader", "-i", "--interactive", "--env-file", "--input-type"];

/// Cargo cost classes by command name; a compile adapter may not borrow one of these ids.
const CARGO_CLASS_IDS: &[&str] = &["check", "clippy", "test", "bench", "nextest"];

/// Checks a registry entry's own shape (config load).
pub fn check_spec(id: &str, spec: &AdapterSpec) -> Result<(), String> {
    if !id_ok(id) {
        return Err(format!("adapter id {id:?}: use 1 to 64 of a-z, 0-9, '-', '_', '.'"));
    }
    if !matches!(spec.lane.as_str(), "TEST" | "BUILD" | "ANALYSIS") {
        return Err(format!("adapter {id}: lane must be TEST, BUILD or ANALYSIS"));
    }
    if let Some(script) = &spec.script {
        let digest_ok = script.sha256.len() == 64 && script.sha256.bytes().all(|b| b.is_ascii_hexdigit());
        if !std::path::Path::new(&script.path).is_absolute() || !digest_ok {
            return Err(format!("adapter {id}: script needs an absolute path and a sha256"));
        }
        // The pinned script must be what the interpreter runs: it is the interpreter's first argument, with
        // nothing before it that could select other code (`-m module`, `-c code`, an option that loads a file).
        if !spec.args_prefix.is_empty() {
            return Err(format!("adapter {id}: argsPrefix cannot be combined with script; the pinned script must be the interpreter's first argument"));
        }
    }
    if let Some(key) = spec.env.iter().find(|key| is_reserved_env_key(key)) {
        return Err(format!("adapter {id}: environment key {key:?} is broker-controlled or redirects code loading and cannot be registered"));
    }
    for flag in &spec.flags {
        if !flag.name.starts_with('-') || flag.name == "-" || flag.name == "--" || flag.name.contains('=') {
            return Err(format!("adapter {id}: flag {:?} must start with '-' and contain no '='", flag.name));
        }
    }
    if spec.compile {
        if spec.lane == "ANALYSIS" {
            return Err(format!("adapter {id}: a compile adapter runs in the Build lane; lane ANALYSIS is not valid with compile"));
        }
        if CARGO_CLASS_IDS.contains(&id) {
            return Err(format!("adapter {id}: a compile adapter cannot use the id of a cargo cost class ({})", CARGO_CLASS_IDS.join(", ")));
        }
    }
    let scratch = |kind: ValueKind| matches!(kind, ValueKind::ScratchPath | ValueKind::RelpathOrScratchPath | ValueKind::ScratchPackDir);
    if let Some(root) = &spec.scratch_root {
        let path = std::path::Path::new(root);
        if root.contains('\0') || !path.is_absolute() || path.file_name().is_none() || root.split(['/', '\\']).any(|part| part == "..") {
            return Err(format!("adapter {id}: scratchRoot needs an absolute path with no '..' that is not a filesystem root"));
        }
    } else if scratch(spec.positionals) || spec.flags.iter().any(|flag| scratch(flag.value)) {
        return Err(format!("adapter {id}: a scratch path kind needs scratchRoot"));
    }
    if spec.script_positional {
        if spec.positionals == ValueKind::None {
            return Err(format!("adapter {id}: scriptPositional needs positionals other than none"));
        }
        if spec.script.is_some() {
            return Err(format!("adapter {id}: scriptPositional cannot be combined with a pinned script"));
        }
        if let Some(flag) = spec.flags.iter().find(|flag| SCRIPT_RUNNER_DENIED_FLAGS.contains(&flag.name.as_str())) {
            return Err(format!("adapter {id}: scriptPositional cannot register {:?}, which loads or runs other code", flag.name));
        }
    }
    if !spec.opaque_after_target.is_empty()
        && (!spec.compile || spec.script_positional || spec.positionals == ValueKind::None || spec.opaque_after_target.iter().any(|s| s.is_empty() || s.starts_with('-') || s.contains('\0')))
    {
        return Err(format!("adapter {id}: opaqueAfterTarget requires a compile adapter, positional targets and named subcommands"));
    }
    for (command, targets) in &spec.opaque_targets {
        if !spec.opaque_after_target.contains(command) || targets.is_empty() || targets.iter().any(|t| t.is_empty() || t.starts_with('-') || t.contains(['\0', '/', '\\'])) {
            return Err(format!("adapter {id}: opaqueTargets.{command} needs a command listed in opaqueAfterTarget and bare target names (no path, no flag)"));
        }
    }
    // GB-51: a snapshot-bound adapter is a compile adapter, or a Build-lane tool that only prepares the snapshot's inputs (xcodegen).
    if spec.snapshot && !spec.compile && spec.lane != "BUILD" {
        return Err(format!("adapter {id}: snapshot requires a compile adapter or the BUILD lane"));
    }
    if spec.positional_values.is_some() && spec.positionals != ValueKind::ActionOrBuildSetting {
        return Err(format!("adapter {id}: positionalValues needs positionals of kind actionOrBuildSetting"));
    }
    for (prefix, kind) in &spec.flag_prefixes {
        if !prefix.starts_with('-') || prefix.len() < 2 || prefix.contains(['=', '\0']) || *kind == ValueKind::None {
            return Err(format!("adapter {id}: flag prefix {prefix:?} must start with '-', contain no '=' and take a value"));
        }
    }
    if let Some(commands) = &spec.snapshot_subcommands {
        if !spec.snapshot {
            return Err(format!("adapter {id}: snapshotSubcommands requires snapshot"));
        }
        if commands.is_empty() {
            return Err(format!("adapter {id}: snapshotSubcommands must not be empty"));
        }
        // A command token is the first non-flag argument, so an entry is never a flag; with registered subcommands it must be one of them.
        for command in commands {
            if command.is_empty() || command.starts_with('-') || command.contains('\0') {
                return Err(format!("adapter {id}: snapshotSubcommands entry {command:?} must be a non-empty command name, not a flag"));
            }
            if spec.subcommands.as_ref().is_some_and(|registered| !registered.contains(command)) {
                return Err(format!("adapter {id}: snapshotSubcommands entry {command:?} is not a registered subcommand"));
            }
        }
    }
    Ok(())
}

/// What one pass over a caller's arguments found.
#[derive(Default)]
struct Scan {
    /// Values of scratch kinds that still need the canonical check: (what it is, kind, value).
    scratch: Vec<(String, ValueKind, String)>,
    relative_flags: Vec<(String, String)>,
    /// With `scriptPositional`: the script path, the first positional.
    script: Option<String>,
    /// The command token: the registered first-argument subcommand, or else the first non-flag argument (after leading global flags).
    command: Option<String>,
    /// Every positional before the opaque tail (including the command token and the opaque target), as written.
    positionals: Vec<String>,
    /// Every flag value (inline or separate), with its kind: (what it is, kind, value).
    flag_values: Vec<(String, ValueKind, String)>,
    /// Every argument after the opaque target or the script: the target's own, never interpreted by the launcher.
    opaque_tail: Vec<String>,
}

/// The pure pass of `check_argv`: shapes, registrations and kinds, no filesystem. Every argument is either a listed flag (with its value),
/// a positional of the allowed kind, or the first-argument subcommand. A subcommand that is also a registered flag (`--dir`) is read as that
/// flag, so its value is checked by the flag's kind and is never taken for a positional.
fn scan(spec: &AdapterSpec, argv: &[String]) -> Result<Scan, String> {
    let mut found = Scan::default();
    let mut index = 0;
    let mut awaiting_target = false;
    let mut opaque = false;
    let mut command_seen = false;
    if let Some(subcommands) = &spec.subcommands {
        match argv.first() {
            Some(first) if subcommands.iter().any(|allowed| allowed == first) => {
                awaiting_target = spec.opaque_after_target.contains(first);
                command_seen = !first.starts_with('-');
                if command_seen {
                    found.command = Some(first.clone());
                }
                index = if first.starts_with('-') && spec.flags.iter().any(|rule| &rule.name == first) { 0 } else { 1 };
            }
            Some(first) => return Err(format!("subcommand {first:?} is not registered")),
            None => return Err("a subcommand is required".into()),
        }
    }
    let mut after_separator = false;
    while index < argv.len() {
        let argument = &argv[index];
        index += 1;
        if argument.contains('\0') {
            return Err("arguments must not contain NUL".into());
        }
        // After the script every argument is the script's own: the interpreter reads none of them.
        if found.script.is_some() || opaque {
            found.opaque_tail.push(argument.clone());
            continue;
        }
        if !after_separator && argument == "--" {
            after_separator = true;
            continue;
        }
        if after_separator || !argument.starts_with('-') || argument == "-" {
            if spec.positionals == ValueKind::None || !value_ok(spec.positionals, argument) {
                return Err(format!("positional argument {argument:?} is not allowed"));
            }
            if let Some(allowed) = &spec.positional_values {
                if !argument.contains('=') && !allowed.contains(argument) {
                    return Err(format!("positional argument {argument:?} is not registered (registered: {})", allowed.join(", ")));
                }
            }
            if needs_scratch_check(spec.positionals, argument) {
                found.scratch.push(("positional argument".into(), spec.positionals, argument.clone()));
            }
            found.positionals.push(argument.clone());
            if awaiting_target {
                awaiting_target = false;
                opaque = true;
                let command = found.command.clone().unwrap_or_default();
                if let Some(allowed) = spec.opaque_targets.get(&command) {
                    if !allowed.contains(argument) {
                        return Err(format!("target {argument:?} is not registered for {command}"));
                    }
                }
            } else if !command_seen {
                command_seen = true;
                found.command = Some(argument.clone());
                awaiting_target = spec.opaque_after_target.contains(argument);
            }
            if spec.script_positional {
                if !relpath_ok(argument) {
                    return Err(format!("script {argument:?} must be a relative path with no '..'"));
                }
                found.script = Some(argument.clone());
            }
            continue;
        }
        // A registered flag PREFIX carries its value in the same word (`-DNAME=value`): the rest of the word is judged by the prefix's kind.
        if let Some((prefix, kind)) = spec.flag_prefixes.iter().find(|(prefix, _)| argument.starts_with(prefix.as_str()) && argument.len() > prefix.len()) {
            let value = &argument[prefix.len()..];
            if !value_ok(*kind, value) {
                return Err(format!("flag {prefix:?} has a value of the wrong kind or one this adapter never admits ({value:?})"));
            }
            found.flag_values.push((format!("flag {prefix:?}"), *kind, value.to_owned()));
            continue;
        }
        let (name, inline) = match argument.split_once('=') {
            Some((name, value)) if argument.starts_with("--") => (name, Some(value)),
            _ => (argument.as_str(), None),
        };
        let rule = spec.flags.iter().find(|rule| rule.name == name).ok_or_else(|| format!("flag {name:?} is not registered"))?;
        let value = match (rule.value, inline) {
            (ValueKind::None, None) => continue,
            (ValueKind::None, Some(_)) => return Err(format!("flag {name:?} takes no value")),
            (_, Some(value)) => value,
            (_, None) => {
                let value = argv.get(index).ok_or_else(|| format!("flag {name:?} needs a value"))?;
                index += 1;
                if value.contains('\0') {
                    return Err("arguments must not contain NUL".into());
                }
                value.as_str()
            }
        };
        if !value_ok(rule.value, value) {
            return Err(format!("flag {name:?} has a value of the wrong kind"));
        }
        found.flag_values.push((format!("flag {name:?}"), rule.value, value.to_owned()));
        if needs_scratch_check(rule.value, value) {
            found.scratch.push((format!("flag {name:?}"), rule.value, value.to_owned()));
        } else if matches!(rule.value, ValueKind::Relpath | ValueKind::RelpathOrScratchPath) {
            found.relative_flags.push((format!("flag {name:?}"), value.to_owned()));
        }
    }
    if awaiting_target {
        return Err("launcher subcommand requires a target".into());
    }
    Ok(found)
}

/// Resolve relative path flags against the workspace, rejecting symlinks out of the admitted checkout.
pub fn check_workspace_paths(spec: &AdapterSpec, argv: &[String], workspace: &std::path::Path) -> Result<(), String> {
    let paths = scan(spec, argv)?.relative_flags;
    if paths.is_empty() {
        return Ok(());
    }
    let root = std::fs::canonicalize(workspace).map_err(|_| "cannot resolve adapter workspace")?;
    for (name, value) in paths {
        let target = std::fs::canonicalize(root.join(value)).map_err(|_| format!("cannot resolve {name}"))?;
        if !target.starts_with(&root) {
            return Err(format!("{name} resolves outside the admitted workspace"));
        }
    }
    Ok(())
}

/// Checks a caller's arguments against an entry: the pure pass (`scan`), then, for each value of a scratch kind, the canonical containment check
/// against the entry's `scratchRoot` (`scratch_canonical_ok`, which touches the filesystem). The workspace-aware script check is separate
/// (`check_script_positional`), because only the broker knows the workspace.
pub fn check_argv(spec: &AdapterSpec, argv: &[String]) -> Result<(), String> {
    for (what, kind, value) in scan(spec, argv)?.scratch {
        let root = spec.scratch_root.as_deref().ok_or_else(|| format!("{what}: this adapter registers no scratch root"))?;
        scratch_canonical_ok(root, &value, kind == ValueKind::ScratchPackDir).map_err(|message| format!("{what} {value:?}: {message}"))?;
    }
    Ok(())
}

/// The trees a snapshot-bound adapter call may name by absolute path: the bound snapshot, and the managed output directory when there is one.
pub struct SnapshotArgvRoots<'a> {
    pub snapshot: &'a Path,
    pub output_dir: Option<&'a Path>,
    /// The directory the call runs in (inside the snapshot): a relative token that traverses (`..`) is judged from it.
    pub cwd: Option<&'a Path>,
}

/// Whether `path` is `root` or below it, component by component (ASCII case-insensitive on Windows).
fn path_inside(path: &Path, root: &Path) -> bool {
    let (mut path, mut root) = (path.components(), root.components());
    loop {
        match (root.next(), path.next()) {
            (None, _) => return true,
            (Some(_), None) => return false,
            (Some(r), Some(p)) => {
                let same = if cfg!(windows) { r.as_os_str().to_string_lossy().eq_ignore_ascii_case(&p.as_os_str().to_string_lossy()) } else { r == p };
                if !same {
                    return false;
                }
            }
        }
    }
}

/// An absolute path made canonical as far as it exists: every existing component is resolved (links followed) before the next is read, so a `..`
/// after a link names the link target's parent. The part that does not exist yet is appended as written; a `..` inside it, or a dangling link, is an
/// error. The same rule as the broker's check admission (`resolve_nearest`), kept here because the policy crate cannot depend on the broker.
fn resolve_existing_prefix(path: &Path) -> Result<PathBuf, String> {
    use std::path::Component;
    let stripped = rustright_core::strip_verbatim_path(path);
    let path = stripped.as_path();
    if !path.has_root() {
        return Err(format!("{} is not an absolute path", path.display()));
    }
    let mut at = PathBuf::new();
    let mut missing = false;
    for component in path.components() {
        match component {
            Component::Prefix(_) | Component::RootDir => at.push(component.as_os_str()),
            Component::CurDir => {}
            Component::ParentDir => {
                if missing {
                    return Err(format!("{} goes up through a path that does not exist yet", path.display()));
                }
                at.pop();
            }
            Component::Normal(part) => {
                at.push(part);
                if !missing {
                    match std::fs::symlink_metadata(&at) {
                        Ok(_) => at = std::fs::canonicalize(&at).map_err(|e| format!("{} could not be resolved: {e}", at.display()))?,
                        Err(e) if e.kind() == std::io::ErrorKind::NotFound => missing = true,
                        Err(e) => return Err(format!("{}: {e}", at.display())),
                    }
                }
            }
        }
    }
    Ok(at)
}

/// `path` with `.` and `..` folded textually, as a tool folds a path before it opens it: no file system access, so a link on the way is not
/// followed. A prefix and the root are kept and never popped; a `..` at the root stays at the root. The same fold as the broker's check admission.
fn fold_lexical(path: &Path) -> PathBuf {
    use std::path::Component;
    let path = rustright_core::strip_verbatim_path(path);
    let mut out = PathBuf::new();
    for component in path.components() {
        match component {
            Component::Prefix(_) | Component::RootDir => {
                out.push(component.as_os_str());
                continue;
            }
            Component::CurDir => continue,
            Component::Normal(part) if part == "." => continue,
            Component::Normal(part) if part != ".." => {
                out.push(part);
                continue;
            }
            Component::ParentDir | Component::Normal(_) => {}
        }
        match out.components().next_back() {
            Some(Component::Normal(_)) => {
                out.pop();
            }
            Some(Component::ParentDir) | None => out.push(".."),
            Some(_) => {}
        }
    }
    out
}

/// Whether a token reads as an absolute path on either platform's rules (a rooted path, a UNC or drive path), whichever platform this runs on:
/// the spawned tool may be one that reads the other spelling, so it is judged rather than passed.
fn names_absolute_path(value: &str) -> bool {
    let bytes = value.as_bytes();
    Path::new(value).is_absolute() || value.starts_with('/') || value.starts_with('\\') || (bytes.len() >= 2 && bytes[1] == b':' && bytes[0].is_ascii_alphabetic())
}

/// The path a token names: the value of `--flag=value`, or the token itself.
fn token_path(token: &str) -> &str {
    match token.split_once('=') {
        Some((_, value)) if token.starts_with("--") => value,
        _ => token,
    }
}

/// An absolute `value` is allowed only inside one of `allowed` ((canonical, lexical) roots): its canonical view and its `.`/`..`-folded view must
/// both lie inside, as the broker's `contain_grant_paths` judges a grant's path options. Never inside `scratch`.
fn judge_absolute(what: &str, value: &str, allowed: &[(PathBuf, PathBuf)], scratch: Option<&(PathBuf, PathBuf)>) -> Result<(), String> {
    let path = Path::new(value);
    let resolved = resolve_existing_prefix(path).map_err(|e| format!("{what} {value:?}: {e}"))?;
    let lexical = fold_lexical(path);
    let inside_allowed =
        allowed.iter().any(|(canonical, _)| path_inside(&resolved, canonical)) && allowed.iter().any(|(canonical, folded)| path_inside(&lexical, folded) || path_inside(&lexical, canonical));
    if !inside_allowed {
        return Err(format!("{what} {value:?} is an absolute path outside the snapshot and the output directory"));
    }
    if let Some((canonical, folded)) = scratch {
        if path_inside(&resolved, canonical) || path_inside(&lexical, canonical) || path_inside(&lexical, folded) {
            return Err(format!("{what} {value:?} points into the scratch root"));
        }
    }
    Ok(())
}

/// For a snapshot-bound adapter call: judges the FINAL spawn argv (the caller's arguments after the broker's START move, not the launcher's
/// `argsPrefix` or pinned script). The registered grammar still applies (`scan`); on top of it:
/// - an absolute token, or the value of `--flag=value`, is allowed only inside `roots.snapshot` or `roots.output_dir` (canonical and `..`-folded
///   views both), and never inside the entry's `scratchRoot`; this covers positionals and every argument after the opaque target;
/// - the value of a `scratchPackDir` flag (`--pack-destination`, output only) is instead checked against `scratchRoot` (`scratch_canonical_ok`);
/// - the values of `relpathOrScratchPath` and `scratchPath` flags (`--dir`, `--prefix`) must be relative: a snapshot call runs from the snapshot;
/// - with `snapshotSubcommands`, the command token (see there) must be listed, and a call with none is refused.
///
/// Residual: a path embedded in a larger string, and a path given as the separate value of a flag after the opaque target (`--flag /abs` is
/// judged as the token `/abs`, but nothing says the flag reads it as a path), are not understood. Reads the file system for canonical paths.
pub fn snapshot_argv_check(spec: &AdapterSpec, argv: &[String], roots: &SnapshotArgvRoots<'_>) -> Result<(), String> {
    let found = scan(spec, argv)?;
    if let Some(allowed) = &spec.snapshot_subcommands {
        match &found.command {
            Some(command) if allowed.contains(command) => {}
            Some(command) => return Err(format!("subcommand {command:?} is not allowed in a snapshot-bound call")),
            None => return Err("a snapshot-bound call needs a command".into()),
        }
    }
    let root_pair = |what: &str, path: &Path| -> Result<(PathBuf, PathBuf), String> { Ok((resolve_existing_prefix(path).map_err(|e| format!("the {what} {e}"))?, fold_lexical(path))) };
    let mut allowed = vec![root_pair("snapshot", roots.snapshot)?];
    if let Some(output_dir) = roots.output_dir {
        allowed.push(root_pair("output directory", output_dir)?);
    }
    let scratch = spec.scratch_root.as_deref().map(|root| {
        let root = Path::new(root);
        (resolve_existing_prefix(root).unwrap_or_else(|_| fold_lexical(root)), fold_lexical(root))
    });
    for (what, kind, value) in &found.flag_values {
        match kind {
            ValueKind::ScratchPackDir => {
                let root = spec.scratch_root.as_deref().ok_or_else(|| format!("{what}: this adapter registers no scratch root"))?;
                scratch_canonical_ok(root, value, false).map_err(|message| format!("{what} {value:?}: {message}"))?;
            }
            ValueKind::Relpath | ValueKind::RelpathOrScratchPath | ValueKind::ScratchPath => {
                if names_absolute_path(value) {
                    return Err(format!("{what} {value:?} must be relative in a snapshot-bound call"));
                }
            }
            // A cache entry or build setting carries its value after the `=`: a path there is judged like any other.
            ValueKind::CmakeDefine | ValueKind::BuildSetting | ValueKind::ActionOrBuildSetting => {
                judge_token_path(what, value.split_once('=').map_or(value.as_str(), |(_, rest)| rest), roots.cwd, &allowed, scratch.as_ref())?;
            }
            _ => judge_token_path(what, value, roots.cwd, &allowed, scratch.as_ref())?,
        }
    }
    let tokens = found.positionals.iter().map(|token| ("positional argument", token)).chain(found.opaque_tail.iter().map(|token| ("argument after the target", token)));
    let assigned = matches!(spec.positionals, ValueKind::ActionOrBuildSetting | ValueKind::BuildSetting);
    for (what, token) in tokens {
        judge_token_path(what, token_path(token), roots.cwd, &allowed, scratch.as_ref())?;
        if assigned {
            if let Some((_, rest)) = token.split_once('=') {
                judge_token_path(what, rest, roots.cwd, &allowed, scratch.as_ref())?;
            }
        }
        // `--key=name=/abs`: the path may follow the last `=` rather than the first.
        if let Some((_, last)) = token.rsplit_once('=') {
            if token.starts_with("--") && last != token_path(token) {
                judge_token_path(what, last, roots.cwd, &allowed, scratch.as_ref())?;
            }
        }
    }
    Ok(())
}

/// An absolute `value` is judged as it is; a relative one that traverses (a `..` segment) is judged from `cwd`, so `../../<live>/bin/x` cannot
/// reach out of the snapshot. Without a `cwd` a traversing value is refused.
fn judge_token_path(what: &str, value: &str, cwd: Option<&Path>, allowed: &[(PathBuf, PathBuf)], scratch: Option<&(PathBuf, PathBuf)>) -> Result<(), String> {
    if names_absolute_path(value) {
        return judge_absolute(what, value, allowed, scratch);
    }
    if !value.split(['/', '\\']).any(|segment| segment == "..") {
        return Ok(());
    }
    let cwd = cwd.ok_or_else(|| format!("{what} {value:?} traverses (`..`) and the call's directory is not known"))?;
    judge_absolute(what, &cwd.join(value).to_string_lossy(), allowed, scratch)
}

/// The Swift package must resolve inside the checkout admitted for this job, including through symlinks.
/// The canonical package directory a swift call's one relative `--package-path` names, after `check_swift_package` accepted it.
pub fn swift_package_dir(argv: &[String], workspace: &std::path::Path) -> Result<std::path::PathBuf, String> {
    check_swift_package(argv, workspace)?;
    let value = argv
        .iter()
        .enumerate()
        .find_map(|(index, arg)| if arg == "--package-path" { argv.get(index + 1).map(String::as_str) } else { arg.strip_prefix("--package-path=") })
        .ok_or("swift needs exactly one relative --package-path")?;
    let root = std::fs::canonicalize(workspace).map_err(|_| "cannot resolve swift workspace")?;
    std::fs::canonicalize(root.join(value)).map_err(|_| "cannot resolve swift package".into())
}

/// SwiftPM options that name where its build state lives. The broker owns that state (GB-67): for a snapshot-bound `swift build` it appends one
/// `--scratch-path` per package in the job's managed output (`swiftpm_scratch_dir`), so a caller never names one.
pub const SWIFT_STATE_FLAGS: [&str; 3] = ["--scratch-path", "-scratch-path", "--build-path"];

/// GB-67: refuses a caller-supplied SwiftPM state path with an explanation, before any other grammar check, instead of the generic "flag is not
/// registered". The request is never rewritten: a path the caller asked for is refused, not silently replaced.
pub fn check_swift_state_flags(argv: &[String]) -> Result<(), String> {
    for arg in argv {
        let name = arg.split_once('=').map_or(arg.as_str(), |(name, _)| name);
        if SWIFT_STATE_FLAGS.contains(&name) {
            return Err(format!(
                "swift {name} is refused: the broker owns SwiftPM's build state and keeps one managed directory per package (the `swiftpm-scratch` transformation); send `build` and `build --show-bin-path` without {name}, and read the product location from `--show-bin-path`"
            ));
        }
    }
    Ok(())
}

/// The one managed SwiftPM scratch directory of a package: `<outputDir>/swiftpm/<sha256 of the package's canonical snapshot-relative path, components
/// joined by "/">`. `build` and `build --show-bin-path` of one package name the same directory on every run and platform; two packages never share one.
pub fn swiftpm_scratch_dir(output_dir: &std::path::Path, package_relative: &std::path::Path) -> std::path::PathBuf {
    let key = package_relative.components().map(|part| part.as_os_str().to_string_lossy().into_owned()).collect::<Vec<_>>().join("/");
    output_dir.join("swiftpm").join(rustright_core::sha256_hex(key.as_bytes()))
}

pub fn check_swift_package(argv: &[String], workspace: &std::path::Path) -> Result<(), String> {
    let mut packages = Vec::new();
    for (index, arg) in argv.iter().enumerate() {
        if arg == "--package-path" {
            packages.push(argv.get(index + 1).ok_or("--package-path needs a value")?.as_str());
        } else if let Some(value) = arg.strip_prefix("--package-path=") {
            packages.push(value);
        }
    }
    if packages.len() != 1 || !relpath_ok(packages[0]) {
        return Err("swift needs exactly one relative --package-path".into());
    }
    let root = std::fs::canonicalize(workspace).map_err(|_| "cannot resolve swift workspace")?;
    let package = std::fs::canonicalize(root.join(packages[0])).map_err(|_| "cannot resolve swift package")?;
    let manifest = std::fs::canonicalize(package.join("Package.swift")).map_err(|_| "cannot resolve Swift package manifest")?;
    if !package.starts_with(&root) || !package.is_dir() || !manifest.starts_with(&root) || !manifest.is_file() {
        return Err("swift package must be a package inside the admitted workspace".into());
    }
    Ok(())
}

/// For a `scriptPositional` entry: the caller's first positional must exist and, resolved from `workspace` with every symlink followed, be a file
/// inside the canonical `workspace`. A script that is missing, absolute, traversing (`..`) or resolving outside is refused; so is a call with no script
/// (the interpreter would read standard input). Other entries pass.
pub fn check_script_positional(spec: &AdapterSpec, argv: &[String], workspace: &std::path::Path) -> Result<(), String> {
    if !spec.script_positional {
        return Ok(());
    }
    let script = scan(spec, argv)?.script.ok_or_else(|| "a script path is the first positional argument".to_string())?;
    let root = std::fs::canonicalize(workspace).map_err(|e| format!("the workspace cannot be resolved: {e}"))?;
    let resolved = std::fs::canonicalize(root.join(&script)).map_err(|e| format!("script {script:?} cannot be resolved: {e}"))?;
    if !resolved.starts_with(&root) || !resolved.is_file() {
        return Err(format!("script {script:?} must be a file inside the workspace"));
    }
    Ok(())
}

/// Checks the request environment against the entry's allowed keys. A broker-controlled key is refused first, naming it. Every other key the
/// entry does not register is named in one refusal together with the keys it does register (GB-04), so a planner reads the registration from the
/// refusal instead of guessing, and nothing is dropped to make a call pass.
pub fn check_environment(spec: &AdapterSpec, environment: &BTreeMap<String, String>) -> Result<(), String> {
    if let Some(key) = environment.keys().find(|key| is_reserved_env_key(key)) {
        return Err(format!("environment key {key:?} is broker-controlled or redirects code loading"));
    }
    for (key, value) in environment {
        if is_qa_handoff_key(key) && spec.env.iter().any(|allowed| allowed == key) && !scratch_shape_ok(value) {
            return Err(format!("environment key {key:?} must be an absolute path with no '..'"));
        }
    }
    let unregistered: Vec<&String> = environment.keys().filter(|key| !spec.env.iter().any(|allowed| allowed == *key)).collect();
    if unregistered.is_empty() {
        return Ok(());
    }
    let mut registered = spec.env.clone();
    registered.sort();
    Err(format!("environment key(s) {unregistered:?} are not registered for this adapter (registered: {registered:?})"))
}
