//! Thin command policy: classifies each managed
//! `cargo`, `rustup`, `rustc` and `rustdoc` invocation into a resource lane and a
//! workspace-access class. Unknown and denied commands fail closed.

use std::collections::BTreeMap;

use crate::error::{PolicyError, PolicyResult, RK_COMMAND_DENIED, RK_UNKNOWN_COMMAND, RR_CLEAN_REFUSED};

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Lane {
    Control,
    Analysis,
    WorkspaceWrite,
    Build,
    ToolchainWrite,
}

impl Lane {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Control => "CONTROL",
            Self::Analysis => "ANALYSIS",
            Self::WorkspaceWrite => "WORKSPACE_WRITE",
            Self::Build => "BUILD",
            Self::ToolchainWrite => "TOOLCHAIN_WRITE",
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum WorkspaceAccess {
    None,
    Read,
    Observe,
    Write,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
struct Capability {
    lane: Lane,
    workspace_access: WorkspaceAccess,
    compile: bool,
    artifact_write: bool,
    cache: bool,
    resident_after_build: bool,
    credential_stdin: bool,
}

const fn cap(lane: Lane, workspace_access: WorkspaceAccess) -> Capability {
    Capability { lane, workspace_access, compile: false, artifact_write: false, cache: false, resident_after_build: false, credential_stdin: false }
}

const CONTROL: Capability = cap(Lane::Control, WorkspaceAccess::None);
const ANALYSIS: Capability = cap(Lane::Analysis, WorkspaceAccess::Read);
// Workspace-scoped but lock-free: `metadata --no-deps` never writes Cargo.lock.
const WORKSPACE_OBSERVE: Capability = cap(Lane::Analysis, WorkspaceAccess::Observe);
const WORKSPACE_WRITE: Capability = cap(Lane::WorkspaceWrite, WorkspaceAccess::Write);
const BUILD: Capability = Capability { compile: true, artifact_write: true, cache: true, ..cap(Lane::Build, WorkspaceAccess::Write) };
const CARGO_RUN: Capability = Capability { resident_after_build: true, ..BUILD };
const TOOLCHAIN_WRITE: Capability = cap(Lane::ToolchainWrite, WorkspaceAccess::None);
const CREDENTIAL_LOGIN: Capability = Capability { credential_stdin: true, ..CONTROL };

fn external_policy(command: &str) -> Option<Capability> {
    Some(match command {
        "about" | "outdated" | "audit" | "deny" | "machete" => ANALYSIS,
        "upgrade" | "set-version" => WORKSPACE_WRITE,
        "nextest" => BUILD,
        // `cargo ndk -t arm64-v8a -t x86_64 ... build` (Orthic-Labs/rustright#8): one compiling job, whose argv
        // shape `ndk::parse_ndk_argv` checks.
        "ndk" => BUILD,
        _ => return None,
    })
}

const CARGO_BUILTINS: &[&str] = &[
    "build",
    "check",
    "test",
    "bench",
    "clippy",
    "doc",
    "run",
    "install",
    "rustc",
    "rustdoc",
    "clean",
    "update",
    "vendor",
    "generate-lockfile",
    "add",
    "remove",
    "metadata",
    "tree",
    "fetch",
    "fix",
    "publish",
    "package",
    "login",
    "logout",
    "owner",
    "yank",
    "uninstall",
    "init",
    "new",
    "info",
    "config",
    "report",
    "pkgid",
    "verify-project",
    "locate-project",
    "read-manifest",
    "search",
    "help",
    "version",
    "fmt",
    "--version",
    "-V",
];

/// Agents may not install or remove unregistered executables.
fn denied_reason(command: &str) -> Option<&'static str> {
    match command {
        "install" => Some("agent tool installation is denied; managed tools are digest-registered by the operator"),
        "uninstall" => Some("agent tool removal is denied; managed tools are digest-registered by the operator"),
        _ => None,
    }
}

const NO_ARGV_TOKEN: &str = "pass registry tokens only through `rustright cargo login` (prompted or piped on stdin), never on the command line";
const LOGIN_FLAGS_WITH_VALUE: [&str; 6] = ["--registry", "--color", "--manifest-path", "--config", "-C", "-Z"];
const LOGIN_FLAGS: &[&str] = &["--quiet", "-q", "--verbose", "-v", "-vv", "--locked", "--frozen", "--offline"];

/// Result of a successful classification.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CommandClassification {
    pub lane: Lane,
    pub workspace_access: WorkspaceAccess,
    pub compile: bool,
    pub artifact_write: bool,
    pub cache: bool,
    pub resident_after_build: bool,
    pub credential_stdin: bool,
    /// BR26: the request may write `Cargo.lock`, so a build that changes it waits for readers. Set by the private `changes_lockfile` rule.
    pub changes_lockfile: bool,
    pub shim: String,
    pub command: Option<String>,
    pub argv: Vec<String>,
    pub external: bool,
    pub external_tool_id: Option<String>,
    pub external_digest: Option<String>,
    pub nested_override: bool,
}

