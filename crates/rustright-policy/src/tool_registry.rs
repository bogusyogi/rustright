//! Immutable tool registry: tool roots pinned by digest and verified before each spawn.
//! Each registered executable is hashed once. Later verification compares only
//! the stable file identity (size, mtime, ctime) and rehashes when it changes.

use std::collections::BTreeMap;
use std::fs;
use std::io;
use std::path::Path;

use crate::error::{PolicyError, PolicyResult};
use crate::paths::{is_absolute, normalize, path_escapes_root};

/// Caller-provided tool description.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ToolInput {
    pub id: Option<String>,
    pub path: String,
    pub root: Option<String>,
    pub sha256: String,
    pub mutable: bool,
    pub version: Option<String>,
}

/// An immutable tool root.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ImmutableTool {
    pub path: String,
    pub root: String,
    pub sha256: String,
    pub version: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ToolRecord {
    pub id: String,
    pub tool: ImmutableTool,
}

/// The event carried by a tool-changed error.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ToolChangedEvent {
    pub tool_id: String,
    pub path: String,
    pub expected_sha256: String,
    pub observed_sha256: Option<String>,
    pub reason: String,
    pub registration_action: &'static str,
}

/// Typed rejection for a changed, missing, or digest-mismatched executable.
#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
#[error("immutable tool changed: {}", .event.tool_id)]
pub struct ToolChangedError {
    pub event: ToolChangedEvent,
}

impl ToolChangedError {
    fn new(tool: &ToolRecord, observed: Option<String>, reason: &str) -> Box<Self> {
        Box::new(Self {
            event: ToolChangedEvent {
                tool_id: tool.id.clone(),
                path: tool.tool.path.clone(),
                expected_sha256: tool.tool.sha256.clone(),
                observed_sha256: observed,
                reason: reason.to_string(),
                registration_action: "re-register immutable tool digest, stage the RustRight runtime, & retry",
            },
        })
    }

    pub fn message(&self) -> String {
        format!("immutable tool changed: {} ({})", self.event.tool_id, self.event.reason)
    }
}

#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
pub enum ToolRegistryError {
    #[error("{0}")]
    Policy(PolicyError),
    #[error("{}", .0.message())]
    Changed(Box<ToolChangedError>),
}

impl From<PolicyError> for ToolRegistryError {
    fn from(error: PolicyError) -> Self {
        Self::Policy(error)
    }
}

impl From<Box<ToolChangedError>> for ToolRegistryError {
    fn from(error: Box<ToolChangedError>) -> Self {
        Self::Changed(error)
    }
}

impl From<ToolRegistryError> for rustright_core::RkError {
    fn from(error: ToolRegistryError) -> Self {
        match error {
            ToolRegistryError::Policy(policy) => policy.into(),
            ToolRegistryError::Changed(changed) => rustright_core::RkError::coded(rustright_core::ErrorCode::ToolChanged, changed.message()),
        }
    }
}

fn is_sha256_hex(value: &str) -> bool {
    value.len() == 64 && value.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
}

/// Build the immutable tool root for `tool`.
pub fn immutable_tool_root(tool: &ToolInput) -> PolicyResult<ImmutableTool> {
    if !is_absolute(&tool.path) || !is_sha256_hex(&tool.sha256) {
        return Err(PolicyError::plain("immutable tool requires absolute path & sha256"));
    }
    let root = tool.root.clone().unwrap_or_else(|| tool.path.clone());
    if tool.mutable || path_escapes_root(&root, &tool.path) {
        return Err(PolicyError::plain("tool must remain inside immutable root"));
    }
    Ok(ImmutableTool { path: normalize(&tool.path), root: normalize(&root), sha256: tool.sha256.clone(), version: tool.version.clone() })
}

/// Stable identity of a regular file.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
struct Identity {
    size: u64,
    mtime_ns: i128,
    ctime_ns: i128,
}

fn io_code(error: &io::Error, fallback: &str) -> String {
    match error.kind() {
        io::ErrorKind::NotFound => "ENOENT".into(),
        io::ErrorKind::PermissionDenied => "EACCES".into(),
        _ => fallback.into(),
    }
}

#[cfg(unix)]
fn identity_of(metadata: &fs::Metadata) -> Identity {
    use std::os::unix::fs::MetadataExt;
    Identity {
        size: metadata.size(),
        mtime_ns: i128::from(metadata.mtime()) * 1_000_000_000 + i128::from(metadata.mtime_nsec()),
        ctime_ns: i128::from(metadata.ctime()) * 1_000_000_000 + i128::from(metadata.ctime_nsec()),
    }
}

