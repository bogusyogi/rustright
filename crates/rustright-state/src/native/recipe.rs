//! Pure OpenSSL recipe rules: Cargo.lock detection, override and
//! injection names, the full recipe key, the helper crate text and `cargo metadata` selection.
//! Nothing here touches the filesystem or spawns a process.

use serde::Serialize;
use serde_json::Value;
use std::collections::BTreeMap;

pub const OPENSSL_RECIPE_VERSION: u32 = 1;
pub const REQUIRED_LIBS: [&str; 2] = ["lib/libssl.lib", "lib/libcrypto.lib"];
const OVERRIDE_NAMES: [&str; 3] = ["OPENSSL_DIR", "OPENSSL_LIB_DIR", "OPENSSL_INCLUDE_DIR"];

/// Broker-owned pin for the sqlcipher trigger, whose consumer lock carries no `openssl-src`: the latest stable 300.x
/// release (OpenSSL 3.6.3, a supported 3.x line that SQLCipher builds against), published 2026 on crates.io.
/// The checksum is the registry index `cksum` (<https://index.crates.io/op/en/openssl-src>) and is the same one
/// RightKit's Cargo.lock records. The producer refuses any other resolved checksum. Bump both together, never one.
pub const SQLCIPHER_OPENSSL_SRC_VERSION: &str = "300.6.1+3.6.3";
pub const SQLCIPHER_OPENSSL_SRC_CHECKSUM: &str = "46eb8fb9fb3b61ce1c0f8a026c4c1a0714d3a9e138e7fbde78753ce2babc3846";

/// Why OpenSSL is provisioned. Named in the receipt; only the sqlcipher trigger enters the cache key.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Trigger {
    /// The consumer's lock resolves `openssl-src` (openssl-sys `vendored`); the lock supplies the version.
    OpensslSrc,
    /// `libsqlite3-sys` resolves with `bundled-sqlcipher` and without `bundled-sqlcipher-vendored-openssl`:
    /// its build script needs a system OpenSSL on Windows (libsqlite3-sys 0.38.2 build.rs:197-199).
    SqlcipherSystem,
}

impl Trigger {
    pub fn as_str(self) -> &'static str {
        match self {
            Trigger::OpensslSrc => "openssl-src",
            Trigger::SqlcipherSystem => "libsqlite3-sys:bundled-sqlcipher",
        }
    }
}

/// The pinned package the sqlcipher trigger builds.
pub fn sqlcipher_pinned_package() -> Package {
    Package { name: Some("openssl-src".to_string()), version: Some(SQLCIPHER_OPENSSL_SRC_VERSION.to_string()), checksum: Some(SQLCIPHER_OPENSSL_SRC_CHECKSUM.to_string()) }
}

/// Lock-level candidate test for the sqlcipher trigger: a Windows MSVC target and a `libsqlite3-sys` package.
/// The lock cannot show features, so `metadata_needs_system_sqlcipher` must confirm before anything is built.
pub fn detect_sqlcipher_candidate(lock_text: &str, triple: &str) -> Detection {
    if !recipe_applies(triple) {
        return Detection::Skipped("unsupported-target");
    }
    let packages = parse_cargo_lock_packages(lock_text);
    if !packages.iter().any(|p| p.name.as_deref() == Some("libsqlite3-sys")) {
        return Detection::Skipped("no-libsqlite3-sys");
    }
    Detection::Needed { open_ssl_src: sqlcipher_pinned_package(), cc: packages.iter().find(|p| p.name.as_deref() == Some("cc")).cloned() }
}

/// Environment as a sorted map, so every derived value is deterministic.
pub type Env = BTreeMap<String, String>;

/// One `[[package]]` entry of Cargo.lock.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Package {
    pub name: Option<String>,
    pub version: Option<String>,
    pub checksum: Option<String>,
}

/// Outcome of looking for the OpenSSL recipe in a lock file.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Detection {
    Skipped(&'static str),
    Needed { open_ssl_src: Package, cc: Option<Package> },
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Msvc {
    pub toolset: Option<String>,
    pub banner: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Perl {
    pub path: String,
    pub version: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Nasm {
    pub present: bool,
    pub version: Option<String>,
}

/// Toolchain facts that change OpenSSL's bytes. Field order is the on-disk order.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Toolchain {
    pub msvc: Option<Msvc>,
    pub sdk: Option<String>,
    pub perl: Option<Perl>,
    pub nasm: Nasm,
}

/// `opensslSrc` inside the recipe inputs: version and checksum only.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct SourceRef {
    pub version: Option<String>,
    pub checksum: Option<String>,
}

/// Recipe inputs in canonical field order. Serializing this struct yields the exact
/// bytes that are hashed, so keys stay stable.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Inputs {
    pub recipe: u32,
    #[serde(rename = "opensslSrc")]
    pub openssl_src: SourceRef,
    pub features: Vec<String>,
    pub target: String,
    pub msvc: Option<Msvc>,
    pub sdk: Option<String>,
    pub perl: Option<Perl>,
    pub nasm: Nasm,
    pub cc: Option<String>,
    /// Present only for non-lock triggers, so keys of the original `openssl-src` recipe are unchanged.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub trigger: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Derived {
    /// Full SHA-256 hex of the canonical inputs.
    pub key: String,
    /// First 16 hex characters: the directory name.
    pub key16: String,
    pub inputs: Inputs,
}

