//! `rustright deps` and `rustright profiles`: read-only workspace reports (issue #38).
//!
//! `deps` prints the duplicate-version facts from `Cargo.lock` (which crate is built in several versions and
//! which packages pull each one in) and, when given `cargo metadata` output with `--metadata FILE` (`-` for
//! standard input), the feature-union facts: packages whose enabled features are the union of what several
//! dependents asked for, so a dependent builds with features it never requested.
//!
//! `profiles` prints the effective settings of every Cargo profile the workspace defines, resolved through
//! `inherits` from Cargo's built-in defaults, and which settings differ between profiles. Profiles come from
//! the workspace root `Cargo.toml` and the `.cargo/config.toml` files above the directory (a nearer config
//! overrides a farther one, and any config overrides the manifest, as Cargo does).
//!
//! Neither command runs Cargo, writes anything, or talks to the broker, so both work with no usable build.
//! The `cargo metadata` input is produced by the caller, through the managed `cargo`.
//!
//! The TOML reading is deliberately small: line-based, scalar values of `[profile.<name>]` tables only. Nested
//! override tables (`package.*`, `build-override`) are listed by name, never merged.

use serde_json::{json, Value};
use std::collections::{BTreeMap, BTreeSet};
use std::io::{Read, Write};
use std::path::{Path, PathBuf};

const DEPS_USAGE: &str = "rustright: usage: rustright deps [--json] [--workspace DIR] [--metadata FILE|-]";
const PROFILES_USAGE: &str = "rustright: usage: rustright profiles [--json] [--workspace DIR]";

// ---------------------------------------------------------------------------------------------------------
// Cargo.lock: duplicate versions
// ---------------------------------------------------------------------------------------------------------

/// A dependency entry of a lock package: `name`, `name version` or `name version (source)`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct LockDep {
    pub name: String,
    pub version: Option<String>,
    pub source: Option<String>,
}

/// One `[[package]]` of a `Cargo.lock`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct LockPackage {
    pub name: String,
    pub version: String,
    /// Absent for workspace members and path dependencies.
    pub source: Option<String>,
    pub dependencies: Vec<LockDep>,
}

fn quoted(value: &str) -> Option<String> {
    let value = value.trim();
    let inner = value.strip_prefix('"')?.strip_suffix('"')?;
    Some(inner.to_owned())
}

fn parse_lock_dep(entry: &str) -> Option<LockDep> {
    let text = entry.trim().trim_end_matches(',').trim();
    let text = quoted(text)?;
    let mut parts = text.splitn(3, ' ');
    let name = parts.next().filter(|name| !name.is_empty())?.to_owned();
    let version = parts.next().map(str::to_owned);
    let source = parts.next().map(|source| source.trim().trim_start_matches('(').trim_end_matches(')').to_owned());
    Some(LockDep { name, version, source })
}

/// Parses the `[[package]]` tables of a `Cargo.lock`. Unknown keys and other tables are skipped.
pub fn parse_lock(text: &str) -> Vec<LockPackage> {
    let mut packages: Vec<LockPackage> = Vec::new();
    let mut open = false;
    let mut in_dependencies = false;
    for raw in text.lines() {
        let line = raw.trim();
        if in_dependencies {
            if line.starts_with(']') {
                in_dependencies = false;
            } else if let (true, Some(dep)) = (open, parse_lock_dep(line)) {
                if let Some(package) = packages.last_mut() {
                    package.dependencies.push(dep);
                }
            }
            continue;
        }
        if line == "[[package]]" {
            packages.push(LockPackage { name: String::new(), version: String::new(), source: None, dependencies: Vec::new() });
            open = true;
            continue;
        }
        if line.starts_with('[') {
            open = false;
            continue;
        }
        if !open {
            continue;
        }
        let Some((key, value)) = line.split_once('=') else { continue };
        let Some(package) = packages.last_mut() else { continue };
        match key.trim() {
            "name" => package.name = quoted(value).unwrap_or_default(),
            "version" => package.version = quoted(value).unwrap_or_default(),
            "source" => package.source = quoted(value),
            "dependencies" => {
                let value = value.trim();
                // `dependencies = []` on one line is an empty list; anything else opens a multi-line list.
                in_dependencies = value.starts_with('[') && !value.contains(']');
            }
            _ => {}
        }
    }
    packages.retain(|package| !package.name.is_empty());
    packages
}