/// Cost bucket for compile-capable roots.
pub fn compile_class(classification: &CommandClassification) -> Option<&'static str> {
    if !classification.compile {
        return None;
    }
    match classification.command.as_deref() {
        // Front-end only (no code generation): cheap when the target is warm (BROKER-CONTRACT interface item 15).
        Some("check") | Some("clippy") | Some("doc") | Some("rustdoc") => Some("ANALYSIS"),
        Some("test") | Some("bench") | Some("nextest") => Some("TEST"),
        _ => Some("BUILD"),
    }
}

/// Caller-provided external `cargo` subcommand registration.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ExternalCommand {
    pub shim: String,
    pub command: String,
    pub tool_id: String,
    pub digest: String,
}

#[derive(Debug, Clone, PartialEq, Eq)]
struct External {
    capability: Capability,
    tool_id: String,
    digest: String,
}

#[derive(Debug, Clone, Default)]
pub struct ThinCommandPolicy {
    external: BTreeMap<String, External>,
}

fn is_hex_digest(value: &str) -> bool {
    value.len() == 64 && value.bytes().all(|b| b.is_ascii_hexdigit())
}

fn external_registrations(entries: &[ExternalCommand]) -> PolicyResult<BTreeMap<String, External>> {
    let mut map = BTreeMap::new();
    for entry in entries {
        if entry.shim != "cargo" || entry.command.is_empty() || entry.tool_id.is_empty() || !is_hex_digest(&entry.digest) {
            return Err(PolicyError::plain("invalid external command registration"));
        }
        if CARGO_BUILTINS.contains(&entry.command.as_str()) {
            return Err(PolicyError::plain(format!("external registration cannot shadow Cargo built-in: {}", entry.command)));
        }
        if denied_reason(&entry.command).is_some() {
            return Err(PolicyError::plain(format!("external registration cannot shadow denied Cargo command: {}", entry.command)));
        }
        let Some(capability) = external_policy(&entry.command) else {
            return Err(PolicyError::plain(format!("external command has no thin policy: {}", entry.command)));
        };
        if map.contains_key(&entry.command) {
            return Err(PolicyError::plain(format!("duplicate external command: cargo:{}", entry.command)));
        }
        map.insert(entry.command.clone(), External { capability, tool_id: entry.tool_id.clone(), digest: entry.digest.to_ascii_lowercase() });
    }
    Ok(map)
}

fn has_flag(argv: &[String], flag: &str) -> bool {
    let end = argv.iter().position(|v| v == "--").unwrap_or(argv.len());
    argv[..end].iter().any(|v| v == flag)
}

/// `cargo fmt --check` and `cargo fmt -- --check` both leave the sources untouched. `has_flag` stops at `--`,
/// which is where rustfmt's own arguments begin, so this also reads `--check` after it.
fn fmt_checks_only(argv: &[String]) -> bool {
    argv.iter().any(|v| v == "--check")
}

