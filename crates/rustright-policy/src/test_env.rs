//! Test environment declaration: the variables a repository lets reach its tests.
//!
//! The managed client sends Cargo requests without the caller's environment, so a test that reads a variable
//! set around `rustright cargo test` sees it unset. A repository that needs one commits a
//! `.rustright-test-env.json` (`{"schemaVersion": 1, "names": ["CUTRIGHT_FFMPEG"]}`) at its root, or at
//! the Cargo workspace root. The client forwards the caller's values for the declared names, and only for
//! runtime commands (`test`, `bench`, `run`, `nextest`). The broker reads the same declaration from the
//! workspace it resolved and refuses any forwarded name the declaration does not list. Names that are
//! broker-controlled or redirect code loading can never be declared. A declared name the caller has not set
//! is simply absent.
//!
//! The test inputs that only a host used to be able to forward (the ONNX Runtime library paths, the managed root
//! and the QA evidence of a test's fixture) are no longer hard-coded: a repository lists the names it forwards in
//! `forwardEnv` of its `.rustright/broker.json` ([`repository_forward_env`]). No `RUSTRIGHT_` name and no legacy RightKit spelling of a broker-owned name can be listed.

use std::fs;
use std::path::{Path, PathBuf};

use serde_json::Value;

use crate::adapter::{is_reserved_env_exact, is_reserved_env_key};

pub const TEST_ENV_FILE: &str = ".rustright-test-env.json";
// legacy RightKit spelling: removed by task L-1
const LEGACY_TEST_ENV_FILE: &str = ".rightkit-test-env.json";
/// The repository's broker declaration, read at the repository root.
pub const BROKER_FILE: &str = ".rustright/broker.json";
/// The key of [`BROKER_FILE`] that lists the names the host may forward to this repository's runtime commands.
pub const FORWARD_ENV_KEY: &str = "forwardEnv";
pub const RK_TEST_ENV_INVALID: &str = "RK_TEST_ENV_INVALID";
pub const RK_TEST_ENV_UNDECLARED: &str = "RK_TEST_ENV_UNDECLARED";
const MAX_NAMES: usize = 64;

/// A validated declaration and the file it came from.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct TestEnvDeclaration {
    pub path: PathBuf,
    pub names: Vec<String>,
}

/// Whether the Cargo command in `argv` runs the project's code: `test`, `bench`, `run` or `nextest`
/// (and the `t`/`r` aliases). A leading `+toolchain` is skipped; any other leading flag means no.
pub fn is_runtime_command(argv: &[String]) -> bool {
    let mut args = argv.iter().map(String::as_str).skip_while(|arg| arg.starts_with('+'));
    matches!(args.next(), Some("test" | "t" | "bench" | "run" | "r" | "nextest"))
}

fn name_ok(name: &str) -> bool {
    let mut chars = name.chars();
    matches!(chars.next(), Some(c) if c == '_' || c.is_ascii_alphabetic()) && chars.all(|c| c == '_' || c.is_ascii_alphanumeric())
}

/// The legacy RightKit spellings of the names the broker owns: the job and request identities, the control-plane roots, the
/// managed root and the markers its clients set. A repository's `forwardEnv` may not list them, so a build cannot be pointed
/// at a second build folder or forge a broker identity through the old spelling. RightKit's own QA variables are not here.
// legacy RightKit spelling: removed by task L-1
const LEGACY_BROKER_OWNED_NAMES: &[&str] = &[
    "RIGHTKIT_JOB_ID",
    "RIGHTKIT_PARENT_REQUEST_ID",
    "RIGHTKIT_PARENT_CAPABILITY_TOKEN",
    "RIGHTKIT_FORWARD_ENV",
    "RIGHTKIT_BUILD_BROKER_SOCKET",
    "RIGHTKIT_BUILD_BROKER_CONFIG",
    "RIGHTKIT_REQUEST_ID_FILE",
    "RIGHTKIT_CONTROL_ROOT",
    "RIGHTKIT_EXTERNAL_ROOT",
    "RIGHTKIT_DATA_ROOT",
    "RIGHTKIT_RUNTIME_ROOT",
    "RIGHTKIT_RUN_ROOT",
    "RIGHTKIT_MANAGED_ROOT",
    "RIGHTKIT_MANAGED_AGENT_SHIM",
    "RIGHTKIT_CALLING_GATE",
    "RIGHTKIT_GATE_RUN",
    "RIGHTKIT_CHECK_ADMISSION",
    "RIGHTKIT_SNAPSHOT_REQUEST",
    "RIGHTKIT_SNAPSHOT_ADMISSION",
    "RIGHTKIT_ADAPTER_ENV",
    "RIGHTKIT_ATTEST_NONCE",
    "RIGHTKIT_BUILD_PRIORITY",
    "RIGHTKIT_CANCEL_ON_DISCONNECT",
    "RIGHTKIT_CUTOVER_WAIT_MS",
    "RIGHTKIT_EXCLUSIVE",
    "RIGHTKIT_INPUT_MANIFEST",
    "RIGHTKIT_NATIVE_OPENSSL_CACHE",
    "RIGHTKIT_OUTPUT_ROOTS",
    "RIGHTKIT_QUIET_LEASE",
    "RIGHTKIT_RECONNECT_WAIT_MS",
    "RIGHTKIT_REQUIRE_WARM",
    "RIGHTKIT_UNDER_TEST",
];

