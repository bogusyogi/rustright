//! The native build tools' constrained adapters and the pinned `cargo ndk` external tool (audit GB-51, GB-62; docs/BROKER-CONTRACT.md section 16).
//!
//! RightKit's gate plans a stage that builds with xcodegen, xcodebuild, Gradle, CMake or `cargo ndk` only when the broker advertises the capability
//! `adapter:<id>` (or `external:cargo-ndk`) in `HANDSHAKE.capabilities`. The registrations here are RightKit's reference registrations
//! (`packages/release/native-adapters.mjs` `NATIVE_ADAPTERS`, and the "Native tool adapters" table of its GATE-CONTRACT) written once, so the host's
//! `adapters.<id>` entry can be generated from them (`reference_spec`) and judged against them (`matches_reference`). A capability is advertised only for an
//! entry that equals the reference one in everything the gate judges (lane, compile, snapshot, subcommands, flags, flag prefixes, positionals and
//! their values, environment); a host that loosened its entry is not advertised, so the gate refuses at planning, naming the capability.
//!
//! What the grammar cannot express is here too, as one typed contract (audit RA-07, RA-08, RA-09):
//! - the roots of a call are named separately: the caller's source (snapshot-relative paths only), the broker-owned state (`NativeLayout`: build trees,
//!   archives, exports, result bundles and every cache) and the run; a caller never names where a build writes, so `managed_call` inserts or appends the
//!   managed locations after the caller's checks, returns the files the broker writes first (Gradle's output mapping) and the named outputs the receipt
//!   maps. Relocating a cache alone never establishes output ownership: CMake's build tree and Gradle's project build directories are owned the same way;
//! - what only the file system can judge (`native_call_problem`: the Gradle wrapper's pinned distribution, the export options an Xcode export reads,
//!   CMake cache entries that redirect outputs, test selections);
//! - signing stays outside the adapters: no secret rides an argument or an environment key, and the one transient signing-properties file of an Android
//!   release is a lease bound to the owned signing phase (`SigningFileLease`);
//! - `native_schema`: the input, output, cache and signing schema the gate's registration (RightKit `native-adapters.mjs`) is written against.

use crate::adapter::{AdapterRegistry, AdapterSpec, FlagRule, ValueKind};
use std::collections::BTreeMap;
use std::path::{Component, Path, PathBuf};

/// One native tool: the adapter id the gate sends (`rightkit-<tool>`), the tool name a registration's `tool` must carry, and the capability.
pub struct NativeAdapter {
    pub tool: &'static str,
    pub id: &'static str,
    pub capability: &'static str,
}

pub const NATIVE_ADAPTERS: [NativeAdapter; 4] = [
    NativeAdapter { tool: "xcodegen", id: "rightkit-xcodegen", capability: "adapter:rightkit-xcodegen" },
    NativeAdapter { tool: "xcodebuild", id: "rightkit-xcodebuild", capability: "adapter:rightkit-xcodebuild" },
    NativeAdapter { tool: "gradle", id: "rightkit-gradle", capability: "adapter:rightkit-gradle" },
    NativeAdapter { tool: "cmake", id: "rightkit-cmake", capability: "adapter:rightkit-cmake" },
];

/// The capability of the pinned `cargo ndk` external command (audit GB-62).
pub const CAPABILITY_EXTERNAL_CARGO_NDK: &str = "external:cargo-ndk";

fn flags(rules: &[(&str, ValueKind)]) -> Vec<FlagRule> {
    rules.iter().map(|(name, value)| FlagRule { name: (*name).to_owned(), value: *value }).collect()
}

fn names(items: &[&str]) -> Vec<String> {
    items.iter().map(|item| (*item).to_owned()).collect()
}