/// Whether Cargo may refresh the registry index (neither `--offline` nor `--frozen`).
pub fn cargo_allows_index_refresh(argv: &[String]) -> bool {
    !has_flag(argv, "--offline") && !has_flag(argv, "--frozen")
}

/// The first subcommand-looking token, skipping toolchain selectors and global flags.
pub fn command_for_cargo(argv: &[String]) -> Option<&str> {
    command_index(argv).map(|index| crate::cargo_argv::canonical_cargo_command(&argv[index]))
}

/// Where the token that `command_for_cargo` reads sits in `argv`. Public so the broker's journal classifies replay safety by the same reading.
pub fn command_index(argv: &[String]) -> Option<usize> {
    let mut index = 0;
    while index < argv.len() {
        let value = argv[index].as_str();
        index += 1;
        if value == "--" {
            break;
        }
        if value.starts_with('+') && value.len() > 1 {
            continue;
        }
        if ["--version", "-V", "-vV", "-Vv"].contains(&value) {
            return Some(index - 1);
        }
        if ["--manifest-path", "--config", "-C", "-Z", "--color", "--target-dir"].contains(&value) {
            index += 1;
            continue;
        }
        if ["--locked", "--frozen", "--offline", "--quiet", "-q", "--verbose", "-v"].contains(&value) {
            continue;
        }
        if value.starts_with("--manifest-path=") || value.starts_with("--config=") || value.starts_with("--color=") || value.starts_with("-Z") {
            continue;
        }
        if value.starts_with('-') {
            continue;
        }
        return Some(index - 1);
    }
    None
}

/// Whether cargo's own arguments (those before `--`) carry `--config` or `-Z`, in any spelling (`--config x`, `--config=x`, `-Zx`).
fn has_config_or_unstable(argv: &[String]) -> bool {
    let end = argv.iter().position(|v| v == "--").unwrap_or(argv.len());
    argv[..end].iter().any(|v| v == "--config" || v.starts_with("--config=") || short_cluster_carries_z_or_c(v))
}

/// Whether a short-flag cluster reaches `-Z` or `-C`: `-Z…`, `-vZ…`, `-rZ…`, `-qvC/dir`. Cargo's parser accepts clusters, so a
/// leading `-Z` test alone misses them. The scan stops only at a short flag that takes a value (`-j`, `-p`, `-F`: the rest of the
/// argument is that value); any other letter keeps it going, which can only refuse more. `-C` needs `-Z unstable-options`, so
/// refusing a clustered `-C` costs nothing an honest call uses.
fn short_cluster_carries_z_or_c(arg: &str) -> bool {
    let Some(cluster) = arg.strip_prefix('-').filter(|rest| !rest.starts_with('-')) else { return false };
    for c in cluster.chars() {
        match c {
            'Z' | 'C' => return true,
            'j' | 'p' | 'F' => return false,
            _ => {}
        }
    }
    false
}

/// Whether the lockfile is pinned and the network is off: `--frozen`, or both `--locked` and `--offline`.
fn lock_pinned_offline(argv: &[String]) -> bool {
    has_flag(argv, "--frozen") || (has_flag(argv, "--locked") && has_flag(argv, "--offline"))
}

/// Why a snapshot-bound request is refused outright: cargo's own arguments carry `--config` or `-Z` (before any `--`), in any
/// spelling. `None` when they do not. `argv` is the request argv without the shim name.
pub fn carried_refusal(argv: &[String]) -> Option<String> {
    has_config_or_unstable(cargo_own_args(argv)).then(|| "a snapshot-bound request does not carry cargo --config or -Z".to_string())
}

/// The part of `argv` cargo itself parses. Cargo stops reading its own options at an external subcommand, so for the gate's
/// `cargo deny … check` shape (`deny_check_files`) and its `cargo about generate` notices shape (`about_notices_shape`) that is
/// everything before the subcommand, and the `--config` after it is the tool's own (deny.toml, about.toml). For every other
/// argv it is the whole argv, so `--config` and `-Z` stay refused wherever cargo's built-in commands take them, after `build`,
/// `check` or `test` included.
fn cargo_own_args(argv: &[String]) -> &[String] {
    match command_index(argv) {
        Some(index) if deny_check_files(argv).is_some() || about_notices_shape(argv) => &argv[..index],
        _ => argv,
    }
}