/// `registry`, `git` or `path` for a lock source (`None` is a path or workspace member).
pub fn source_kind(source: Option<&str>) -> &'static str {
    match source {
        None => "path",
        Some(text) if text.starts_with("git+") => "git",
        Some(text) if text.starts_with("registry+") || text.starts_with("sparse+") => "registry",
        Some(_) => "other",
    }
}

/// One version of a crate that is present more than once.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DuplicateVersion {
    pub version: String,
    pub source_kind: &'static str,
    /// `name version` of each package that depends on this version, sorted.
    pub dependents: Vec<String>,
}

/// A crate built in more than one version.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DuplicateCrate {
    pub name: String,
    pub versions: Vec<DuplicateVersion>,
}

/// Crates that appear in more than one `(version, source)`, sorted by name, each version with its dependents.
pub fn duplicates(packages: &[LockPackage]) -> Vec<DuplicateCrate> {
    let mut by_name: BTreeMap<&str, Vec<&LockPackage>> = BTreeMap::new();
    for package in packages {
        by_name.entry(package.name.as_str()).or_default().push(package);
    }
    let mut found = Vec::new();
    for (name, group) in by_name {
        let distinct: BTreeSet<(&str, Option<&str>)> = group.iter().map(|package| (package.version.as_str(), package.source.as_deref())).collect();
        if distinct.len() < 2 {
            continue;
        }
        let mut versions: Vec<DuplicateVersion> = group
            .iter()
            .map(|target| {
                let mut dependents: BTreeSet<String> = BTreeSet::new();
                for package in packages {
                    let wanted = package
                        .dependencies
                        .iter()
                        .any(|dep| dep.name == name && dep.version.as_deref() == Some(target.version.as_str()) && dep.source.as_deref().is_none_or(|source| Some(source) == target.source.as_deref()));
                    if wanted {
                        dependents.insert(format!("{} {}", package.name, package.version));
                    }
                }
                DuplicateVersion { version: target.version.clone(), source_kind: source_kind(target.source.as_deref()), dependents: dependents.into_iter().collect() }
            })
            .collect();
        versions.sort_by(|left, right| left.version.cmp(&right.version).then(left.source_kind.cmp(right.source_kind)));
        found.push(DuplicateCrate { name: name.to_owned(), versions });
    }
    found
}

// ---------------------------------------------------------------------------------------------------------
// cargo metadata: feature union
// ---------------------------------------------------------------------------------------------------------

/// What one dependent asked of a package.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Requester {
    /// `name version` of the dependent.
    pub package: String,
    pub features: Vec<String>,
    pub default_features: bool,
}

/// A package whose enabled features are a union over dependents that asked for different things.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct UnifiedFeatures {
    pub name: String,
    pub version: String,
    /// The features cargo enabled for the package, after unification.
    pub enabled: Vec<String>,
    pub requesters: Vec<Requester>,
}

fn strings(value: Option<&Value>) -> Vec<String> {
    let mut items: Vec<String> = value.and_then(Value::as_array).map(|array| array.iter().filter_map(Value::as_str).map(str::to_owned).collect()).unwrap_or_default();
    items.sort();
    items.dedup();
    items
}