/// The reference registration of `tool` (`xcodegen`, `xcodebuild`, `gradle`, `cmake`), with `tool_id` the host's digest-pinned registry id for it.
pub fn reference_spec(tool: &str, tool_id: &str) -> Option<AdapterSpec> {
    use ValueKind::{Any, CmakeDefine, GradleTask, Identifier, None, Relpath};
    let base = AdapterSpec {
        tool: tool_id.to_owned(),
        script: Option::None,
        args_prefix: Vec::new(),
        lane: "BUILD".into(),
        subcommands: Option::None,
        flags: Vec::new(),
        flag_prefixes: BTreeMap::new(),
        positionals: None,
        positional_values: Option::None,
        env: Vec::new(),
        timeout_ms: Option::None,
        compile: true,
        scratch_root: Option::None,
        script_positional: false,
        opaque_after_target: Vec::new(),
        opaque_targets: BTreeMap::new(),
        snapshot: true,
        snapshot_subcommands: Option::None,
    };
    Some(match tool {
        // Generating a project writes inputs into the snapshot; it compiles nothing.
        "xcodegen" => AdapterSpec {
            compile: false,
            subcommands: Some(names(&["generate"])),
            snapshot_subcommands: Some(names(&["generate"])),
            flags: flags(&[("--spec", Relpath), ("--project", Relpath), ("--quiet", None), ("--use-cache", None)]),
            ..base
        },
        "xcodebuild" => AdapterSpec {
            flags: flags(&[
                ("-project", Relpath),
                ("-scheme", Any),
                ("-configuration", Identifier),
                ("-destination", Any),
                ("-sdk", Identifier),
                ("-quiet", None),
                ("-allowProvisioningUpdates", None),
                ("-allowProvisioningDeviceRegistration", None),
                // A test plan is a bare name of a plan the project declares; the export reads one snapshot-relative options file (`native_call_problem`).
                ("-testPlan", Identifier),
                ("-exportArchive", None),
                ("-exportOptionsPlist", Relpath),
            ]),
            // `-only-testing:Target[/Class[/test]]` and `-skip-testing:...` carry their identifier in the same word; its shape is judged by `native_call_problem`.
            flag_prefixes: BTreeMap::from([("-only-testing:".to_owned(), Any), ("-skip-testing:".to_owned(), Any)]),
            positionals: ValueKind::ActionOrBuildSetting,
            positional_values: Some(names(&["build", "build-for-testing", "test", "test-without-building", "archive"])),
            ..base
        },
        "gradle" => AdapterSpec {
            flags: flags(&[
                ("--offline", None),
                ("--no-daemon", None),
                ("--console", Identifier),
                ("--stacktrace", None),
                ("--quiet", None),
                ("-q", None),
                ("-p", Relpath),
                ("--project-dir", Relpath),
            ]),
            positionals: GradleTask,
            ..base
        },
        "cmake" => AdapterSpec {
            flags: flags(&[
                ("-S", Relpath),
                ("-G", Any),
                ("-A", Identifier),
                // `--build` and `--install` only select the mode: the broker names the one managed build tree (a caller never does).
                ("--build", None),
                ("--config", Identifier),
                ("--target", Any),
                ("--parallel", None),
                ("--install", None),
            ]),
            flag_prefixes: BTreeMap::from([("-D".to_owned(), CmakeDefine)]),
            ..base
        },
        _ => return Option::None,
    })
}

/// Whether `spec` is the reference registration of the native adapter `id`: the same grammar and classification, a registry tool named for the tool, no
/// pinned script. Only the host's own bindings differ: `argsPrefix` and `timeoutMs`.
pub fn matches_reference(id: &str, spec: &AdapterSpec) -> bool {
    let Some(native) = NATIVE_ADAPTERS.iter().find(|native| native.id == id) else { return false };
    let Some(reference) = reference_spec(native.tool, &spec.tool) else { return false };
    spec.tool == native.tool && spec.script.is_none() && AdapterSpec { args_prefix: Vec::new(), timeout_ms: Option::None, ..spec.clone() } == reference
}

/// The `adapter:<id>` capabilities the broker advertises for `adapters`: one per native adapter whose registration is the reference one.
pub fn adapter_capabilities(adapters: &AdapterRegistry) -> Vec<String> {
    NATIVE_ADAPTERS.iter().filter(|native| adapters.get(native.id).is_some_and(|spec| matches_reference(native.id, spec))).map(|native| native.capability.to_owned()).collect()
}

/// `external:cargo-ndk` when the host registers `cargo ndk` (shim `cargo`, command `ndk`) in the Build lane. `commands` is `(shim, command, lane)` of each
/// registered external command; its tool id and digest were already verified by the configuration.
pub fn external_capabilities<'a>(commands: impl IntoIterator<Item = (&'a str, &'a str, &'a str)>) -> Vec<String> {
    commands.into_iter().filter(|(shim, command, lane)| *shim == "cargo" && *command == "ndk" && *lane == "BUILD").map(|_| CAPABILITY_EXTERNAL_CARGO_NDK.to_owned()).collect()
}

/// The one managed directory of a native tool's build state for a call run in `relative` (the snapshot-relative working directory):
/// `<outputDir>/native/<tool>/<sha256 of the relative path, components joined by "/">`. One directory per project, run after run.
pub fn native_output_dir(output_dir: &Path, tool: &str, relative: &Path) -> PathBuf {
    let key = relative.components().map(|part| part.as_os_str().to_string_lossy().into_owned()).collect::<Vec<_>>().join("/");
    output_dir.join("native").join(tool).join(rustright_core::sha256_hex(key.as_bytes()))
}

// The leaves under a call's managed state: one name per managed location, shared by `managed_call` and `native_schema`.
pub const LEAF_XCODEGEN_CACHE: &str = "cache";
pub const LEAF_DERIVED_DATA: &str = "derived-data";
pub const LEAF_ARCHIVE: &str = "archive/App.xcarchive";
pub const LEAF_EXPORT: &str = "export";
pub const LEAF_RESULTS: &str = "results";
pub const LEAF_GRADLE_HOME: &str = "gradle-user-home";
pub const LEAF_GRADLE_CACHE: &str = "project-cache";
pub const LEAF_GRADLE_BUILD: &str = "gradle-build";
pub const LEAF_GRADLE_INIT: &str = "output.init.gradle";
pub const LEAF_CMAKE_BUILD: &str = "cmake-build";
pub const LEAF_CMAKE_INSTALL: &str = "cmake-install";