/// Why `upper` (upper-cased) is refused whoever lists it, if it is: one that changes what a build compiles, links,
/// fetches or trusts (C flags, per-target compilers, pkg-config, git, ssh, proxies, CA bundles, SDK and NDK
/// locations), or one shaped like a credential (settled decision D4: credentials never travel).
fn refused_build_or_credential(upper: &str) -> Option<&'static str> {
    const BUILD_EXACT: &[&str] = &[
        "CFLAGS",
        "CXXFLAGS",
        "CPPFLAGS",
        "LDFLAGS",
        "OBJCFLAGS",
        "LIBCLANG_PATH",
        "CLANG_PATH",
        "LLVM_CONFIG_PATH",
        "JAVA_HOME",
        "HTTP_PROXY",
        "HTTPS_PROXY",
        "ALL_PROXY",
        "NO_PROXY",
        "SSL_CERT_FILE",
        "SSL_CERT_DIR",
        "CURL_CA_BUNDLE",
        "REQUESTS_CA_BUNDLE",
        "NODE_EXTRA_CA_CERTS",
        "PYTHONPATH",
        "PERL5LIB",
        "RUBYLIB",
        "CLASSPATH",
    ];
    const BUILD_PREFIXES: &[&str] = &["GIT_", "SSH_", "OPENSSL_", "PKG_CONFIG", "CC_", "CXX_", "AR_", "CFLAGS_", "CXXFLAGS_", "BINDGEN_", "ANDROID_", "NDK_", "CARGO_", "RUSTUP_", "DYLD_", "LD_"];
    // `<TARGET>_OPENSSL_*` (openssl-sys and libsqlite3-sys read the target-prefixed spelling first) selects the headers and
    // libraries a build links exactly as the bare name does, and the broker's own OpenSSL cache would then defer to it.
    // A hyphenated spelling is not an environment variable name, so `name_ok` already refuses it.
    if BUILD_EXACT.contains(&upper) || BUILD_PREFIXES.iter().any(|prefix| upper.starts_with(prefix)) || upper.contains("_OPENSSL_") || upper.ends_with("_DEPLOYMENT_TARGET") {
        return Some("it changes what a build compiles, links, fetches or trusts");
    }
    const SECRET_TOKENS: &[&str] = &["TOKEN", "SECRET", "PASSWORD", "PASSWD", "CREDENTIAL", "CREDENTIALS", "APIKEY", "AUTH", "COOKIE"];
    let parts: Vec<&str> = upper.split('_').collect();
    if parts.iter().any(|part| SECRET_TOKENS.contains(part)) || parts.windows(2).any(|pair| pair == ["API", "KEY"] || pair == ["ACCESS", "KEY"] || pair == ["PRIVATE", "KEY"]) {
        return Some("it looks like a credential, and credentials are never forwarded");
    }
    None
}

/// Why `upper` (upper-cased) is refused as a forwarded name whoever lists it: the broker sets it for every job, or the
/// build-affecting and credential shapes of [`refused_build_or_credential`].
fn refused_forward_name(upper: &str) -> Option<&'static str> {
    if crate::environment::is_delegated_runtime_environment(upper) || crate::environment::is_delegated_ambient_environment(upper) {
        return Some("the broker sets it for every job");
    }
    refused_build_or_credential(upper)
}