/// Feature-union facts from `cargo metadata --format-version 1` output: only packages with at least two
/// dependents that asked for different features (or different default-features choice).
pub fn feature_union(metadata: &Value) -> Result<Vec<UnifiedFeatures>, String> {
    let packages = metadata.get("packages").and_then(Value::as_array).ok_or("metadata has no \"packages\" array (is this `cargo metadata --format-version 1` output?)")?;
    let nodes = metadata.get("resolve").and_then(|resolve| resolve.get("nodes")).and_then(Value::as_array).ok_or("metadata has no resolve graph (run `cargo metadata` without --no-deps)")?;
    let mut by_id: BTreeMap<&str, &Value> = BTreeMap::new();
    for package in packages {
        if let Some(id) = package.get("id").and_then(Value::as_str) {
            by_id.insert(id, package);
        }
    }
    let label = |id: &str| -> String {
        match by_id.get(id) {
            Some(package) => format!("{} {}", package.get("name").and_then(Value::as_str).unwrap_or("?"), package.get("version").and_then(Value::as_str).unwrap_or("?")),
            None => id.to_owned(),
        }
    };
    let mut enabled: BTreeMap<&str, Vec<String>> = BTreeMap::new();
    let mut requesters: BTreeMap<&str, Vec<Requester>> = BTreeMap::new();
    for node in nodes {
        let Some(id) = node.get("id").and_then(Value::as_str) else { continue };
        enabled.insert(id, strings(node.get("features")));
        let Some(dependent) = by_id.get(id) else { continue };
        let declarations = dependent.get("dependencies").and_then(Value::as_array).cloned().unwrap_or_default();
        for edge in node.get("deps").and_then(Value::as_array).into_iter().flatten() {
            let Some(target_id) = edge.get("pkg").and_then(Value::as_str) else { continue };
            let Some(target) = by_id.get(target_id) else { continue };
            let target_name = target.get("name").and_then(Value::as_str).unwrap_or("");
            let mut features: Vec<String> = Vec::new();
            let mut default_features = false;
            let mut declared = false;
            for declaration in declarations.iter().filter(|declaration| declaration.get("name").and_then(Value::as_str) == Some(target_name)) {
                declared = true;
                features.extend(strings(declaration.get("features")));
                default_features |= declaration.get("uses_default_features").and_then(Value::as_bool).unwrap_or(true);
            }
            if !declared {
                continue;
            }
            features.sort();
            features.dedup();
            requesters.entry(target_id).or_default().push(Requester { package: label(id), features, default_features });
        }
    }
    let mut found = Vec::new();
    for (id, mut list) in requesters {
        list.sort_by(|left, right| left.package.cmp(&right.package));
        list.dedup();
        let differs = list.windows(2).any(|pair| pair[0].features != pair[1].features || pair[0].default_features != pair[1].default_features);
        if list.len() < 2 || !differs {
            continue;
        }
        let Some(package) = by_id.get(id) else { continue };
        found.push(UnifiedFeatures {
            name: package.get("name").and_then(Value::as_str).unwrap_or("?").to_owned(),
            version: package.get("version").and_then(Value::as_str).unwrap_or("?").to_owned(),
            enabled: enabled.get(id).cloned().unwrap_or_default(),
            requesters: list,
        });
    }
    found.sort_by(|left, right| left.name.cmp(&right.name).then(left.version.cmp(&right.version)));
    Ok(found)
}

// ---------------------------------------------------------------------------------------------------------
// The dependency report
// ---------------------------------------------------------------------------------------------------------

/// Everything `rustright deps` prints.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DepsReport {
    pub lock_path: String,
    pub packages: usize,
    pub duplicates: Vec<DuplicateCrate>,
    /// `None` when no metadata was given.
    pub features: Option<Vec<UnifiedFeatures>>,
}

/// The nearest `file_name` at or above `start`.
pub fn find_upwards(start: &Path, file_name: &str) -> Option<PathBuf> {
    start.ancestors().map(|dir| dir.join(file_name)).find(|candidate| candidate.is_file())
}

/// Builds the report from lock text and optional metadata text.
pub fn build_deps_report(lock_path: &str, lock_text: &str, metadata: Option<&str>) -> Result<DepsReport, String> {
    let packages = parse_lock(lock_text);
    let features = match metadata {
        None => None,
        Some(text) => {
            let value: Value = serde_json::from_str(text).map_err(|error| format!("metadata is not JSON: {error}"))?;
            Some(feature_union(&value)?)
        }
    };
    Ok(DepsReport { lock_path: lock_path.to_owned(), packages: packages.len(), duplicates: duplicates(&packages), features })
}