/// The roots of one native call, named separately (RA-07): the caller's source is the snapshot (the grammar admits snapshot-relative paths only); everything a
/// build writes, caches included, is under `state` (`native_output_dir(...)`), which the broker owns; `run` (the job id) names the leaves that must be new
/// every run (an `.xcresult` bundle is never overwritten).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct NativeLayout {
    state: PathBuf,
    run: String,
}

impl NativeLayout {
    pub fn new(state: &Path, run: &str) -> Result<Self, String> {
        if run.is_empty() || run.len() > 64 || !run.bytes().all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'-')) {
            return Err(format!("the run token {run:?} must be 1 to 64 characters of A-Z, a-z, 0-9, '_' and '-'"));
        }
        if state.as_os_str().is_empty() || state.components().any(|part| matches!(part, Component::ParentDir)) {
            return Err(format!("the managed state {} must be a path without `..`", state.display()));
        }
        Ok(Self { state: state.to_path_buf(), run: run.to_owned() })
    }

    pub fn state(&self) -> &Path {
        &self.state
    }

    fn at(&self, leaf: &str) -> PathBuf {
        self.state.join(leaf)
    }

    /// A placeholder layout for judging a call's shape before the managed state exists.
    fn probe() -> Self {
        Self { state: PathBuf::from("state"), run: "probe".to_owned() }
    }
}

/// One location a call may write, by role, for the receipt's output mapping.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ManagedOutput {
    pub role: &'static str,
    pub path: PathBuf,
}

/// A native call as the broker spawns it (RA-07, RA-09): the caller's words with the managed words inserted or appended, what the broker prepares first,
/// and the outputs the receipt maps. Every path in it is under the layout's state; none is a caller's.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ManagedCall {
    /// The caller's part of the spawn argv (after the adapter's `argsPrefix`), replacing the caller's own words.
    pub argv: Vec<String>,
    /// Directories the broker creates before the spawn.
    pub directories: Vec<PathBuf>,
    /// Files the broker writes before the spawn, exactly as given (Gradle's output mapping). A file already there with other content, or a link, is refused.
    pub files: Vec<(PathBuf, String)>,
    /// What the call may write, by role.
    pub outputs: Vec<ManagedOutput>,
}

impl ManagedCall {
    fn new(caller: &[String]) -> Self {
        Self { argv: caller.to_vec(), directories: Vec::new(), files: Vec::new(), outputs: Vec::new() }
    }

    fn flag(&mut self, name: &str, path: &Path) {
        self.argv.push(name.to_owned());
        self.argv.push(path.to_string_lossy().into_owned());
    }

    fn output(&mut self, role: &'static str, path: PathBuf) {
        self.outputs.push(ManagedOutput { role, path });
    }
}

/// The words of a caller's argv, read the way the grammar reads them (`adapter::scan`): flag names, the value of each valued flag, and the positionals.
struct Words<'a> {
    flags: Vec<&'a str>,
    values: Vec<(&'a str, &'a str)>,
    positionals: Vec<&'a str>,
}

fn split_words<'a>(spec: &AdapterSpec, caller: &'a [String]) -> Words<'a> {
    let mut found = Words { flags: Vec::new(), values: Vec::new(), positionals: Vec::new() };
    let mut index = 0;
    while index < caller.len() {
        let word = caller[index].as_str();
        index += 1;
        if word == "--" {
            found.positionals.extend(caller[index..].iter().map(String::as_str));
            break;
        }
        if !word.starts_with('-') || word == "-" {
            found.positionals.push(word);
            continue;
        }
        if let Some(prefix) = spec.flag_prefixes.keys().find(|prefix| word.starts_with(prefix.as_str()) && word.len() > prefix.len()) {
            found.flags.push(&word[..prefix.len()]);
            found.values.push((&word[..prefix.len()], &word[prefix.len()..]));
            continue;
        }
        if word.starts_with("--") {
            if let Some((name, value)) = word.split_once('=') {
                found.flags.push(name);
                found.values.push((name, value));
                continue;
            }
        }
        found.flags.push(word);
        if spec.flags.iter().any(|rule| rule.name == word && rule.value != ValueKind::None) {
            if let Some(value) = caller.get(index) {
                found.values.push((word, value.as_str()));
            }
            index += 1;
        }
    }
    found
}