/// `cargo about` exactly as the gate's licence notices send it (rightkit `cargo-license-notices.mjs` `cargoAboutArgs`):
/// `about generate --frozen --fail [--config <file>] [--manifest-path <file>] [--all-features | --features <list>] <template>`,
/// spaced forms, each option at most once, one template, nothing else. Its paths (`--config`, `--manifest-path`, the template)
/// are judged against the snapshot by the broker's about path rules (`grant_path_options`).
fn about_notices_shape(argv: &[String]) -> bool {
    let Some(index) = command_index(argv) else { return false };
    let tail = &argv[index + 1..];
    if argv[index] != "about" || tail.len() < 4 || tail[0] != "generate" || tail[1] != "--frozen" || tail[2] != "--fail" {
        return false;
    }
    let (mut seen, mut template, mut features) = (Vec::new(), false, false);
    let mut rest = tail[3..].iter();
    while let Some(arg) = rest.next() {
        match arg.as_str() {
            "--config" | "--manifest-path" | "--features" => {
                let feature = arg == "--features";
                if seen.contains(&arg.as_str()) || (feature && features) || rest.next().is_none_or(|value| value.is_empty() || value.starts_with('-')) {
                    return false;
                }
                features |= feature;
                seen.push(arg.as_str());
            }
            "--all-features" if !features => features = true,
            value if !value.starts_with('-') && !template => template = true,
            _ => return false,
        }
    }
    template
}