/// The text form of a [`DepsReport`].
pub fn render_deps_text(report: &DepsReport) -> String {
    let mut lines = vec![format!("dependencies: {} ({} packages)", report.lock_path, report.packages)];
    if report.duplicates.is_empty() {
        lines.push("duplicate versions: none".to_owned());
    } else {
        lines.push(format!("duplicate versions: {} crates", report.duplicates.len()));
        for duplicate in &report.duplicates {
            lines.push(format!("  {}", duplicate.name));
            for version in &duplicate.versions {
                let dependents = if version.dependents.is_empty() { "no dependents".to_owned() } else { format!("used by {}", version.dependents.join(", ")) };
                lines.push(format!("    {} ({}): {dependents}", version.version, version.source_kind));
            }
        }
    }
    match &report.features {
        None => lines.push("feature union: not computed (pass --metadata FILE with `cargo metadata --format-version 1` output, or - for stdin)".to_owned()),
        Some(unified) if unified.is_empty() => lines.push("feature union: no package is built with features its dependents did not all ask for".to_owned()),
        Some(unified) => {
            lines.push(format!("feature union: {} packages are built with the union of different requests", unified.len()));
            for item in unified {
                lines.push(format!("  {} {}: enabled [{}]", item.name, item.version, item.enabled.join(", ")));
                for requester in &item.requesters {
                    let default = if requester.default_features { "default" } else { "no-default" };
                    lines.push(format!("    {} asks {} + [{}]", requester.package, default, requester.features.join(", ")));
                }
            }
        }
    }
    lines.join("\n")
}

/// The JSON form of a [`DepsReport`].
pub fn render_deps_json(report: &DepsReport) -> Value {
    json!({
        "lock": report.lock_path,
        "packages": report.packages,
        "duplicates": report.duplicates.iter().map(|duplicate| json!({
            "name": duplicate.name,
            "versions": duplicate.versions.iter().map(|version| json!({
                "version": version.version,
                "source": version.source_kind,
                "dependents": version.dependents,
            })).collect::<Vec<_>>(),
        })).collect::<Vec<_>>(),
        "featureUnion": report.features.as_ref().map(|unified| unified.iter().map(|item| json!({
            "name": item.name,
            "version": item.version,
            "enabled": item.enabled,
            "requesters": item.requesters.iter().map(|requester| json!({
                "package": requester.package,
                "features": requester.features,
                "defaultFeatures": requester.default_features,
            })).collect::<Vec<_>>(),
        })).collect::<Vec<_>>()),
    })
}

#[derive(Debug, Default, PartialEq, Eq)]
struct CommonArgs {
    json: bool,
    workspace: Option<String>,
    metadata: Option<String>,
}

fn parse_common(args: &[String], allow_metadata: bool) -> Option<CommonArgs> {
    let mut parsed = CommonArgs::default();
    let mut iter = args.iter();
    while let Some(arg) = iter.next() {
        match arg.as_str() {
            "--json" if !parsed.json => parsed.json = true,
            "--workspace" if parsed.workspace.is_none() => parsed.workspace = Some(iter.next().filter(|value| !value.is_empty())?.clone()),
            "--metadata" if allow_metadata && parsed.metadata.is_none() => parsed.metadata = Some(iter.next().filter(|value| !value.is_empty())?.clone()),
            _ => return None,
        }
    }
    Some(parsed)
}

/// `rustright deps` with the directory and standard input given; `args` excludes `deps`.
pub fn run_deps(args: &[String], cwd: &Path, stdin: &mut dyn Read, out: &mut dyn Write, err: &mut dyn Write) -> i32 {
    let Some(parsed) = parse_common(args, true) else {
        let _ = writeln!(err, "{DEPS_USAGE}");
        return crate::cli::EXIT_FAILURE;
    };
    let start = parsed.workspace.as_deref().map(PathBuf::from).unwrap_or_else(|| cwd.to_path_buf());
    let Some(lock) = find_upwards(&start, "Cargo.lock") else {
        let _ = writeln!(err, "rustright: no Cargo.lock at or above {}", start.display());
        return 1;
    };
    let lock_text = match std::fs::read_to_string(&lock) {
        Ok(text) => text,
        Err(error) => {
            let _ = writeln!(err, "rustright: cannot read {}: {error}", lock.display());
            return 1;
        }
    };
    let metadata = match parsed.metadata.as_deref() {
        None => None,
        Some("-") => {
            let mut text = String::new();
            match stdin.read_to_string(&mut text) {
                Ok(_) => Some(text),
                Err(error) => {
                    let _ = writeln!(err, "rustright: cannot read metadata from standard input: {error}");
                    return 1;
                }
            }
        }
        Some(path) => match std::fs::read_to_string(path) {
            Ok(text) => Some(text),
            Err(error) => {
                let _ = writeln!(err, "rustright: cannot read metadata {path}: {error}");
                return 1;
            }
        },
    };
    match build_deps_report(&lock.display().to_string(), &lock_text, metadata.as_deref()) {
        Ok(report) => {
            let _ = if parsed.json { writeln!(out, "{}", render_deps_json(&report)) } else { writeln!(out, "{}", render_deps_text(&report)) };
            0
        }
        Err(error) => {
            let _ = writeln!(err, "rustright: {error}");
            1
        }
    }
}