fn has(words: &Words<'_>, flag: &str) -> bool {
    words.flags.contains(&flag)
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum XcodeMode {
    Build,
    Test,
    Archive,
    Export,
}

/// What an xcodebuild call is, and the shapes the grammar cannot express (RA-09): `-exportArchive` stands alone with its options file, `archive` is not
/// mixed with other actions, a test plan or selection needs a test action, and a selection is `Target[/Class[/test]]`.
fn xcodebuild_mode(words: &Words<'_>) -> Result<XcodeMode, String> {
    let actions: Vec<&str> = words.positionals.iter().copied().filter(|word| !word.contains('=')).collect();
    let tests = actions.iter().any(|action| matches!(*action, "test" | "test-without-building" | "build-for-testing"));
    let archives = actions.contains(&"archive");
    let selecting = has(words, "-testPlan") || has(words, "-only-testing:") || has(words, "-skip-testing:");
    for (name, value) in &words.values {
        if matches!(*name, "-only-testing:" | "-skip-testing:") && !test_identifier_ok(value) {
            return Err(format!("{name}{value} is not a test identifier (Target, Target/Class or Target/Class/test)"));
        }
    }
    if has(words, "-exportArchive") {
        if !words.positionals.is_empty() {
            return Err("-exportArchive takes no action or build setting".into());
        }
        for flag in ["-project", "-scheme", "-configuration", "-destination", "-sdk"] {
            if has(words, flag) {
                return Err(format!("-exportArchive reads the managed archive; {flag} belongs to a build"));
            }
        }
        if selecting {
            return Err("a test plan or selection does not belong to -exportArchive".into());
        }
        if !has(words, "-exportOptionsPlist") {
            return Err("-exportArchive needs -exportOptionsPlist".into());
        }
        return Ok(XcodeMode::Export);
    }
    if has(words, "-exportOptionsPlist") {
        return Err("-exportOptionsPlist belongs to -exportArchive".into());
    }
    if archives && actions.len() > 1 {
        return Err("archive is the only action of its call".into());
    }
    if selecting && !tests {
        return Err("a test plan or selection needs build-for-testing, test or test-without-building".into());
    }
    Ok(if archives {
        XcodeMode::Archive
    } else if tests {
        XcodeMode::Test
    } else {
        XcodeMode::Build
    })
}

/// `Target`, `Target/Class` or `Target/Class/test` (a test may end in `()`), each a bare name.
fn test_identifier_ok(value: &str) -> bool {
    let parts: Vec<&str> = value.split('/').collect();
    !value.is_empty()
        && value.len() <= 256
        && parts.len() <= 3
        && parts.iter().copied().all(|part| {
            let name = part.strip_suffix("()").unwrap_or(part);
            name.bytes().next().is_some_and(|first| first.is_ascii_alphanumeric() || first == b'_') && name.bytes().all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'-' | b'.'))
        })
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum CmakeMode {
    Configure,
    Build,
    Install,
}

/// CMake reads `--build <dir>` and `--install <dir>` only as its first argument, so the mode flag is first and the broker's directory follows it.
fn cmake_mode(words: &Words<'_>, caller: &[String]) -> Result<CmakeMode, String> {
    let mode = match (has(words, "--build"), has(words, "--install")) {
        (true, true) => return Err("cmake takes --build or --install, not both".into()),
        (true, false) => CmakeMode::Build,
        (false, true) => CmakeMode::Install,
        (false, false) => CmakeMode::Configure,
    };
    if mode == CmakeMode::Configure {
        for flag in ["--config", "--target", "--parallel"] {
            if has(words, flag) {
                return Err(format!("{flag} belongs to --build or --install, not to a configure"));
            }
        }
        return Ok(mode);
    }
    let selector = if mode == CmakeMode::Build { "--build" } else { "--install" };
    if caller.first().map(String::as_str) != Some(selector) {
        return Err(format!("{selector} must be the first argument: cmake reads its mode there"));
    }
    for flag in ["-S", "-G", "-A", "-D"] {
        if has(words, flag) {
            return Err(format!("{flag} configures; it does not belong to {selector}"));
        }
    }
    Ok(mode)
}

fn reference(tool: &str) -> Result<AdapterSpec, String> {
    reference_spec(tool, tool).ok_or_else(|| format!("{tool} is not a native build tool"))
}