/// Feature selection read from `cargo metadata`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Selection {
    pub features: Vec<String>,
    pub open_ssl_sys_version: Option<String>,
}

/// `TARGET` as used in environment variable names: uppercase, dashes to underscores.
pub fn target_env_prefix(triple: &str) -> String {
    triple.to_uppercase().replace('-', "_")
}

/// Recipe lookup: only Windows MSVC has a recipe today.
fn recipe_applies(triple: &str) -> bool {
    triple.ends_with("-windows-msvc")
}

fn field(block: &str, name: &str) -> Option<String> {
    let prefix = format!("{name} = \"");
    block.lines().find_map(|line| {
        let rest = line.strip_prefix(prefix.as_str())?;
        let end = rest.find('"')?;
        Some(rest[..end].to_string())
    })
}

/// Parse Cargo.lock packages. The text before the first `[[package]]` is dropped.
pub fn parse_cargo_lock_packages(text: &str) -> Vec<Package> {
    let normalized = text.replace("\r\n", "\n");
    normalized.split("\n[[package]]\n").skip(1).map(|block| Package { name: field(block, "name"), version: field(block, "version"), checksum: field(block, "checksum") }).collect()
}

/// The `source` Cargo.lock records for a crate fetched from crates.io.
pub const CRATES_IO_REGISTRY_SOURCE: &str = "registry+https://github.com/rust-lang/crates.io-index";

/// The `source` of the one lock entry named `name` (`None` when absent, duplicated or without a source).
pub fn lock_package_source(lock_text: &str, name: &str) -> Option<String> {
    let normalized = lock_text.replace("\r\n", "\n");
    let mut found = normalized.split("\n[[package]]\n").skip(1).filter(|block| field(block, "name").as_deref() == Some(name));
    let block = found.next()?;
    if found.next().is_some() {
        return None;
    }
    field(block, "source")
}

/// Detect OpenSSL in Cargo.lock.
pub fn detect_openssl(lock_text: &str, triple: &str) -> Detection {
    if !recipe_applies(triple) {
        return Detection::Skipped("unsupported-target");
    }
    let packages = parse_cargo_lock_packages(lock_text);
    let mut sources = packages.iter().filter(|p| p.name.as_deref() == Some("openssl-src"));
    let first = sources.next().cloned();
    match (first, sources.next()) {
        (None, _) => Detection::Skipped("no-openssl-src"),
        (Some(_), Some(_)) => Detection::Skipped("multiple-openssl-src-versions"),
        (Some(open_ssl_src), None) => Detection::Needed { open_ssl_src, cc: packages.iter().find(|p| p.name.as_deref() == Some("cc")).cloned() },
    }
}

/// Find overrides: user-set OpenSSL variables, plain or target-prefixed.
pub fn find_overrides(environment: &Env, triple: &str) -> Vec<String> {
    let prefix = target_env_prefix(triple);
    environment
        .keys()
        .filter(|key| {
            let upper = key.to_uppercase();
            OVERRIDE_NAMES.iter().any(|name| upper == *name || upper == format!("{prefix}_{name}"))
        })
        .cloned()
        .collect()
}

/// Injection environment: target-prefixed variables that point `openssl-sys` at the cache.
pub fn injection_environment(triple: &str, directory: &str) -> Env {
    let prefix = target_env_prefix(triple);
    Env::from([(format!("{prefix}_OPENSSL_DIR"), directory.to_string()), (format!("{prefix}_OPENSSL_NO_VENDOR"), "1".to_string()), (format!("{prefix}_OPENSSL_STATIC"), "1".to_string())])
}

/// Derive the recipe key. Features are sorted, so their order does not change the key.
pub fn derive_key(source: &Package, features: &[String], target: &str, toolchain: &Toolchain, cc_version: Option<&str>) -> Derived {
    derive_key_for(source, features, target, toolchain, cc_version, Trigger::OpensslSrc)
}

/// [`derive_key`] with the trigger. `SqlcipherSystem` enters the key; the pinned version and checksum already do via `source`.
pub fn derive_key_for(source: &Package, features: &[String], target: &str, toolchain: &Toolchain, cc_version: Option<&str>, trigger: Trigger) -> Derived {
    let mut features = features.to_vec();
    features.sort();
    let inputs = Inputs {
        recipe: OPENSSL_RECIPE_VERSION,
        openssl_src: SourceRef { version: source.version.clone(), checksum: source.checksum.clone() },
        features,
        target: target.to_string(),
        msvc: toolchain.msvc.clone(),
        sdk: toolchain.sdk.clone(),
        perl: toolchain.perl.clone(),
        nasm: toolchain.nasm.clone(),
        cc: cc_version.map(str::to_string),
        trigger: (trigger != Trigger::OpensslSrc).then(|| trigger.as_str().to_string()),
    };
    let canonical = serde_json::to_string(&inputs).unwrap_or_default();
    let key = rustright_core::sha256_hex(canonical.as_bytes());
    let key16 = key[..16].to_string();
    Derived { key, key16, inputs }
}