/// Entry point for `rustright deps ...` on the real directory and streams; `args` excludes `deps`.
pub fn deps_main(args: &[String]) -> i32 {
    let cwd = std::env::current_dir().unwrap_or_default();
    run_deps(args, &cwd, &mut std::io::stdin().lock(), &mut std::io::stdout().lock(), &mut std::io::stderr().lock())
}

// ---------------------------------------------------------------------------------------------------------
// Profiles
// ---------------------------------------------------------------------------------------------------------

/// The settings of the profile keys the report compares, in report order.
pub const PROFILE_KEYS: [&str; 10] = ["opt-level", "debug", "debug-assertions", "overflow-checks", "lto", "panic", "incremental", "codegen-units", "strip", "split-debuginfo"];

/// A profile as written in one file: its own settings and the names of nested override tables.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ProfileSource {
    pub settings: BTreeMap<String, String>,
    /// For example `package."*"` or `build-override`.
    pub overrides: BTreeSet<String>,
}

/// Cargo's documented defaults for a built-in profile (`dev`/`release`; `test` and `bench` inherit).
pub fn builtin_defaults(name: &str) -> Option<BTreeMap<String, String>> {
    let pairs: &[(&str, &str)] = match name {
        "dev" => &[
            ("opt-level", "0"),
            ("debug", "true"),
            ("debug-assertions", "true"),
            ("overflow-checks", "true"),
            ("lto", "false"),
            ("panic", "unwind"),
            ("incremental", "true"),
            ("codegen-units", "256"),
            ("strip", "none"),
        ],
        "release" => &[
            ("opt-level", "3"),
            ("debug", "false"),
            ("debug-assertions", "false"),
            ("overflow-checks", "false"),
            ("lto", "false"),
            ("panic", "unwind"),
            ("incremental", "false"),
            ("codegen-units", "16"),
            ("strip", "none"),
        ],
        _ => return None,
    };
    Some(pairs.iter().map(|(key, value)| ((*key).to_owned(), (*value).to_owned())).collect())
}

/// The profile a built-in profile inherits when it does not say (`test` from `dev`, `bench` from `release`).
fn builtin_parent(name: &str) -> Option<&'static str> {
    match name {
        "test" => Some("dev"),
        "bench" => Some("release"),
        _ => None,
    }
}

/// Removes a trailing `# comment` that is not inside a string.
fn strip_comment(line: &str) -> &str {
    let mut quote: Option<char> = None;
    for (index, ch) in line.char_indices() {
        match (quote, ch) {
            (None, '"') | (None, '\'') => quote = Some(ch),
            (Some(open), c) if c == open => quote = None,
            (None, '#') => return &line[..index],
            _ => {}
        }
    }
    line
}

/// A scalar TOML value as plain text: strings unquoted, everything else as written.
fn scalar(value: &str) -> String {
    let value = strip_comment(value).trim();
    for quote in ['"', '\''] {
        if let Some(inner) = value.strip_prefix(quote).and_then(|rest| rest.strip_suffix(quote)) {
            return inner.to_owned();
        }
    }
    value.to_owned()
}

fn profile_table_parts(header: &str) -> Option<(String, Option<String>)> {
    // `profile.<name>` or `profile.<name>.<rest>`; the name may be quoted.
    let rest = header.strip_prefix("profile.")?;
    let (name, tail) = match rest.strip_prefix('"') {
        Some(quoted_rest) => {
            let end = quoted_rest.find('"')?;
            (&quoted_rest[..end], quoted_rest[end + 1..].strip_prefix('.'))
        }
        None => match rest.split_once('.') {
            Some((name, tail)) => (name, Some(tail)),
            None => (rest, None),
        },
    };
    (!name.is_empty()).then(|| (name.to_owned(), tail.map(str::to_owned)))
}