/// The call the broker spawns for `caller` (the caller's argv after the grammar passed it) with every write kept in `layout`'s state, or why the call has
/// no such form (RA-07, RA-09). A caller never names an output (`-B`, `--build <dir>`, `-derivedDataPath`, `-archivePath`, `-exportPath`,
/// `-resultBundlePath`, `--gradle-user-home`, `--project-cache-dir`, `--init-script`, `--cache-path` are not registered), so every one of these is the broker's:
/// - xcodegen: `--cache-path` with `--use-cache`;
/// - xcodebuild: `-derivedDataPath`; `archive` adds `-archivePath`; `test` actions add a fresh `-resultBundlePath`; `-exportArchive` reads the archive and
///   adds `-exportPath` (its options file is the caller's, judged by `native_call_problem`);
/// - Gradle: the user home, the project cache and an init script (`gradle_output_init_script`) that moves every project's build directory, subprojects and
///   included builds alike, under the managed state: relocating caches alone does not own outputs;
/// - CMake: a configure gets `-B <build tree>` and `-DCMAKE_INSTALL_PREFIX=<install tree>`; `--build` and `--install` get the same build tree right after
///   the mode flag.
pub fn managed_call(tool: &str, caller: &[String], layout: &NativeLayout) -> Result<ManagedCall, String> {
    let spec = reference(tool)?;
    let words = split_words(&spec, caller);
    let mut call = ManagedCall::new(caller);
    match tool {
        "xcodegen" => {
            if has(&words, "--use-cache") {
                let cache = layout.at(LEAF_XCODEGEN_CACHE);
                call.flag("--cache-path", &cache);
                call.output("cache", cache);
            }
        }
        "xcodebuild" => match xcodebuild_mode(&words)? {
            XcodeMode::Export => {
                let (archive, export) = (layout.at(LEAF_ARCHIVE), layout.at(LEAF_EXPORT));
                call.flag("-archivePath", &archive);
                call.flag("-exportPath", &export);
                call.directories.push(export.clone());
                call.output("archive", archive);
                call.output("export", export);
            }
            mode => {
                let derived = layout.at(LEAF_DERIVED_DATA);
                call.flag("-derivedDataPath", &derived);
                call.output("derived-data", derived);
                if mode == XcodeMode::Archive {
                    let archive = layout.at(LEAF_ARCHIVE);
                    call.flag("-archivePath", &archive);
                    if let Some(parent) = archive.parent() {
                        call.directories.push(parent.to_path_buf());
                    }
                    call.output("archive", archive);
                }
                if mode == XcodeMode::Test {
                    let results = layout.at(LEAF_RESULTS);
                    let bundle = results.join(format!("{}.xcresult", layout.run));
                    call.flag("-resultBundlePath", &bundle);
                    call.directories.push(results);
                    call.output("result-bundle", bundle);
                }
            }
        },
        "gradle" => {
            let (home, cache, build, init) = (layout.at(LEAF_GRADLE_HOME), layout.at(LEAF_GRADLE_CACHE), layout.at(LEAF_GRADLE_BUILD), layout.at(LEAF_GRADLE_INIT));
            call.flag("--gradle-user-home", &home);
            call.flag("--project-cache-dir", &cache);
            call.flag("--init-script", &init);
            call.files.push((init.clone(), gradle_output_init_script(&build)?));
            call.output("gradle-user-home", home);
            call.output("project-cache", cache);
            call.output("build-tree", build);
            call.output("init-script", init);
        }
        "cmake" => {
            let mode = cmake_mode(&words, caller)?;
            let (build, install) = (layout.at(LEAF_CMAKE_BUILD), layout.at(LEAF_CMAKE_INSTALL));
            match mode {
                CmakeMode::Configure => {
                    call.flag("-B", &build);
                    call.argv.push(format!("-DCMAKE_INSTALL_PREFIX={}", install.to_string_lossy()));
                }
                CmakeMode::Build | CmakeMode::Install => call.argv.insert(1, build.to_string_lossy().into_owned()),
            }
            call.output("build-tree", build);
            if mode != CmakeMode::Build {
                call.output("install-tree", install);
            }
        }
        other => return Err(format!("{other} is not a native build tool")),
    }
    Ok(call)
}

/// Whether a call of `tool` writes managed state at all (xcodegen without `--use-cache` writes only the snapshot inputs it exists to generate).
pub fn native_state_needed(tool: &str, caller: &[String]) -> bool {
    tool != "xcodegen" || caller.iter().any(|argument| argument == "--use-cache")
}

/// The Gradle init script that moves every project's build directory under `build_root` (RA-07): `<root>/<project path, each segment encoded>`, the
/// root project at `<root>/_root`, an included build or `buildSrc` under `<root>/included-<sha256 of its root directory>/`. It runs before each project is
/// evaluated and again after, so a build script that sets its own build directory is overridden. The broker writes it before the spawn; the caller never
/// supplies one (`--init-script` and `-I` are not registered). Segments are encoded injectively (every character outside `A-Za-z0-9-` becomes `_<hex>`),
/// so no project name can name a parent or collide with another.
pub fn gradle_output_init_script(build_root: &Path) -> Result<String, String> {
    let root = build_root.to_string_lossy();
    if root.is_empty() || root.chars().any(char::is_control) {
        return Err(format!("the Gradle build root {} cannot be written into an init script", build_root.display()));
    }
    let quoted = root.replace('\\', "\\\\").replace('\'', "\\'");
    Ok(GRADLE_INIT_TEMPLATE.replace("@ROOT@", &quoted))
}

const GRADLE_INIT_TEMPLATE: &str = r#"// Generated by the RustRight broker (native_adapters.rs gradle_output_init_script): every project builds under the managed output, never in the snapshot.
def managedRoot = new File('@ROOT@')
def encode = { String text ->
    text.replaceAll('[^A-Za-z0-9-]') { String hit -> '_' + Integer.toHexString((int) hit.charAt(0)) }
}
def digest = { String text ->
    java.security.MessageDigest.getInstance('SHA-256').digest(text.getBytes('UTF-8')).encodeHex().toString()
}
def composite = gradle
while (composite.parent != null) {
    composite = composite.parent
}
def target = { Project project ->
    def dir = managedRoot
    if (project.gradle != composite) {
        dir = new File(dir, 'included-' + digest(project.gradle.rootProject.projectDir.absolutePath))
    }
    def segments = project.path.split(':').findAll { it }
    if (segments.isEmpty()) {
        return new File(dir, '_root')
    }
    segments.each { dir = new File(dir, encode(it)) }
    return dir
}
gradle.beforeProject { Project project -> project.layout.buildDirectory.set(target(project)) }
gradle.afterProject { Project project -> project.layout.buildDirectory.set(target(project)) }
"#;