/// Render the helper crate: the throwaway crate whose build script runs `openssl-src`.
/// Returns `(relative path, contents)` pairs.
pub fn render_helper_crate(source_version: &str, features: &[String], cc_version: Option<&str>) -> Vec<(&'static str, String)> {
    let feature_list = features.iter().map(|name| format!("\"{name}\"")).collect::<Vec<_>>().join(", ");
    let cc_line = cc_version.map(|version| format!("cc = \"={version}\"\n")).unwrap_or_default();
    let cargo_toml = format!(
        "[package]\nname = \"rk-openssl-producer\"\nversion = \"0.0.0\"\nedition = \"2021\"\nbuild = \"build.rs\"\npublish = false\n\n[workspace]\n\n[build-dependencies]\nopenssl-src = {{ version = \"={source_version}\", features = [{feature_list}] }}\n{cc_line}"
    );
    vec![("Cargo.toml", cargo_toml), ("src/lib.rs", String::new()), ("build.rs", BUILD_RS.to_string())]
}

const BUILD_RS: &str = r#"use std::{env, fs, path::{Path, PathBuf}};
fn copy_dir(src: &Path, dst: &Path) {
    fs::create_dir_all(dst).unwrap();
    for entry in fs::read_dir(src).unwrap() {
        let entry = entry.unwrap();
        let to = dst.join(entry.file_name());
        if entry.file_type().unwrap().is_dir() { copy_dir(&entry.path(), &to); } else { fs::copy(entry.path(), to).unwrap(); }
    }
}
fn main() {
    println!("cargo:rerun-if-env-changed=RK_OPENSSL_DEST");
    let dest = PathBuf::from(env::var("RK_OPENSSL_DEST").expect("RK_OPENSSL_DEST"));
    let out = PathBuf::from(env::var("OUT_DIR").unwrap());
    let target = env::var("TARGET").unwrap();
    let host = env::var("HOST").unwrap();
    let artifacts = openssl_src::Build::new().out_dir(&out).target(&target).host(&host).build();
    copy_dir(artifacts.include_dir(), &dest.join("include"));
    copy_dir(artifacts.lib_dir(), &dest.join("lib"));
}
"#;

fn package_field<'a>(packages: &'a [Value], id: &str, field: &str) -> Option<&'a str> {
    packages.iter().find(|p| p.get("id").and_then(Value::as_str) == Some(id))?.get(field)?.as_str()
}

fn node_name<'a>(packages: &'a [Value], node: &Value) -> Option<&'a str> {
    package_field(packages, node.get("id")?.as_str()?, "name")
}

/// Whether `cargo metadata` resolves a `libsqlite3-sys` that links a system OpenSSL on Windows: `bundled-sqlcipher`
/// enabled (build_bundled, libsqlite3-sys 0.38.2 build.rs:118-123) and `bundled-sqlcipher-vendored-openssl` not
/// (that feature brings openssl-sys/vendored, which `detect_openssl` already handles). Plain `sqlcipher` goes to
/// `build_linked` (build.rs:84-98), which never reads OPENSSL_DIR, so it does not trigger. Metadata only.
pub fn metadata_needs_system_sqlcipher(metadata: &Value) -> bool {
    let packages: &[Value] = metadata.get("packages").and_then(Value::as_array).map(Vec::as_slice).unwrap_or(&[]);
    let nodes: &[Value] = metadata.pointer("/resolve/nodes").and_then(Value::as_array).map(Vec::as_slice).unwrap_or(&[]);
    nodes.iter().filter(|node| node_name(packages, node) == Some("libsqlite3-sys")).any(|node| {
        let has = |name: &str| node.get("features").and_then(Value::as_array).is_some_and(|items| items.iter().any(|item| item.as_str() == Some(name)));
        has("bundled-sqlcipher") && !has("bundled-sqlcipher-vendored-openssl")
    })
}

/// Parse the metadata selection: enabled `openssl-src` features and the `openssl-sys` version.
pub fn parse_metadata_selection(metadata: &Value) -> Option<Selection> {
    let packages: &[Value] = metadata.get("packages").and_then(Value::as_array).map(Vec::as_slice).unwrap_or(&[]);
    let nodes: &[Value] = metadata.pointer("/resolve/nodes").and_then(Value::as_array).map(Vec::as_slice).unwrap_or(&[]);
    let source = nodes.iter().find(|node| node_name(packages, node) == Some("openssl-src"))?;
    let sys = nodes.iter().find(|node| node_name(packages, node) == Some("openssl-sys"));
    let mut features: Vec<String> = source.get("features").and_then(Value::as_array).map(|items| items.iter().filter_map(Value::as_str).map(str::to_string).collect()).unwrap_or_default();
    features.sort();
    let open_ssl_sys_version = sys.and_then(|node| node.get("id")).and_then(Value::as_str).and_then(|id| package_field(packages, id, "version")).map(str::to_string);
    Some(Selection { features, open_ssl_sys_version })
}