/// The `[profile.<name>]` tables of one Cargo.toml or config.toml: scalar settings plus override table names.
/// Also reads dotted keys under a bare `[profile]` table (`release.opt-level = 3`).
pub fn parse_profiles(text: &str) -> BTreeMap<String, ProfileSource> {
    let mut profiles: BTreeMap<String, ProfileSource> = BTreeMap::new();
    // None: not in a profile table. Some((name, true)): inside a nested override table, settings ignored.
    let mut current: Option<(String, bool)> = None;
    let mut bare_profile = false;
    for raw in text.lines() {
        let line = strip_comment(raw).trim();
        if line.is_empty() {
            continue;
        }
        if line.starts_with('[') && !line.starts_with("[[") {
            let header = line.trim_start_matches('[').trim_end_matches(']').trim();
            bare_profile = header == "profile";
            current = match profile_table_parts(header) {
                Some((name, None)) => {
                    profiles.entry(name.clone()).or_default();
                    Some((name, false))
                }
                Some((name, Some(tail))) => {
                    profiles.entry(name.clone()).or_default().overrides.insert(tail);
                    Some((name, true))
                }
                None => None,
            };
            continue;
        }
        if line.starts_with("[[") {
            current = None;
            bare_profile = false;
            continue;
        }
        let Some((key, value)) = line.split_once('=') else { continue };
        let key = key.trim().trim_matches('"');
        if bare_profile {
            if let Some((name, setting)) = key.split_once('.') {
                if !setting.contains('.') {
                    profiles.entry(name.to_owned()).or_default().settings.insert(setting.to_owned(), scalar(value));
                } else {
                    profiles.entry(name.to_owned()).or_default().overrides.insert(setting.split('.').next().unwrap_or(setting).to_owned());
                }
            }
            continue;
        }
        if let Some((name, nested)) = &current {
            if *nested {
                continue;
            }
            if key.contains('.') {
                profiles.entry(name.clone()).or_default().overrides.insert(key.split('.').next().unwrap_or(key).to_owned());
            } else {
                profiles.entry(name.clone()).or_default().settings.insert(key.to_owned(), scalar(value));
            }
        }
    }
    profiles
}

/// Merges `top` over `base`: a later file's settings win, override names accumulate.
fn overlay(base: &mut BTreeMap<String, ProfileSource>, top: BTreeMap<String, ProfileSource>) {
    for (name, source) in top {
        let entry = base.entry(name).or_default();
        entry.settings.extend(source.settings);
        entry.overrides.extend(source.overrides);
    }
}

/// One profile with its settings resolved through `inherits`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct EffectiveProfile {
    pub name: String,
    pub inherits: Option<String>,
    /// Every setting in [`PROFILE_KEYS`] that has a value after resolution (plus any other key written).
    pub settings: BTreeMap<String, String>,
    /// Keys the workspace wrote for this profile itself (the rest come from inheritance or Cargo's defaults).
    pub explicit: BTreeSet<String>,
    pub overrides: BTreeSet<String>,
}

fn resolve(name: &str, sources: &BTreeMap<String, ProfileSource>, depth: usize) -> Result<(BTreeMap<String, String>, Option<String>), String> {
    if depth > 16 {
        return Err(format!("profile {name}: inherits chain too deep or cyclic"));
    }
    let own = sources.get(name);
    let parent = own.and_then(|source| source.settings.get("inherits").cloned()).or_else(|| builtin_parent(name).map(str::to_owned));
    let mut settings = match (&parent, builtin_defaults(name)) {
        (_, Some(defaults)) if own.and_then(|source| source.settings.get("inherits")).is_none() => defaults,
        (Some(parent), _) => resolve(parent, sources, depth + 1)?.0,
        (None, Some(defaults)) => defaults,
        (None, None) => return Err(format!("profile {name}: custom profile without `inherits`")),
    };
    if let Some(source) = own {
        for (key, value) in &source.settings {
            if key != "inherits" {
                settings.insert(key.clone(), value.clone());
            }
        }
    }
    Ok((settings, parent))
}