/// Why a native call cannot run as the grammar's shape allows (RA-07, RA-09), judged before any spawn; `None` when it can. The shape rules of
/// `managed_call` (modes, selections) and what only the file system can say: the Gradle wrapper's pinned distribution, the export options an Xcode
/// export reads, CMake cache entries that move outputs. `cwd` is the call's working directory in the snapshot.
pub fn native_call_problem(tool: &str, cwd: &Path, caller: &[String]) -> Option<NativeProblem> {
    let refused = |message: String| NativeProblem { pin_required: false, message };
    if let Err(message) = managed_call(tool, caller, &NativeLayout::probe()) {
        return Some(refused(message));
    }
    let spec = reference_spec(tool, tool)?;
    let words = split_words(&spec, caller);
    match tool {
        "gradle" => gradle_wrapper_pin_problem(cwd, caller).map(|message| NativeProblem { pin_required: true, message }),
        "cmake" => cmake_define_problem(&words).map(refused),
        "xcodebuild" => {
            let plist = words.values.iter().find(|(name, _)| *name == "-exportOptionsPlist").map(|(_, value)| *value)?;
            if !relative_shape(plist) {
                return Some(refused(format!("-exportOptionsPlist {plist:?} must be a relative path with no `..`")));
            }
            export_options_problem(&cwd.join(plist)).map(refused)
        }
        _ => None,
    }
}

/// Whether `caller` is a CMake `--build` / `--install` call the native grammar admits whole, so that its `--config <name>` is a multi-config generator's
/// build configuration and not Cargo's `--config` (a configuration or build-directory override, which the managed-agent redirect rule refuses). It is
/// exactly the grammar of this module and nothing more: the mode flag is the first argument (`cmake_mode`), `--config` carries a bare identifier
/// (`reference_spec`, `adapter::check_argv`), no configure flag (`-S`, `-G`, `-A`, `-D`) rides along, and no flag that names a build tree, install
/// prefix, toolchain, preset or cache (`-B`, `--install-prefix`, `--toolchain`, `--preset`, `--workflow`, a positional directory) is registered, so
/// `check_argv` refuses it. A configure never carries `--config` (`cmake_mode`).
pub fn cmake_config_call_admitted(caller: &[String]) -> bool {
    let Some(spec) = reference_spec("cmake", "cmake") else { return false };
    matches!(caller.first().map(String::as_str), Some("--build" | "--install")) && crate::adapter::check_argv(&spec, caller).is_ok() && native_call_problem("cmake", Path::new("."), caller).is_none()
}

/// A refusal of `native_call_problem`; `pin_required` is the Gradle wrapper's (`RK_ADAPTER_PIN_REQUIRED`).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct NativeProblem {
    pub pin_required: bool,
    pub message: String,
}

fn relative_shape(value: &str) -> bool {
    !value.is_empty() && !value.contains('\0') && !value.starts_with(['/', '\\']) && !(value.len() >= 2 && value.as_bytes()[1] == b':') && value.split(['/', '\\']).all(|part| part != "..")
}

/// CMake cache entries that move where a build or an install writes: the broker owns the build tree and the install prefix.
fn cmake_output_define(name: &str) -> bool {
    const FAMILIES: [&str; 5] =
        ["CMAKE_RUNTIME_OUTPUT_DIRECTORY", "CMAKE_LIBRARY_OUTPUT_DIRECTORY", "CMAKE_ARCHIVE_OUTPUT_DIRECTORY", "CMAKE_PDB_OUTPUT_DIRECTORY", "CMAKE_COMPILE_PDB_OUTPUT_DIRECTORY"];
    let upper = name.to_ascii_uppercase();
    matches!(upper.as_str(), "CMAKE_INSTALL_PREFIX" | "CMAKE_STAGING_PREFIX" | "EXECUTABLE_OUTPUT_PATH" | "LIBRARY_OUTPUT_PATH" | "FETCHCONTENT_BASE_DIR")
        || FAMILIES.iter().any(|family| upper.starts_with(family))
        || (upper.starts_with("CMAKE_") && upper.ends_with("_MODULE_DIRECTORY"))
}

fn cmake_define_problem(words: &Words<'_>) -> Option<String> {
    for (name, value) in &words.values {
        if *name != "-D" {
            continue;
        }
        let entry = value.split(['=', ':']).next().unwrap_or("");
        if cmake_output_define(entry) {
            return Some(format!("-D{entry} moves where CMake writes; the broker owns the build tree and the install prefix"));
        }
    }
    None
}