/// `cargo deny` exactly as the gate's Class A scan runs it (rightkit `deterministic-scans.mjs`):
/// `deny [--frozen] [--metadata-path <file>] [--config <file>] check`, each option at most once, in the spaced form, nothing
/// after `check`. Returns the file options for the broker's path judgement; `None` for any other shape, which then falls
/// under the ordinary rules (and its `--config` is refused).
pub fn deny_check_files(argv: &[String]) -> Option<Vec<(&'static str, String)>> {
    let index = command_index(argv)?;
    if argv[index] != "deny" {
        return None;
    }
    let mut files: Vec<(&'static str, String)> = Vec::new();
    let mut frozen = false;
    let mut rest = argv[index + 1..].iter();
    while let Some(arg) = rest.next() {
        match arg.as_str() {
            "check" => return rest.next().is_none().then_some(files),
            "--frozen" if !frozen => frozen = true,
            "--metadata-path" | "--config" => {
                let name = if arg == "--config" { "--config" } else { "--metadata-path" };
                if files.iter().any(|(seen, _)| *seen == name) {
                    return None;
                }
                let value = rest.next().filter(|value| !value.is_empty() && !value.starts_with('-'))?;
                files.push((name, value.clone()));
            }
            _ => return None,
        }
    }
    None
}

/// `cargo audit` exactly as the gate's Class A scan runs it: `audit --db <dir> --no-fetch`, both required, in either order,
/// nothing else after `audit`. Returns the database directory for the broker's path judgement.
pub fn audit_offline_db(argv: &[String]) -> Option<String> {
    let index = command_index(argv)?;
    if argv[index] != "audit" {
        return None;
    }
    let (mut db, mut no_fetch) = (None, false);
    let mut rest = argv[index + 1..].iter();
    while let Some(arg) = rest.next() {
        match arg.as_str() {
            "--no-fetch" if !no_fetch => no_fetch = true,
            "--db" if db.is_none() => db = Some(rest.next().filter(|value| !value.is_empty() && !value.starts_with('-'))?.clone()),
            _ => return None,
        }
    }
    db.filter(|_| no_fetch)
}

/// The version spellings the broker's version probe answers (mirrors `version_probe::VERSION_ARGUMENTS` in the broker crate).
const VERSION_ARGUMENTS: &[&[&str]] = &[&["-V"], &["--version"], &["-vV"], &["-Vv"], &["--version", "--verbose"], &["-V", "--verbose"], &["-v", "-V"]];

/// The only requests allowed to run uncarried (no snapshot) inside a snapshot: a cargo version probe (the spellings of
/// `VERSION_ARGUMENTS`, or `version`), a rustc version probe (the same spellings: tauri runs `rustc -vV` from wherever it was
/// started; the broker answers it from memory and this covers a miss) and `rustup target list`. Nothing else.
pub fn uncarried_snapshot_probe(shim: &str, argv: &[String]) -> bool {
    let is = |accepted: &[&str]| argv.iter().map(String::as_str).eq(accepted.iter().copied());
    match shim {
        "cargo" => VERSION_ARGUMENTS.iter().any(|accepted| is(accepted)) || is(&["version"]),
        "rustc" => VERSION_ARGUMENTS.iter().any(|accepted| is(accepted)),
        "rustup" => is(&["target", "list"]),
        _ => false,
    }
}

/// `--version`/`-V`/`version`, `locate-project`, `read-manifest`, `metadata --no-deps`; and `metadata` (with deps) only when
/// lock-pinned and offline (`--frozen`, or both `--locked` and `--offline`). `about generate` is accepted only when its pin flags
/// come after `generate`, because cargo does not forward its global flags to an external subcommand. Anything else returns
/// false, as does `--config` or `-Z`. A stage grant carries only these (`grant_command`).
fn offline_read_only(argv: &[String]) -> bool {
    if has_config_or_unstable(cargo_own_args(argv)) {
        return false;
    }
    let Some(index) = command_index(argv) else {
        return false;
    };
    match crate::cargo_argv::canonical_cargo_command(&argv[index]) {
        "--version" | "-V" | "version" | "locate-project" | "read-manifest" => true,
        "metadata" => has_flag(argv, "--no-deps") || lock_pinned_offline(argv),
        "about" => {
            let end = argv.iter().position(|v| v == "--").unwrap_or(argv.len());
            let after = &argv[index + 1..end];
            match after.iter().position(|v| !v.starts_with('-')) {
                Some(at) => after[at] == "generate" && lock_pinned_offline(&after[at + 1..]),
                None => false,
            }
        }
        _ => false,
    }
}

/// The commands a stage grant may mint a carrier for: `build`, `run`, `metadata --no-deps`, plus everything
/// `offline_read_only` accepts except `about`. `build`/`run` require `--locked` or `--frozen`. Refuses `--config` and `-Z` outright (path
/// containment is the broker's job). Err carries a one-line reason.
pub fn grant_command(argv: &[String]) -> Result<(), String> {
    if has_config_or_unstable(argv) {
        return Err("a stage grant does not carry cargo --config or -Z".to_string());
    }
    let Some(index) = command_index(argv) else {
        return Err("a stage grant needs a cargo subcommand".to_string());
    };
    match crate::cargo_argv::canonical_cargo_command(&argv[index]) {
        "build" | "run" => {
            if has_flag(argv, "--locked") || has_flag(argv, "--frozen") {
                Ok(())
            } else {
                Err(format!("a stage grant carries cargo {} only with --locked or --frozen", argv[index]))
            }
        }
        "about" => Err("a stage grant does not carry cargo about".to_string()),
        _ if offline_read_only(argv) => Ok(()),
        other => Err(format!("a stage grant does not carry cargo {other} with these arguments")),
    }
}

/// BR26: whether the request may write `Cargo.lock`. `update`, `fetch` and `generate-lockfile` always may. Any other Cargo
/// command that compiles or writes the workspace may too, unless `--locked` pins the lockfile (`--frozen` is `--locked` plus
/// `--offline`, so it pins it too). `cargo fmt` formats sources and touches neither manifest nor lockfile. Other shims never write it.
fn changes_lockfile(shim: &str, command: Option<&str>, argv: &[String], capability: Capability) -> bool {
    if shim != "cargo" {
        return false;
    }
    match command {
        Some("update" | "fetch" | "generate-lockfile") => true,
        Some("fmt") => false,
        Some(_) => !(has_flag(argv, "--locked") || has_flag(argv, "--frozen")) && (capability.compile || capability.workspace_access == WorkspaceAccess::Write),
        None => false,
    }
}

fn denied(command: &str, reason: &str) -> PolicyError {
    PolicyError::coded(RK_COMMAND_DENIED, format!("denied managed command: cargo {command} ({reason})"))
}

/// `cargo login` may take flags only, never a positional token.
fn assert_login_argv(argv: &[String]) -> PolicyResult<()> {
    let mut seen_command = false;
    let mut index = 0;
    while index < argv.len() {
        let value = argv[index].as_str();
        index += 1;
        if !seen_command {
            if value == "login" {
                seen_command = true;
            } else if LOGIN_FLAGS_WITH_VALUE.contains(&value) {
                index += 1;
            }
            continue;
        }
        if LOGIN_FLAGS_WITH_VALUE.contains(&value) {
            index += 1;
            continue;
        }
        if LOGIN_FLAGS.contains(&value) || ["--registry=", "--color=", "--config="].iter().any(|p| value.starts_with(p)) {
            continue;
        }
        return Err(denied("login", NO_ARGV_TOKEN));
    }
    Ok(())
}

fn assert_no_argv_token(command: &str, argv: &[String]) -> PolicyResult<()> {
    let end = argv.iter().position(|v| v == "--").unwrap_or(argv.len());
    if argv[..end].iter().any(|v| v == "--token" || v.starts_with("--token=")) {
        return Err(denied(command, NO_ARGV_TOKEN));
    }
    Ok(())
}

fn cargo_capability(command: Option<&str>, argv: &[String]) -> PolicyResult<Option<Capability>> {
    let Some(command) = command else {
        return Ok(None);
    };
    if let Some(reason) = denied_reason(command) {
        return Err(denied(command, reason));
    }
    if ["--version", "-V", "-vV", "-Vv", "version", "help", "locate-project", "read-manifest"].contains(&command) {
        return Ok(Some(CONTROL));
    }
    let locked_or_frozen = has_flag(argv, "--locked") || has_flag(argv, "--frozen");
    if command == "metadata" && has_flag(argv, "--no-deps") {
        return Ok(Some(WORKSPACE_OBSERVE));
    }
    if command == "metadata" || command == "tree" {
        return Ok(Some(if locked_or_frozen { ANALYSIS } else { WORKSPACE_WRITE }));
    }
    if command == "search" {
        return Ok(Some(ANALYSIS));
    }
    if ["info", "pkgid", "verify-project", "report", "config"].contains(&command) {
        return Ok(Some(ANALYSIS));
    }
    if ["new", "init"].contains(&command) {
        return Ok(Some(WORKSPACE_WRITE));
    }
    if command == "fetch" {
        return Ok(Some(if locked_or_frozen { ANALYSIS } else { WORKSPACE_WRITE }));
    }
    if command == "fix" {
        return Ok(Some(BUILD));
    }
    if command == "fmt" {
        return Ok(Some(if fmt_checks_only(argv) { ANALYSIS } else { WORKSPACE_WRITE }));
    }
    if ["update", "vendor", "generate-lockfile", "add", "remove"].contains(&command) {
        return Ok(Some(WORKSPACE_WRITE));
    }
    if command == "clean" {
        // BR28: a managed workspace is never cleaned wholesale; each app's target is reclaimed by its own per-app eviction.
        return Err(PolicyError::coded(
            RR_CLEAN_REFUSED,
            "denied managed command: cargo clean (a managed workspace is not cleaned as a whole; each app's target is reclaimed by its own per-app eviction)",
        ));
    }
    if command == "run" {
        return Ok(Some(CARGO_RUN));
    }
    if command == "login" {
        assert_login_argv(argv)?;
        return Ok(Some(CREDENTIAL_LOGIN));
    }
    if command == "logout" {
        return Ok(Some(CONTROL));
    }
    if command == "owner" || command == "yank" {
        assert_no_argv_token(command, argv)?;
        return Ok(Some(CONTROL));
    }
    if command == "package" {
        // `package -p <crate> --list --locked` compiles nothing (rightkit#1216): the same strict argv the broker admits as an observation.
        return Ok(Some(if crate::build_rules::observation_only_cargo(argv) { ANALYSIS } else { BUILD }));
    }
    if command == "publish" {
        assert_no_argv_token(command, argv)?;
        return Ok(Some(BUILD));
    }
    if ["build", "check", "test", "bench", "clippy", "doc", "rustc", "rustdoc"].contains(&command) {
        return Ok(Some(BUILD));
    }
    Ok(None)
}

fn rustup_capability(argv: &[String]) -> Option<Capability> {
    let values: Vec<&str> = argv.iter().map(String::as_str).filter(|v| !["--quiet", "-q", "--verbose", "-v"].contains(v)).collect();
    let at = |i: usize| values.get(i).copied().unwrap_or("");
    if values.len() == 3 && at(0) == "target" && at(1) == "add" {
        return Some(TOOLCHAIN_WRITE);
    }
    if ["target", "component", "toolchain"].contains(&at(0)) && ["add", "remove", "install", "uninstall", "update"].contains(&at(1)) {
        return Some(TOOLCHAIN_WRITE);
    }
    if ["update", "install", "uninstall", "default", "override", "set"].contains(&at(0)) {
        return Some(TOOLCHAIN_WRITE);
    }
    if at(0) == "target" && at(1) == "list" {
        return Some(CONTROL);
    }
    if ["--version", "-V", "show", "which"].contains(&at(0)) {
        return Some(CONTROL);
    }
    if at(0) == "toolchain" && ["list", "link"].contains(&at(1)) {
        return Some(if at(1) == "list" { CONTROL } else { TOOLCHAIN_WRITE });
    }
    None
}

fn compiler_capability(argv: &[String]) -> Capability {
    if VERSION_ARGUMENTS.iter().any(|accepted| accepted.iter().copied().eq(argv.iter().map(String::as_str))) {
        return CONTROL;
    }
    if print_query_only(argv) {
        return CONTROL;
    }
    BUILD
}

/// `--print` values that only report (no code generation, no output file). `native-static-libs` and `link-args` run the
/// full compile (and may link), and a `KIND=path` value writes a file, so none of those is a pure query.
const PURE_PRINT_VALUES: &[&str] = &[
    "crate-name",
    "file-names",
    "sysroot",
    "target-libdir",
    "cfg",
    "check-cfg",
    "calling-conventions",
    "target-list",
    "target-cpus",
    "target-features",
    "relocation-models",
    "code-models",
    "tls-models",
    "target-spec-json",
    "all-target-specs-json",
    "deployment-target",
    "split-debuginfo",
    "stack-protector-strategies",
];

/// Compiler options that take their value as the next argv word; that word is not an input file.
const COMPILER_VALUE_OPTIONS: &[&str] = &["--target", "--sysroot", "--edition", "--cfg", "--check-cfg", "--crate-type", "--crate-name", "-C", "-L", "-l"];

/// A compiler argv that only asks rustc to print information: at least one `--print` (`--print x`, `--print=x`, repeated),
/// every value a pure query, and nothing that compiles or writes: no input file (a positional word, `-` for stdin, `--`,
/// an `@argfile`), no `--emit`, `-o` or `--out-dir`. Any word it cannot account for as an option makes the call a build.
fn print_query_only(argv: &[String]) -> bool {
    let mut printed = false;
    let mut i = 0;
    while i < argv.len() {
        let word = argv[i].as_str();
        if word == "--print" {
            let Some(value) = argv.get(i + 1) else { return false };
            if !PURE_PRINT_VALUES.contains(&value.as_str()) {
                return false;
            }
            printed = true;
            i += 2;
        } else if let Some(value) = word.strip_prefix("--print=") {
            if !PURE_PRINT_VALUES.contains(&value) {
                return false;
            }
            printed = true;
            i += 1;
        } else if word == "--emit"
            || word.starts_with("--emit=")
            || word == "--out-dir"
            || word.starts_with("--out-dir=")
            || word.starts_with("-o")
            || word == "-"
            || word == "--"
            || word.starts_with('@')
        {
            // An output request, stdin, an end of options or an argfile: something is compiled or hidden.
            return false;
        } else if COMPILER_VALUE_OPTIONS.contains(&word) {
            i += 2;
        } else if word.starts_with('-') {
            i += 1;
        } else {
            return false;
        }
    }
    printed
}

impl ThinCommandPolicy {
    pub fn new(external_commands: &[ExternalCommand]) -> PolicyResult<Self> {
        Ok(Self { external: external_registrations(external_commands)? })
    }

    /// Classify a managed invocation.
    pub fn classify(&self, shim: &str, argv: &[String]) -> PolicyResult<CommandClassification> {
        if shim.is_empty() {
            return Err(PolicyError::plain("shim and string argv are required"));
        }
        let mut external: Option<&External> = None;
        let (mut selected, command): (Option<Capability>, Option<String>) = match shim {
            "cargo" => {
                let command = command_for_cargo(argv);
                let mut selected = cargo_capability(command, argv)?;
                if selected.is_none() {
                    if let Some(name) = command {
                        external = self.external.get(name);
                        selected = external.map(|e| e.capability);
                    }
                }
                (selected, command.map(str::to_string))
            }
            "rustup" => (rustup_capability(argv), argv.first().cloned()),
            "rustc" | "rustdoc" => (Some(compiler_capability(argv)), Some(shim.to_string())),
            _ => (None, None),
        };
        if command.as_deref() == Some("machete") && external.is_some() && has_flag(argv, "--fix") {
            selected = Some(WORKSPACE_WRITE);
        }
        // A registered cargo-ndk takes only the argv shapes the NDK policy knows.
        if command.as_deref() == Some("ndk") && external.is_some() {
            crate::ndk::parse_ndk_argv(argv)?;
        }
        let Some(capability) = selected else {
            return Err(PolicyError::coded(RK_UNKNOWN_COMMAND, format!("unregistered managed command: {shim} {}", argv.join(" ")).trim().to_string()));
        };
        Ok(CommandClassification {
            lane: capability.lane,
            workspace_access: capability.workspace_access,
            compile: capability.compile,
            artifact_write: capability.artifact_write,
            cache: capability.cache,
            resident_after_build: capability.resident_after_build,
            credential_stdin: capability.credential_stdin,
            changes_lockfile: changes_lockfile(shim, command.as_deref(), argv, capability),
            shim: shim.to_string(),
            command,
            argv: argv.to_vec(),
            external: external.is_some(),
            external_tool_id: external.map(|e| e.tool_id.clone()),
            external_digest: external.map(|e| e.digest.clone()),
            nested_override: false,
        })
    }

    /// Inside a managed parent, `metadata`/`tree` are analysis-only.
    pub fn classify_nested(&self, parent: Option<&CommandClassification>, shim: &str, argv: &[String]) -> PolicyResult<CommandClassification> {
        let selected = self.classify(shim, argv)?;
        if parent.is_none() {
            return Ok(selected);
        }
        if shim == "cargo" && matches!(selected.command.as_deref(), Some("metadata") | Some("tree")) {
            return Ok(CommandClassification {
                lane: ANALYSIS.lane,
                workspace_access: ANALYSIS.workspace_access,
                compile: false,
                artifact_write: false,
                cache: false,
                resident_after_build: false,
                credential_stdin: false,
                changes_lockfile: false,
                external: false,
                external_tool_id: None,
                external_digest: None,
                nested_override: true,
                ..selected
            });
        }
        Ok(selected)
    }
}