/// Effective settings of the four built-in profiles and every profile written in `sources`, sorted by name
/// with the built-ins first. A profile that cannot be resolved is returned in the error list, not dropped.
pub fn effective_profiles(sources: &BTreeMap<String, ProfileSource>) -> (Vec<EffectiveProfile>, Vec<String>) {
    let mut names: Vec<String> = ["dev", "release", "test", "bench"].iter().map(|name| (*name).to_owned()).collect();
    let custom: Vec<String> = sources.keys().filter(|name| !names.contains(name)).cloned().collect();
    names.extend(custom);
    let (mut profiles, mut errors) = (Vec::new(), Vec::new());
    for name in names {
        match resolve(&name, sources, 0) {
            Ok((settings, parent)) => {
                let own = sources.get(&name);
                profiles.push(EffectiveProfile {
                    inherits: own.and_then(|source| source.settings.get("inherits").cloned()).or(parent),
                    explicit: own.map(|source| source.settings.keys().filter(|key| *key != "inherits").cloned().collect()).unwrap_or_default(),
                    overrides: own.map(|source| source.overrides.clone()).unwrap_or_default(),
                    settings,
                    name,
                });
            }
            Err(error) => errors.push(error),
        }
    }
    (profiles, errors)
}

/// Keys whose value is not the same in every profile, in [`PROFILE_KEYS`] order then alphabetical.
pub fn differing_keys(profiles: &[EffectiveProfile]) -> Vec<String> {
    let mut keys: Vec<String> = PROFILE_KEYS.iter().map(|key| (*key).to_owned()).collect();
    for profile in profiles {
        for key in profile.settings.keys() {
            if !keys.contains(key) {
                keys.push(key.clone());
            }
        }
    }
    keys.into_iter()
        .filter(|key| {
            let values: BTreeSet<Option<&String>> = profiles.iter().map(|profile| profile.settings.get(key)).collect();
            values.len() > 1
        })
        .collect()
}

/// Everything `rustright profiles` prints.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ProfilesReport {
    pub manifest: String,
    /// Config files read, nearest first.
    pub configs: Vec<String>,
    pub profiles: Vec<EffectiveProfile>,
    pub errors: Vec<String>,
}

/// The workspace root manifest at or above `start`: the nearest `Cargo.toml` that has `[workspace]`, else the
/// nearest `Cargo.toml`.
pub fn find_root_manifest(start: &Path) -> Option<PathBuf> {
    let mut nearest = None;
    for dir in start.ancestors() {
        let candidate = dir.join("Cargo.toml");
        let Ok(text) = std::fs::read_to_string(&candidate) else { continue };
        if text.lines().any(|line| strip_comment(line).trim() == "[workspace]") {
            return Some(candidate);
        }
        if nearest.is_none() {
            nearest = Some(candidate);
        }
    }
    nearest
}

/// Cargo config files at or above `start`, nearest first (`.cargo/config.toml`, else `.cargo/config`).
pub fn find_configs(start: &Path) -> Vec<PathBuf> {
    start.ancestors().filter_map(|dir| [dir.join(".cargo").join("config.toml"), dir.join(".cargo").join("config")].into_iter().find(|candidate| candidate.is_file())).collect()
}

/// Reads the workspace's manifest and configs and resolves the profiles.
pub fn collect_profiles(start: &Path) -> Result<ProfilesReport, String> {
    let manifest = find_root_manifest(start).ok_or_else(|| format!("no Cargo.toml at or above {}", start.display()))?;
    let text = std::fs::read_to_string(&manifest).map_err(|error| format!("cannot read {}: {error}", manifest.display()))?;
    let mut sources = parse_profiles(&text);
    let (configs, mut errors) = (find_configs(start), Vec::new());
    // Farthest first, so that nearer files overlay it; every config overlays the manifest.
    for config in configs.iter().rev() {
        match std::fs::read_to_string(config) {
            Ok(text) => overlay(&mut sources, parse_profiles(&text)),
            Err(error) => errors.push(format!("cannot read {}: {error}", config.display())),
        }
    }
    let (profiles, resolve_errors) = effective_profiles(&sources);
    errors.extend(resolve_errors);
    Ok(ProfilesReport { manifest: manifest.display().to_string(), configs: configs.iter().map(|path| path.display().to_string()).collect(), profiles, errors })
}