/// The export options an `-exportArchive` reads must be a regular file (never a link) in the snapshot, small, an XML property list, and must not ask for
/// an upload: `destination` `upload` publishes, which a build never does.
fn export_options_problem(path: &Path) -> Option<String> {
    const KEY: &str = "<key>destination</key>";
    let Ok(meta) = std::fs::symlink_metadata(path) else { return Some(format!("{} is not in the snapshot", path.display())) };
    if !meta.file_type().is_file() {
        return Some(format!("{} is not a regular file", path.display()));
    }
    if meta.len() > 65_536 {
        return Some(format!("{} is larger than an export options file", path.display()));
    }
    let Ok(text) = std::fs::read_to_string(path) else { return Some(format!("{} is not a text property list", path.display())) };
    if !text.trim_start_matches('\u{feff}').trim_start().starts_with("<?xml") {
        return Some(format!("{} must be an XML property list", path.display()));
    }
    for (at, _) in text.match_indices(KEY) {
        let rest = text[at + KEY.len()..].trim_start();
        let value = rest.strip_prefix("<string>").and_then(|rest| rest.split_once("</string>")).map(|(value, _)| value.trim());
        if value == Some("upload") {
            return Some(format!("{} asks the export to upload; a build does not publish", path.display()));
        }
    }
    None
}

/// The largest signing-properties file a lease binds.
pub const SIGNING_FILE_MAX_BYTES: u64 = 16 * 1024;

/// Why `path` is not an acceptable transient signing-properties file of the provisioned signer session (RA-08); `None` when it is. The signer session
/// provisions the file under `signer_root` (the host's own configuration, never a request's): an absolute path with no `.` or `..`, a plain file name,
/// a regular file that is not a link, non-empty and small, reachable only by its owner, in a directory that is not writable by others and whose real
/// path is inside the canonical signer root. The file holds the secrets; they never ride an argument, an environment value, a carrier or a log: only the
/// path is handed to the native job, and only for the signing phase (`SigningFileLease`).
pub fn signing_file_problem(path: &Path, signer_root: &Path) -> Option<String> {
    let shown = path.display();
    if path.to_string_lossy().contains('\0') || !path.is_absolute() || path.components().any(|part| matches!(part, Component::ParentDir | Component::CurDir)) {
        return Some(format!("signing file {shown} must be an absolute path without `.` or `..`"));
    }
    let Some(name) = path.file_name().and_then(|name| name.to_str()) else { return Some(format!("signing file {shown} has no usable name")) };
    if name.len() > 128 || name.starts_with('.') || !name.bytes().all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'_' | b'-')) {
        return Some(format!("signing file name {name:?} must be 1 to 128 of A-Z, a-z, 0-9, '.', '_' and '-', not starting with '.'"));
    }
    let Ok(root) = std::fs::canonicalize(signer_root) else { return Some(format!("the signer root {} cannot be resolved", signer_root.display())) };
    let meta = match std::fs::symlink_metadata(path) {
        Ok(meta) => meta,
        Err(e) => return Some(format!("signing file {shown} is not readable: {e}")),
    };
    if !meta.file_type().is_file() {
        return Some(format!("signing file {shown} is not a regular file (a link or a directory is refused)"));
    }
    if meta.len() == 0 || meta.len() > SIGNING_FILE_MAX_BYTES {
        return Some(format!("signing file {shown} must hold 1 to {SIGNING_FILE_MAX_BYTES} bytes"));
    }
    let Some(parent) = path.parent().and_then(|parent| std::fs::canonicalize(parent).ok()) else { return Some(format!("the directory of signing file {shown} cannot be resolved")) };
    if !parent.starts_with(&root) {
        return Some(format!("signing file {shown} is not inside the signer root {}", root.display()));
    }
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        if meta.permissions().mode() & 0o077 != 0 {
            return Some(format!("signing file {shown} must be reachable by its owner only"));
        }
        match std::fs::metadata(&parent) {
            Ok(dir) if dir.permissions().mode() & 0o022 == 0 => {}
            _ => return Some(format!("the directory of signing file {shown} is writable by others")),
        }
    }
    None
}

/// The lifetime of the one transient signing-properties file of an Android release (RA-08): bound only after `signing_file_problem` accepts it, held for
/// the owned signing phase, and removed when the lease ends, however the job ends (a normal exit, a failure, a cancellation or an unwinding panic).
/// `release` removes it and reports; dropping removes it without a report. The broker never reads the file.
#[derive(Debug)]
pub struct SigningFileLease {
    path: PathBuf,
}

impl SigningFileLease {
    pub fn bind(path: &Path, signer_root: &Path) -> Result<Self, String> {
        match signing_file_problem(path, signer_root) {
            Some(problem) => Err(problem),
            None => Ok(Self { path: path.to_path_buf() }),
        }
    }

    pub fn path(&self) -> &Path {
        &self.path
    }

    pub fn release(mut self) -> Result<(), String> {
        let path = std::mem::take(&mut self.path);
        match std::fs::remove_file(&path) {
            Ok(()) => Ok(()),
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(()),
            Err(e) => Err(format!("signing file {} was not removed: {e}", path.display())),
        }
    }
}

impl Drop for SigningFileLease {
    fn drop(&mut self) {
        if !self.path.as_os_str().is_empty() {
            let _ = std::fs::remove_file(&self.path);
        }
    }
}