/// The only reserved names a host's `buildRules.forwardTestEnv` may list. A repository declaration can never name them, so
/// each needs the host's listing: an exported real managed root is never forwarded by accident. The managed root and QA
/// evidence point a test's own storage and evidence at its fixture (rustright#116); the ORT test library names point a
/// test at its runtime library. The Mac forwards the first two for Pulse today.
pub const HOST_FORWARDABLE_NAMES: &[&str] = &[
    "RUSTRIGHT_ORT_TEST_DYLIB",
    "RUSTRIGHT_ORT_TEST_DLL_DIR",
    "RUSTRIGHT_MANAGED_ROOT",
    "RUSTRIGHT_QA_EVIDENCE",
    // legacy RightKit spelling: removed by task L-1
    "RIGHTKIT_ORT_TEST_DYLIB",
    "RIGHTKIT_ORT_TEST_DLL_DIR",
    "RIGHTKIT_MANAGED_ROOT",
    "RIGHTKIT_QA_EVIDENCE",
];

/// Why `name` can never be forwarded to tests from the host's `buildRules.forwardTestEnv`, if it cannot: not a variable
/// name, broker-controlled (every `RUSTRIGHT_*` name included), or one of the managed Rust/Cargo or loader/compiler keys.
pub fn forbidden_forward_name(name: &str) -> Option<String> {
    if !name_ok(name) {
        return Some(format!("{name:?} is not an environment variable name"));
    }
    let upper = name.to_ascii_uppercase();
    // The host's own listing of these names is the one exception to the reserved prefixes (rustright#116).
    if HOST_FORWARDABLE_NAMES.contains(&upper.as_str()) {
        return None;
    }
    let managed = crate::environment::MANAGED_RUST_ENVIRONMENT_KEYS.contains(&upper.as_str());
    if is_reserved_env_key(name) || managed || crate::environment::is_forbidden_request_environment(&upper) {
        return Some(format!("{name:?} is broker-controlled or redirects code loading and cannot be forwarded"));
    }
    refused_forward_name(&upper).map(|why| format!("{name:?} cannot be forwarded: {why}"))
}

/// Why `name` cannot be forwarded when a repository's `forwardEnv` lists it, if it cannot. A repository names its own test
/// inputs, and RightKit's own QA variables are among them, but no `RUSTRIGHT_` name can be listed (the broker sets them,
/// and one such as the managed root would let a repository point a build at a second build folder), nor the legacy
/// RightKit spelling of a broker-owned name. Every other refusal of [`forbidden_forward_name`] applies unchanged.
pub fn forbidden_declared_forward_name(name: &str) -> Option<String> {
    if !name_ok(name) {
        return Some(format!("{name:?} is not an environment variable name"));
    }
    let upper = name.to_ascii_uppercase();
    if upper.starts_with("RUSTRIGHT_") {
        return Some(format!("{name:?} is a broker-owned RUSTRIGHT_ name and cannot be forwarded"));
    }
    // legacy RightKit spelling: removed by task L-1
    if LEGACY_BROKER_OWNED_NAMES.contains(&upper.as_str()) {
        return Some(format!("{name:?} is the legacy spelling of a broker-owned name and cannot be forwarded"));
    }
    let managed = crate::environment::MANAGED_RUST_ENVIRONMENT_KEYS.contains(&upper.as_str());
    if is_reserved_env_exact(name) || managed || crate::environment::is_forbidden_request_environment(&upper) {
        return Some(format!("{name:?} is broker-controlled or redirects code loading and cannot be forwarded"));
    }
    if set_by_broker_for_every_job(&upper) {
        return Some(format!("{name:?} is set by the broker for every job and cannot be forwarded"));
    }
    refused_build_or_credential(&upper).map(|why| format!("{name:?} cannot be forwarded: {why}"))
}

/// Whether the broker sets `upper` (upper-cased) for every job, other than under the `RIGHTKIT_` prefix, whose broker-owned
/// names are listed by [`LEGACY_BROKER_OWNED_NAMES`] so that RightKit's own QA variables stay forwardable.
fn set_by_broker_for_every_job(upper: &str) -> bool {
    // legacy RightKit spelling: removed by task L-1
    (crate::environment::is_delegated_runtime_environment(upper) && !upper.starts_with("RIGHTKIT_")) || crate::environment::is_delegated_ambient_environment(upper)
}

