//! Private, digest-pinned probe staging for offline recovery. This module does not
//! prove quiescence or authorize a revocation; callers must establish both.
//! A change restored between checks is not detected. Qualification requires a
//! private staging tree with no legitimate updater, editor, or executor write path.
use sha2::{Digest, Sha256};
use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::io::Write;
use std::path::{Component, Path, PathBuf};

fn digest(path: &Path) -> Result<String, String> {
    let meta = fs::symlink_metadata(path).map_err(|e| format!("{}: {e}", path.display()))?;
    if !meta.file_type().is_file() {
        return Err(format!("{} is not a regular file", path.display()));
    }
    let bytes = fs::read(path).map_err(|e| format!("{}: {e}", path.display()))?;
    Ok(hex::encode(Sha256::digest(bytes)))
}

fn valid_relative(path: &Path) -> bool {
    !path.as_os_str().is_empty() && path.components().all(|c| matches!(c, Component::Normal(_)))
}

fn walk(root: &Path, dir: &Path, expected: &BTreeMap<PathBuf, String>, found: &mut BTreeSet<PathBuf>) -> Result<(), String> {
    for item in fs::read_dir(dir).map_err(|e| format!("{}: {e}", dir.display()))? {
        let item = item.map_err(|e| e.to_string())?;
        let path = item.path();
        let kind = item.file_type().map_err(|e| e.to_string())?;
        if kind.is_dir() {
            let relative = path.strip_prefix(root).map_err(|e| e.to_string())?;
            if !expected.keys().any(|name| name.starts_with(relative)) {
                return Err(format!("unexpected directory {}", path.display()));
            }
            walk(root, &path, expected, found)?;
        } else if kind.is_file() {
            found.insert(path.strip_prefix(root).map_err(|e| e.to_string())?.to_path_buf());
        } else {
            return Err(format!("unexpected non-file {}", path.display()));
        }
    }
    Ok(())
}

#[cfg(unix)]
fn freeze_directories(dir: &Path) -> Result<(), String> {
    use std::os::unix::fs::PermissionsExt;
    for entry in fs::read_dir(dir).map_err(|e| e.to_string())? {
        let entry = entry.map_err(|e| e.to_string())?;
        let kind = entry.file_type().map_err(|e| e.to_string())?;
        if kind.is_dir() {
            freeze_directories(&entry.path())?;
        } else if !kind.is_file() {
            return Err("non-file in probe staging".into());
        }
    }
    fs::set_permissions(dir, fs::Permissions::from_mode(0o500)).map_err(|e| e.to_string())
}

/// Verifies the complete regular-file tree against a separately trusted manifest.
/// A manifest supplied by an untrusted caller confers no authority.
pub fn verify_tree(root: &Path, expected: &BTreeMap<PathBuf, String>) -> Result<(), String> {
    let metadata = fs::symlink_metadata(root).map_err(|e| e.to_string())?;
    if !metadata.file_type().is_dir() || expected.is_empty() {
        return Err("invalid probe root or empty manifest".into());
    }
    if expected.keys().any(|p| !valid_relative(p)) {
        return Err("invalid manifest path".into());
    }
    let mut found = BTreeSet::new();
    walk(root, root, expected, &mut found)?;
    if found != expected.keys().cloned().collect() {
        return Err("probe closure differs from manifest".into());
    }
    for (name, hash) in expected {
        if digest(&root.join(name))? != *hash {
            return Err(format!("probe digest mismatch: {}", name.display()));
        }
    }
    Ok(())
}