/// The managed locations of a tool: (role, leaf under the state, when).
fn managed_table(tool: &str) -> &'static [(&'static str, &'static str, &'static str)] {
    match tool {
        "xcodegen" => &[("cache", LEAF_XCODEGEN_CACHE, "with --use-cache")],
        "xcodebuild" => &[
            ("derived-data", LEAF_DERIVED_DATA, "every call but -exportArchive"),
            ("archive", LEAF_ARCHIVE, "written by archive, read by -exportArchive"),
            ("export", LEAF_EXPORT, "-exportArchive"),
            ("result-bundle", "results/<run>.xcresult", "test actions; new every run"),
        ],
        "gradle" => &[
            ("gradle-user-home", LEAF_GRADLE_HOME, "every call"),
            ("project-cache", LEAF_GRADLE_CACHE, "every call"),
            ("build-tree", LEAF_GRADLE_BUILD, "every call; every project's build directory, through the init script"),
            ("init-script", LEAF_GRADLE_INIT, "written by the broker before the spawn"),
        ],
        "cmake" => &[("build-tree", LEAF_CMAKE_BUILD, "configure, --build and --install"), ("install-tree", LEAF_CMAKE_INSTALL, "CMAKE_INSTALL_PREFIX; written by --install")],
        _ => &[],
    }
}

/// The typed input, output, cache and signing schema of the native adapters (RA-07 to RA-09), for the gate's registration to be written against: each
/// tool's reference registration (`reference_spec`), the managed locations the broker owns for it, and the signing boundary.
pub fn native_schema() -> serde_json::Value {
    let tools: Vec<serde_json::Value> = NATIVE_ADAPTERS
        .iter()
        .map(|native| {
            let managed: Vec<serde_json::Value> = managed_table(native.tool).iter().map(|(role, leaf, when)| serde_json::json!({ "role": role, "leaf": leaf, "when": when })).collect();
            serde_json::json!({
                "id": native.id,
                "tool": native.tool,
                "capability": native.capability,
                "registration": reference_spec(native.tool, native.tool),
                "managed": managed,
            })
        })
        .collect();
    serde_json::json!({
        "schema": "rustright.native-adapters.v2",
        "tools": tools,
        "inputs": {
            "source": "snapshot-relative paths only (no `..`, no leading `/` or drive); never an output",
            "outputsNamedByCaller": "none: every flag that names where a tool writes is unregistered and refused",
            "cmake": "configure: -S, -G, -A, -D<entry>; build: --build then --config, --target, --parallel; install: --install then --config; the build tree is never named",
            "xcodebuild": "actions build, build-for-testing, test, test-without-building, archive; -exportArchive with -exportOptionsPlist; -testPlan <name>; -only-testing:<id>, -skip-testing:<id>",
        },
        "ownership": "a cache location alone is not output ownership: build trees, project build directories, archives, exports and result bundles are broker-owned too, and the receipt maps each by role",
        "snapshotWrites": "a tool that writes into the snapshot (xcodegen generate, generated sources) needs an explicit snapshot mutation ledger; not decided here",
        "signing": {
            "secretEnvironment": "never forwarded: every adapter's env is empty",
            "secretArguments": "never: no -P, -D, --property, CODE_SIGN_*, PROVISIONING_PROFILE* or authentication flag is registered",
            "appleSigning": "the identity comes from the provisioned session; the grammar admits no way to choose or pass one",
            "androidSigningFile": {
                "provisionedBy": "the signer session, under the host's signer root",
                "validator": "signing_file_problem",
                "lease": "SigningFileLease: owner-only regular file, bound for the owned signing phase, removed when the job ends or is cancelled",
                "carriedBy": "only its path, never its contents",
            },
            "releaseGradleTasks": "refused by the grammar (gradleTask); admitting a signed release phase is a policy decision reserved to the root",
        },
    })
}

/// Why a Gradle call's wrapper cannot be pinned: `gradle/wrapper/gradle-wrapper.properties` under the project directory (the call's `-p` or
/// `--project-dir`, else its working directory) must exist and carry `distributionSha256Sum=<64 hex>`. `None` when it does.
pub fn gradle_wrapper_pin_problem(cwd: &Path, caller: &[String]) -> Option<String> {
    let mut project = cwd.to_path_buf();
    let mut index = 0;
    while index < caller.len() {
        match caller[index].as_str() {
            "-p" | "--project-dir" => {
                if let Some(value) = caller.get(index + 1) {
                    project = cwd.join(value);
                }
                index += 1;
            }
            other => {
                if let Some(value) = other.strip_prefix("--project-dir=") {
                    project = cwd.join(value);
                }
            }
        }
        index += 1;
    }
    let properties = project.join("gradle").join("wrapper").join("gradle-wrapper.properties");
    let Ok(text) = std::fs::read_to_string(&properties) else {
        return Some(format!("{} is not in the snapshot, so the Gradle wrapper has no pinned identity", properties.display()));
    };
    let pinned = text.lines().any(|line| {
        line.trim().strip_prefix("distributionSha256Sum").and_then(|rest| rest.trim_start().strip_prefix('=')).is_some_and(|value| {
            let value = value.trim();
            value.len() == 64 && value.bytes().all(|b| b.is_ascii_hexdigit() && !b.is_ascii_uppercase())
        })
    });
    (!pinned).then(|| format!("{} carries no distributionSha256Sum, so the Gradle distribution the wrapper downloads is not pinned", properties.display()))
}