/// Parses one declaration file's text.
pub fn parse_declaration(text: &str) -> Result<Vec<String>, String> {
    let value: Value = serde_json::from_str(text).map_err(|e| format!("not JSON: {e}"))?;
    let object = value.as_object().ok_or("must be a JSON object")?;
    if let Some(key) = object.keys().find(|key| !matches!(key.as_str(), "schemaVersion" | "names")) {
        return Err(format!("unknown key {key:?}"));
    }
    if object.get("schemaVersion").and_then(Value::as_u64) != Some(1) {
        return Err("schemaVersion must be 1".into());
    }
    let names = object.get("names").and_then(Value::as_array).ok_or("names must be an array")?;
    if names.len() > MAX_NAMES {
        return Err(format!("at most {MAX_NAMES} names"));
    }
    let mut seen = Vec::new();
    for name in names {
        let name = name.as_str().ok_or("names must be strings")?;
        if !name_ok(name) {
            return Err(format!("{name:?} is not an environment variable name"));
        }
        if is_reserved_env_key(name) {
            return Err(format!("{name:?} is broker-controlled or redirects code loading and cannot be declared"));
        }
        // The same refusals as the host list (compilers, linkers, SDK roots, CMAKE_*, ...); the RUSTRIGHT_* names are
        // reserved above, so a declaration never reaches them.
        if let Some(why) = forbidden_forward_name(name) {
            return Err(format!("{why} (in a declaration)"));
        }
        if seen.iter().any(|s: &String| s.eq_ignore_ascii_case(name)) {
            return Err(format!("{name:?} is declared twice"));
        }
        seen.push(name.to_owned());
    }
    Ok(seen)
}

/// Parses a repository's broker file text and returns its `forwardEnv` names, empty when the key is absent. The other
/// keys belong to the broker and are not read here.
pub fn parse_forward_env(text: &str) -> Result<Vec<String>, String> {
    let value: Value = serde_json::from_str(text).map_err(|e| format!("not JSON: {e}"))?;
    let object = value.as_object().ok_or("must be a JSON object")?;
    let Some(list) = object.get(FORWARD_ENV_KEY) else {
        return Ok(Vec::new());
    };
    let names = list.as_array().ok_or("forwardEnv must be an array")?;
    if names.len() > MAX_NAMES {
        return Err(format!("at most {MAX_NAMES} names"));
    }
    let mut seen: Vec<String> = Vec::new();
    for name in names {
        let name = name.as_str().ok_or("forwardEnv names must be strings")?;
        if let Some(why) = forbidden_declared_forward_name(name) {
            return Err(format!("{why} (in forwardEnv)"));
        }
        if seen.iter().any(|s| s.eq_ignore_ascii_case(name)) {
            return Err(format!("{name:?} is listed twice in forwardEnv"));
        }
        seen.push(name.to_owned());
    }
    Ok(seen)
}

/// The names a repository declares in `forwardEnv` of its `.rustright/broker.json`, read from `root`. A repository with
/// no such file declares none; a malformed file is an error naming it.
pub fn repository_forward_env(root: &Path) -> Result<Vec<String>, String> {
    let path = root.join(BROKER_FILE);
    match fs::read_to_string(&path) {
        Ok(text) => parse_forward_env(&text).map_err(|e| format!("{}: {e}", path.display())),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(Vec::new()),
        Err(error) => Err(format!("{}: {error}", path.display())),
    }
}

/// The declaration file in `directory` and its text: the RustRight spelling when that file exists, else the legacy RightKit
/// spelling. `Ok(None)` when neither exists; `Err` names the file that could not be read.
fn read_declaration_file(directory: &Path) -> Result<Option<(PathBuf, String)>, String> {
    // legacy RightKit spelling: removed by task L-1
    for file in [TEST_ENV_FILE, LEGACY_TEST_ENV_FILE] {
        let path = directory.join(file);
        match fs::read_to_string(&path) {
            Ok(text) => return Ok(Some((path, text))),
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
            Err(error) => return Err(format!("{}: {error}", path.display())),
        }
    }
    Ok(None)
}

/// The nearest declaration from `start` up to and including `stop` (or only `start` when `stop` is not one
/// of its ancestors). `Ok(None)` when there is none; `Err` names the file when it is malformed.
pub fn find_declaration(start: &Path, stop: Option<&Path>) -> Result<Option<TestEnvDeclaration>, String> {
    let stop = stop.filter(|stop| start.starts_with(stop)).unwrap_or(start);
    for directory in start.ancestors() {
        if let Some((path, text)) = read_declaration_file(directory)? {
            let names = parse_declaration(&text).map_err(|e| format!("{}: {e}", path.display()))?;
            return Ok(Some(TestEnvDeclaration { path, names }));
        }
        if directory == stop {
            break;
        }
    }
    Ok(None)
}