/// Copies an already-reviewed closure into a new private directory. The expected
/// manifest must come from the reviewed artifact, not from the source tree.
pub fn stage_tree(source: &Path, destination: &Path, expected: &BTreeMap<PathBuf, String>) -> Result<(), String> {
    verify_tree(source, expected)?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::DirBuilderExt;
        let mut builder = fs::DirBuilder::new();
        builder.mode(0o700);
        builder.create(destination).map_err(|e| format!("cannot create private staging: {e}"))?;
    }
    #[cfg(not(unix))]
    fs::create_dir(destination).map_err(|e| format!("cannot create private staging: {e}"))?;
    for (name, hash) in expected {
        let target = destination.join(name);
        if let Some(parent) = target.parent() {
            fs::create_dir_all(parent).map_err(|e| e.to_string())?;
        }
        let bytes = fs::read(source.join(name)).map_err(|e| e.to_string())?;
        if hex::encode(Sha256::digest(&bytes)) != *hash {
            return Err(format!("source changed: {}", name.display()));
        }
        let mut options = fs::OpenOptions::new();
        options.write(true).create_new(true);
        #[cfg(unix)]
        {
            use std::os::unix::fs::OpenOptionsExt;
            options.mode(0o400);
        }
        let mut file = options.open(&target).map_err(|e| e.to_string())?;
        file.write_all(&bytes).map_err(|e| e.to_string())?;
    }
    verify_tree(destination, expected)?;
    #[cfg(unix)]
    freeze_directories(destination)?;
    verify_tree(destination, expected)
}

/// Run only while the caller holds the required ownership locks. Detects any
/// persistent closure or executable change before the caller may use the result.
pub fn checked_probe<T>(root: &Path, expected: &BTreeMap<PathBuf, String>, executable: &Path, executable_digest: &str, run: impl FnOnce() -> Result<T, String>) -> Result<T, String> {
    verify_tree(root, expected)?;
    if !executable.is_absolute() || fs::canonicalize(executable).map_err(|e| e.to_string())? != executable {
        return Err("probe executable must be its pinned canonical path".into());
    }
    if digest(executable)? != executable_digest {
        return Err("probe executable digest mismatch".into());
    }
    let result = run();
    verify_tree(root, expected)?;
    if fs::canonicalize(executable).map_err(|e| e.to_string())? != executable || digest(executable)? != executable_digest {
        return Err("probe executable changed".into());
    }
    result
}

/// Inputs require independent trusted enrollment. Passing caller-selected hashes
/// or an incomplete native-tool set does not qualify a recovery proof.
/// The built-in command-resolution checks cover the reviewed macOS command set;
/// other Unix hosts require their own reviewed command-resolution policy.
#[cfg(unix)]
pub struct ProcessProbe<'a> {
    pub root: &'a Path,
    pub manifest: &'a BTreeMap<PathBuf, String>,
    pub entry: &'a Path,
    pub node: &'a Path,
    pub node_digest: &'a str,
    pub native_tools: &'a BTreeMap<PathBuf, String>,
    pub owner_digest: &'a str,
}

#[cfg(target_os = "macos")]
fn require_macos_tools(tools: &BTreeMap<PathBuf, String>) -> Result<(), String> {
    let path = ["/usr/bin", "/bin", "/usr/sbin", "/sbin"];
    let mut resolved = Vec::new();
    for name in ["ps", "lsof", "sysctl", "launchctl", "perl", "getconf"] {
        let found = path.iter().map(|dir| Path::new(dir).join(name)).find(|candidate| candidate.is_file()).ok_or_else(|| format!("native tool {name} unavailable"))?;
        resolved.push(found);
    }
    // lock-identity chooses these absolute candidates ahead of PATH.
    for candidates in [["/bin/ps", "/usr/bin/ps"], ["/usr/sbin/sysctl", "/sbin/sysctl"], ["/usr/bin/perl", "/usr/bin/perl"]] {
        let found = candidates.into_iter().map(PathBuf::from).find(|candidate| candidate.is_file()).ok_or("native absolute tool unavailable")?;
        resolved.push(found);
    }
    for path in resolved {
        let canonical = fs::canonicalize(&path).map_err(|e| e.to_string())?;
        if !tools.contains_key(&canonical) {
            return Err(format!("native command {} is not pinned", path.display()));
        }
    }
    Ok(())
}