/// The text form of a [`ProfilesReport`]: a table of the keys that differ, then what is the same.
pub fn render_profiles_text(report: &ProfilesReport) -> String {
    let mut lines = vec![format!("profiles: {}", report.manifest)];
    if !report.configs.is_empty() {
        lines.push(format!("config overrides: {}", report.configs.join(", ")));
    }
    let differing = differing_keys(&report.profiles);
    let width = |cells: &[String]| cells.iter().map(String::len).max().unwrap_or(0);
    let key_width = width(&differing).max("setting".len());
    let mut header = vec![format!("{:<key_width$}", "setting")];
    let mut columns: Vec<Vec<String>> = Vec::new();
    for profile in &report.profiles {
        let cells: Vec<String> = differing.iter().map(|key| profile.settings.get(key).cloned().unwrap_or_else(|| "-".to_owned())).collect();
        let column_width = width(&cells).max(profile.name.len());
        header.push(format!("{:<column_width$}", profile.name));
        columns.push(cells.into_iter().map(|cell| format!("{cell:<column_width$}")).collect());
    }
    lines.push(format!("  {}", header.join("  ").trim_end()));
    for (row, key) in differing.iter().enumerate() {
        let cells: Vec<&str> = columns.iter().map(|column| column[row].as_str()).collect();
        lines.push(format!("  {:<key_width$}  {}", key, cells.join("  ")).trim_end().to_owned());
    }
    let same: Vec<String> = PROFILE_KEYS
        .iter()
        .filter(|key| !differing.iter().any(|d| d.as_str() == **key))
        .filter_map(|key| report.profiles.first().and_then(|profile| profile.settings.get(*key)).map(|value| format!("{key}={value}")))
        .collect();
    if !same.is_empty() {
        lines.push(format!("identical in every profile: {}", same.join(", ")));
    }
    for profile in &report.profiles {
        let mut notes = Vec::new();
        if let Some(parent) = &profile.inherits {
            notes.push(format!("inherits {parent}"));
        }
        if !profile.explicit.is_empty() {
            notes.push(format!("sets {}", profile.explicit.iter().cloned().collect::<Vec<_>>().join(", ")));
        }
        if !profile.overrides.is_empty() {
            notes.push(format!("override tables {}", profile.overrides.iter().cloned().collect::<Vec<_>>().join(", ")));
        }
        if !notes.is_empty() {
            lines.push(format!("  {}: {}", profile.name, notes.join("; ")));
        }
    }
    for error in &report.errors {
        lines.push(format!("  error: {error}"));
    }
    lines.join("\n")
}

/// The JSON form of a [`ProfilesReport`].
pub fn render_profiles_json(report: &ProfilesReport) -> Value {
    json!({
        "manifest": report.manifest,
        "configs": report.configs,
        "differingKeys": differing_keys(&report.profiles),
        "profiles": report.profiles.iter().map(|profile| json!({
            "name": profile.name,
            "inherits": profile.inherits,
            "settings": profile.settings,
            "explicit": profile.explicit,
            "overrides": profile.overrides,
        })).collect::<Vec<_>>(),
        "errors": report.errors,
    })
}

/// `rustright profiles` with the directory given; `args` excludes `profiles`.
pub fn run_profiles(args: &[String], cwd: &Path, out: &mut dyn Write, err: &mut dyn Write) -> i32 {
    let Some(parsed) = parse_common(args, false) else {
        let _ = writeln!(err, "{PROFILES_USAGE}");
        return crate::cli::EXIT_FAILURE;
    };
    let start = parsed.workspace.as_deref().map(PathBuf::from).unwrap_or_else(|| cwd.to_path_buf());
    match collect_profiles(&start) {
        Ok(report) => {
            let _ = if parsed.json { writeln!(out, "{}", render_profiles_json(&report)) } else { writeln!(out, "{}", render_profiles_text(&report)) };
            i32::from(!report.errors.is_empty())
        }
        Err(error) => {
            let _ = writeln!(err, "rustright: {error}");
            1
        }
    }
}

/// Entry point for `rustright profiles ...` on the real directory and streams; `args` excludes `profiles`.
pub fn profiles_main(args: &[String]) -> i32 {
    let cwd = std::env::current_dir().unwrap_or_default();
    run_profiles(args, &cwd, &mut std::io::stdout().lock(), &mut std::io::stderr().lock())
}
