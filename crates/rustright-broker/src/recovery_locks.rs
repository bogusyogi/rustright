//! RightKit-compatible offline recovery locks. These serialize the owner record;
//! they do not prove the owner or broker work has stopped.
use std::ffi::OsString;
use std::fs::{self, OpenOptions};
use std::io::Write;
use std::os::unix::fs::OpenOptionsExt;
use std::path::{Path, PathBuf};

fn suffix(path: &Path, text: &str) -> PathBuf {
    let mut name: OsString = path.as_os_str().to_owned();
    name.push(text);
    name.into()
}

fn host_name() -> Result<String, String> {
    let mut name = [0u8; 256];
    // SAFETY: name is a writable buffer of the given length.
    if unsafe { libc::gethostname(name.as_mut_ptr().cast(), name.len()) } != 0 {
        return Err("cannot read hostname".into());
    }
    let end = name.iter().position(|b| *b == 0).ok_or("hostname truncated")?;
    let name = std::str::from_utf8(&name[..end]).map_err(|e| e.to_string())?;
    if name.is_empty() {
        return Err("empty hostname".into());
    }
    Ok(name.to_owned())
}

struct Lock {
    path: PathBuf,
    body: Vec<u8>,
}

impl Lock {
    /// POSIX publication exposes only a complete body. Existing claims are never stolen.
    fn acquire(path: PathBuf, body: Vec<u8>) -> Result<Self, String> {
        let temporary = suffix(&path, &format!(".{}.tmp", uuid::Uuid::new_v4()));
        let mut created = false;
        let result = (|| {
            let mut file = OpenOptions::new().write(true).create_new(true).mode(0o600).open(&temporary).map_err(|e| e.to_string())?;
            created = true;
            file.write_all(&body).map_err(|e| e.to_string())?;
            file.sync_all().map_err(|e| e.to_string())?;
            fs::hard_link(&temporary, &path).map_err(|e| format!("{} is busy or unavailable: {e}", path.display()))?;
            Ok(Self { path, body })
        })();
        if created {
            let _ = fs::remove_file(temporary);
        }
        result
    }

    fn still_held(&self) -> bool {
        fs::symlink_metadata(&self.path).is_ok_and(|meta| meta.file_type().is_file()) && fs::read(&self.path).is_ok_and(|bytes| bytes == self.body)
    }
}

impl Drop for Lock {
    fn drop(&mut self) {
        if self.still_held() {
            let _ = fs::remove_file(&self.path);
        }
    }
}

/// A claim followed by a mark lock, released in reverse order. Existing or
/// unreadable locks fail closed; this helper never reclaims a stale lock.
pub struct OwnershipLocks {
    mark: Lock,
    reclaim: Lock,
    owner_file: PathBuf,
}

impl OwnershipLocks {
    /// Recheck immediately before consuming proof and before publication.
    pub fn verify_held(&self) -> Result<(), String> {
        if self.reclaim.still_held() && self.mark.still_held() {
            Ok(())
        } else {
            Err("recovery ownership lock changed or disappeared".into())
        }
    }

    /// The exact owner record whose locks this value holds.
    pub fn owner_file(&self) -> &Path {
        &self.owner_file
    }

    pub fn acquire(owner_file: &Path) -> Result<Self, String> {
        if !owner_file.is_absolute() {
            return Err("owner file must be absolute".into());
        }
        let pid = std::process::id();
        let started = rustright_process::process_identity(pid).start_time_ms.ok_or("own process start unavailable")?;
        let host = host_name()?;
        let nonce = uuid::Uuid::new_v4().to_string();
        let now = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map_err(|e| e.to_string())?.as_millis();
        let at = rustright_service::time::iso8601_utc_millis(u64::try_from(now).map_err(|e| e.to_string())?);
        let claim =
            serde_json::to_vec(&serde_json::json!({"schema":"rightkit.build-ownership/1", "handle":nonce, "host":host, "pid":pid, "startedMs":started, "acquiredAt":at})).map_err(|e| e.to_string())?;
        let mark = serde_json::to_vec(
            &serde_json::json!({"schema":"rightkit.build-ownership-mark-lock/1", "pid":pid, "startedMs":started, "bootId":null, "host":host, "nonce":uuid::Uuid::new_v4().to_string(), "at":at}),
        )
        .map_err(|e| e.to_string())?;
        let reclaim = Lock::acquire(suffix(owner_file, ".reclaim"), claim)?;
        let mark = Lock::acquire(suffix(owner_file, ".mark.lock"), mark)?;
        Ok(Self { mark, reclaim, owner_file: owner_file.to_path_buf() })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn serializes_and_preserves_other_claims() {
        let temp = tempfile::tempdir().unwrap();
        let owner = temp.path().join("owner.json");
        fs::write(&owner, b"original").unwrap();
        let held = OwnershipLocks::acquire(&owner).unwrap();
        assert!(held.verify_held().is_ok());
        assert!(OwnershipLocks::acquire(&owner).is_err());
        let claim: serde_json::Value = serde_json::from_slice(&fs::read(suffix(&owner, ".reclaim")).unwrap()).unwrap();
        assert_eq!(claim["pid"], std::process::id());
        let mark: serde_json::Value = serde_json::from_slice(&fs::read(suffix(&owner, ".mark.lock")).unwrap()).unwrap();
        assert_eq!(mark["schema"], "rightkit.build-ownership-mark-lock/1");
        drop(held);
        assert!(!suffix(&owner, ".reclaim").exists());
        assert!(!suffix(&owner, ".mark.lock").exists());
        assert_eq!(fs::read(&owner).unwrap(), b"original");
        fs::write(suffix(&owner, ".mark.lock"), b"other").unwrap();
        assert!(OwnershipLocks::acquire(&owner).is_err());
        assert!(!suffix(&owner, ".reclaim").exists());
        assert_eq!(fs::read(suffix(&owner, ".mark.lock")).unwrap(), b"other");
    }

    #[test]
    fn refuses_changed_lock_and_never_removes_it() {
        let temp = tempfile::tempdir().unwrap();
        let owner = temp.path().join("owner.json");
        let held = OwnershipLocks::acquire(&owner).unwrap();
        fs::write(suffix(&owner, ".mark.lock"), b"changed").unwrap();
        assert!(held.verify_held().is_err());
        drop(held);
        assert_eq!(fs::read(suffix(&owner, ".mark.lock")).unwrap(), b"changed");
    }
}