#[cfg(unix)]
impl ProcessProbe<'_> {
    /// Runs the pinned entry under both locks. Raw output is not yet a validated
    /// process proof; the caller must parse and bind it to the reviewed schema.
    pub fn run(&self, locks: &crate::recovery_locks::OwnershipLocks) -> Result<Vec<u8>, String> {
        fn check_tools(tools: &BTreeMap<PathBuf, String>) -> Result<(), String> {
            if tools.is_empty() {
                return Err("native tool pins are required".into());
            }
            for (path, expected) in tools {
                if !path.is_absolute() || fs::canonicalize(path).map_err(|e| e.to_string())? != *path || digest(path)? != *expected {
                    return Err(format!("native tool changed: {}", path.display()));
                }
            }
            #[cfg(target_os = "macos")]
            require_macos_tools(tools)?;
            Ok(())
        }
        if !valid_relative(self.entry) || !self.manifest.contains_key(self.entry) {
            return Err("entry is outside the pinned closure".into());
        }
        if !self.root.is_absolute() || fs::canonicalize(self.root).map_err(|e| e.to_string())? != self.root {
            return Err("staging root must be canonical".into());
        }
        let owner = locks.owner_file();
        let verify_owner = || if digest(owner)? == self.owner_digest { Ok(()) } else { Err("owner record changed".to_owned()) };
        locks.verify_held()?;
        verify_owner()?;
        check_tools(self.native_tools)?;
        let node = self.node.to_str().ok_or("node path is not UTF-8")?;
        let entry_path = self.root.join(self.entry);
        let entry = entry_path.to_str().ok_or("entry path is not UTF-8")?;
        let owner_arg = owner.to_str().ok_or("owner path is not UTF-8")?;
        let environment = BTreeMap::from([("PATH".to_owned(), "/usr/bin:/bin:/usr/sbin:/sbin".to_owned()), ("LANG".to_owned(), "C".to_owned()), ("LC_ALL".to_owned(), "C".to_owned())]);
        let result = checked_probe(self.root, self.manifest, self.node, self.node_digest, || {
            let output = rustright_process::probe::run_probe(node, &[entry, owner_arg], Some(&environment), Some(self.root), std::time::Duration::from_secs(120), 4 * 1024 * 1024)
                .map_err(|e| format!("process probe failed: {e:?}"))?;
            if output.code != 0 {
                return Err(format!("process probe refused (exit {})", output.code));
            }
            if output.stderr_nonempty_or_unreadable {
                return Err("process probe wrote stderr or it could not be read".into());
            }
            Ok(output.stdout)
        });
        locks.verify_held()?;
        verify_owner()?;
        check_tools(self.native_tools)?;
        result
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn refuses_changed_closure_and_executable() {
        let temp = tempfile::tempdir().unwrap();
        let root = temp.path().join("closure");
        fs::create_dir(&root).unwrap();
        let file = root.join("probe.mjs");
        let executable = temp.path().join("node");
        fs::write(&file, b"probe").unwrap();
        fs::write(&executable, b"node").unwrap();
        let executable = fs::canonicalize(executable).unwrap();
        let expected = BTreeMap::from([(PathBuf::from("probe.mjs"), digest(&file).unwrap())]);
        let executable_digest = digest(&executable).unwrap();
        assert!(checked_probe(&root, &expected, &executable, &executable_digest, || Ok(())).is_ok());
        assert!(checked_probe(&root, &expected, &executable, &executable_digest, || {
            fs::write(&file, b"changed").unwrap();
            Ok(())
        })
        .is_err());
        fs::write(&file, b"probe").unwrap();
        assert!(checked_probe(&root, &expected, &executable, &executable_digest, || {
            fs::write(&executable, b"changed").unwrap();
            Ok(())
        })
        .is_err());
        fs::remove_file(&executable).unwrap();
        assert!(checked_probe(&root, &expected, &executable, &executable_digest, || Ok(())).is_err());
        fs::remove_file(&file).unwrap();
        assert!(verify_tree(&root, &expected).is_err());
    }

    #[test]
    fn stages_only_exact_reviewed_files() {
        let temp = tempfile::tempdir().unwrap();
        let source = temp.path().join("source");
        let staged = temp.path().join("staged");
        fs::create_dir(&source).unwrap();
        fs::write(source.join("a.mjs"), b"reviewed").unwrap();
        let expected = BTreeMap::from([(PathBuf::from("a.mjs"), digest(&source.join("a.mjs")).unwrap())]);
        stage_tree(&source, &staged, &expected).unwrap();
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            assert_eq!(fs::metadata(&staged).unwrap().permissions().mode() & 0o777, 0o500);
        }
        assert!(stage_tree(&source, &staged, &expected).is_err());
        fs::write(source.join("extra"), b"unexpected").unwrap();
        assert!(verify_tree(&source, &expected).is_err());
        #[cfg(unix)]
        {
            use std::os::unix::fs::{symlink, PermissionsExt};
            fs::remove_file(source.join("extra")).unwrap();
            fs::remove_file(source.join("a.mjs")).unwrap();
            symlink(staged.join("a.mjs"), source.join("a.mjs")).unwrap();
            assert!(verify_tree(&source, &expected).is_err());
            fs::set_permissions(&staged, fs::Permissions::from_mode(0o700)).unwrap();
        }
    }

    #[cfg(unix)]
    #[test]
    fn binds_execution_to_locks_owner_and_pinned_program() {
        use std::os::unix::fs::PermissionsExt;
        let temp = tempfile::tempdir().unwrap();
        let root = fs::canonicalize(temp.path()).unwrap();
        let owner = root.join("owner.json");
        fs::write(&owner, b"owner").unwrap();
        let source = root.join("source");
        let staged = root.join("staged");
        fs::create_dir(&source).unwrap();
        fs::write(source.join("probe"), b"printf proof").unwrap();
        fs::write(source.join("noisy"), b"printf proof; printf warning >&2").unwrap();
        let manifest = BTreeMap::from([(PathBuf::from("probe"), digest(&source.join("probe")).unwrap()), (PathBuf::from("noisy"), digest(&source.join("noisy")).unwrap())]);
        stage_tree(&source, &staged, &manifest).unwrap();
        let shell = fs::canonicalize("/bin/sh").unwrap();
        let shell_digest = digest(&shell).unwrap();
        #[cfg(target_os = "macos")]
        let mut tools = BTreeMap::from([(shell.clone(), shell_digest.clone())]);
        #[cfg(not(target_os = "macos"))]
        let tools = BTreeMap::from([(shell.clone(), shell_digest.clone())]);
        #[cfg(target_os = "macos")]
        for name in ["ps", "lsof", "sysctl", "launchctl", "perl", "getconf"] {
            let path = ["/usr/bin", "/bin", "/usr/sbin", "/sbin"].iter().map(|dir| Path::new(dir).join(name)).find(|candidate| candidate.is_file()).unwrap();
            let path = fs::canonicalize(path).unwrap();
            tools.insert(path.clone(), digest(&path).unwrap());
        }
        #[cfg(target_os = "macos")]
        for path in ["/bin/ps", "/usr/sbin/sysctl", "/usr/bin/perl"] {
            let path = fs::canonicalize(path).unwrap();
            tools.insert(path.clone(), digest(&path).unwrap());
        }
        let owner_digest = digest(&owner).unwrap();
        let locks = crate::recovery_locks::OwnershipLocks::acquire(&owner).unwrap();
        let probe = ProcessProbe { root: &staged, manifest: &manifest, entry: Path::new("probe"), node: &shell, node_digest: &shell_digest, native_tools: &tools, owner_digest: &owner_digest };
        assert_eq!(probe.run(&locks).unwrap(), b"proof");
        let noisy = ProcessProbe { entry: Path::new("noisy"), ..probe };
        assert!(noisy.run(&locks).is_err());
        fs::write(&owner, b"different").unwrap();
        assert!(noisy.run(&locks).is_err());
        fs::set_permissions(&staged, fs::Permissions::from_mode(0o700)).unwrap();
    }
}