#[cfg(not(unix))]
fn identity_of(metadata: &fs::Metadata) -> Identity {
    // No ctime in std on this platform; modification time stands in for it.
    let mtime_ns = metadata.modified().ok().and_then(|t| t.duration_since(std::time::UNIX_EPOCH).ok()).map_or(0, |d| i128::try_from(d.as_nanos()).unwrap_or(0));
    Identity { size: metadata.len(), mtime_ns, ctime_ns: mtime_ns }
}

fn read_identity(tool: &ToolRecord) -> Result<Identity, Box<ToolChangedError>> {
    let metadata = fs::symlink_metadata(&tool.tool.path).map_err(|e| ToolChangedError::new(tool, None, &io_code(&e, "unavailable")))?;
    if !metadata.is_file() {
        // "immutable tool is not a regular file" has no code, so the reason is `unavailable`.
        return Err(ToolChangedError::new(tool, None, "unavailable"));
    }
    Ok(identity_of(&metadata))
}

type Reader = Box<dyn Fn(&Path) -> io::Result<Vec<u8>> + Send + Sync>;

struct Record {
    tool: ToolRecord,
    identity: Identity,
}

/// Registry of immutable tools. `reader` is injectable so tests can count rehashes.
pub struct ImmutableToolRegistry {
    records: BTreeMap<String, Record>,
    reader: Reader,
}

impl Default for ImmutableToolRegistry {
    fn default() -> Self {
        Self::new()
    }
}

impl ImmutableToolRegistry {
    pub fn new() -> Self {
        Self::with_reader(Box::new(|path| fs::read(path)))
    }

    pub fn with_reader(reader: Reader) -> Self {
        Self { records: BTreeMap::new(), reader }
    }

    pub fn len(&self) -> usize {
        self.records.len()
    }

    pub fn is_empty(&self) -> bool {
        self.records.is_empty()
    }

    /// Verifies the digest at startup.
    pub fn register(&mut self, tool: &ToolInput) -> Result<ToolRecord, ToolRegistryError> {
        let normalized = immutable_tool_root(tool)?;
        let id = tool.id.clone().filter(|id| !id.is_empty()).unwrap_or_else(|| normalized.path.clone());
        if self.records.contains_key(&id) {
            return Err(PolicyError::plain(format!("tool is already registered: {id}")).into());
        }
        let record = ToolRecord { id: id.clone(), tool: normalized };
        let identity = self.verify_digest(&record, None)?;
        self.records.insert(id, Record { tool: record.clone(), identity });
        Ok(record)
    }

    /// Register every tool in `tools`.
    pub fn register_all(&mut self, tools: &[ToolInput]) -> Result<Vec<ToolRecord>, ToolRegistryError> {
        tools.iter().map(|tool| self.register(tool)).collect()
    }

    /// Call before every spawn. Rehashes only when identity changed.
    pub fn verify(&mut self, tool_id: &str) -> Result<ToolRecord, ToolRegistryError> {
        let (tool, known) = match self.records.get(tool_id) {
            Some(record) => (record.tool.clone(), record.identity),
            None => return Err(PolicyError::plain(format!("registered tool is required: {tool_id}")).into()),
        };
        let current = read_identity(&tool)?;
        if known != current {
            let identity = self.verify_digest(&tool, Some(current))?;
            if let Some(record) = self.records.get_mut(tool_id) {
                record.identity = identity;
            }
        }
        Ok(tool)
    }

    fn verify_digest(&self, tool: &ToolRecord, observed: Option<Identity>) -> Result<Identity, Box<ToolChangedError>> {
        let before = match observed {
            Some(identity) => identity,
            None => read_identity(tool)?,
        };
        let observed_sha = match (self.reader)(Path::new(&tool.tool.path)) {
            Ok(bytes) => rustright_core::sha256_hex(&bytes),
            Err(error) => return Err(ToolChangedError::new(tool, None, &io_code(&error, "unreadable"))),
        };
        let after = read_identity(tool)?;
        if before != after {
            return Err(ToolChangedError::new(tool, Some(observed_sha), "identity-changed-during-verification"));
        }
        if observed_sha != tool.tool.sha256 {
            let reason = if observed.is_some() { "identity-digest-mismatch" } else { "startup-digest-mismatch" };
            return Err(ToolChangedError::new(tool, Some(observed_sha), reason));
        }
        Ok(after)
    }
}
