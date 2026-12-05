//! BR3: the cutover applies the config keys this build removed and renamed, `rustright_config::RENAMED_KEYS` and
//! `rustright_config::REMOVED_KEYS`, to the live config before the new broker reads it.
//!
//! Keys are full dotted paths from the config root (`buildRules.checkAdmission.mode`). Renames apply first, because a
//! removed key may be the parent of a renamed one (`buildRules.checkAdmission` is removed after its trusted gate moved).
//!
//! The edit is a splice on the file's own text, never a re-serialisation: every byte that is not part of a removed or
//! renamed key (spacing, line breaks, key order, the BOM, every other value) stays exactly as it was. A config that names
//! none of the keys comes out byte for byte unchanged. Each key that is removed or moved is reported with its old value,
//! so the dry run can list it and the cutover can record it in its receipt and progress log.
//!
//! A key present twice in the same object, or a rename whose target is already set, refuses the migration rather than
//! guess which value the operator meant.
//!
//! [`gate_config_change`] is the one gate for a candidate config (BR3): it applies the migration to the candidate, validates
//! it, judges every changed key against the live bytes, and returns a [`ConfigChangePlan`] (typed candidate, exact bytes to
//! install and to restore, [`ConfigChangeRecord`] with digests, migration identifiers and the complete semantic diff).
//! Bootstrap runs the same judgement ([`judge_config_change`]) on its merged config. [`restore_prior_config`] is the rollback
//! hook: it puts the exact prior bytes back and reads them back.

use crate::fsutil::{sha256_hex, write_atomic};
use rustright_config::config::{authorize_config_change_in, ChangeContext, ConfigDiffEntry, UnnamedChange};
use rustright_config::{BrokerConfig, Platform, REMOVED_KEYS, RENAMED_KEYS};
use rustright_core::{RkError, RkResult};
use serde::{Deserialize, Serialize};
use serde_json::Value;
use std::collections::BTreeSet;
use std::fs;
use std::path::Path;

/// Fields a renamed object keeps when it moves: the new object holds only these, as `rustright_config::RENAMED_KEYS`
/// documents for the trusted gate (`treeSha256` and `treeManifest` are dropped; the validator refuses unknown fields).
const TRIMMED_RENAMES: &[(&str, &[&str])] = &[("buildRules.checkAdmission.trustedGate", &["path", "sha256"])];

/// One key the migration removed (`moved_to` is `None`) or moved to another dotted path, with its value before the change.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct KeyChange {
    /// The dotted path the config carried, for example `buildRules.routeToCi`.
    pub key: String,
    /// The dotted path the value now lives under, for a renamed key.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub moved_to: Option<String>,
    /// The value as the config held it.
    pub old_value: Value,
}

impl KeyChange {
    /// One line for the dry run and the progress log.
    pub fn describe(&self) -> String {
        match &self.moved_to {
            Some(to) => format!("{} moved to {to} (old value {})", self.key, self.old_value),
            None => format!("{} removed (old value {})", self.key, self.old_value),
        }
    }
}

/// A config after the migration: its text, and the changes made to it. `text` equals the input when `changes` is empty.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct KeyMigration {
    pub text: String,
    pub changes: Vec<KeyChange>,
}

/// Applies [`RENAMED_KEYS`] and then [`REMOVED_KEYS`] to the config text.
pub fn migrate_keys(text: &str) -> RkResult<KeyMigration> {
    migrate_with(text, REMOVED_KEYS, RENAMED_KEYS)
}

/// [`migrate_keys`] over the config's bytes, for the cutover's copy of the file. The bytes must be UTF-8.
pub fn migrate_key_bytes(bytes: &[u8]) -> RkResult<(Vec<u8>, Vec<KeyChange>)> {
    let text = std::str::from_utf8(bytes).map_err(|_| RkError::new("the config is not UTF-8"))?;
    let migration = migrate_keys(text)?;
    Ok((migration.text.into_bytes(), migration.changes))
}

/// The config as the new broker reads it, parsed: the bytes with the removed and renamed keys migrated (BR3).
pub fn migrated_value(bytes: &[u8]) -> RkResult<Value> {
    let (migrated, _) = migrate_key_bytes(bytes)?;
    let text = std::str::from_utf8(&migrated).map_err(|_| RkError::new("the config is not UTF-8"))?;
    serde_json::from_str(text.trim_start_matches('\u{feff}')).map_err(|error| RkError::new(format!("the config is not valid JSON: {error}")))
}

/// [`migrate_keys`] with the key lists given. Kept separate so the splice is tested without depending on which keys the
/// config crate lists at a given time.
fn migrate_with(text: &str, removed: &[&str], renamed: &[(&str, &str)]) -> RkResult<KeyMigration> {
    let mut current = text.to_owned();
    let mut changes = Vec::new();
    for &(from, to) in renamed {
        if let Some(change) = move_key(&mut current, from, to)? {
            changes.push(change);
        }
    }
    for &key in removed {
        if let Some(change) = remove_key(&mut current, key)? {
            changes.push(change);
        }
    }
    Ok(KeyMigration { text: current, changes })
}

/// BR3: refuses an upgrade whose candidate config changes a key no migration names. `live` is the installed config as the
/// running broker reads it; `next` is the candidate as the new broker reads it (removed and renamed keys already migrated).
/// Every operator-set key survives unless the change names it, so a budget, retention, priority, root or socket change that
/// is not in `rustright_config::config::NAMED_MIGRATIONS` (or in `named`) stops the upgrade before anything is stopped. The
/// error lists every unnamed key path.
///
/// `named` must come from a release's declared migrations, never from the candidate itself (a key named only because the
/// candidate states it would let the candidate authorize its own change). New callers use [`gate_config_change`], which
/// takes [`ReleaseMigration`]s, validates the candidate, and returns the typed candidate, the semantic diff and the exact
/// prior bytes; this function remains for callers that already hold parsed values.
pub fn refuse_unnamed_config_changes(live: &Value, next: &Value, named: &[&str]) -> RkResult<()> {
    let unnamed = rustright_config::config::unnamed_config_changes(live, next, named);
    if unnamed.is_empty() {
        return Ok(());
    }
    Err(RkError::new(format!("the candidate config changes keys no migration names: {}; carry the live values over, or name each key in the change before upgrading (BR3)", unnamed.join(", "))))
}

/// One release migration the caller names for this change: an identifier for the receipt and the key paths (or key-path
/// prefixes) it changes on purpose. Only a key named here, in `rustright_config::config::NAMED_MIGRATIONS`, in
/// `REMOVED_KEYS`/`RENAMED_KEYS`, in `RELEASE_ADDITIONS` or declared generated passes; the candidate never names its own.
#[derive(Debug, Clone, Copy)]
pub struct ReleaseMigration<'a> {
    pub id: &'a str,
    pub keys: &'a [&'a str],
}

/// Inputs of [`gate_config_change`], the one gate for a candidate config (`--config-next` and the cutover's own config).
#[derive(Debug, Clone, Copy)]
pub struct ConfigGateInput<'a> {
    /// The installed config's exact bytes, as the running broker reads them. Only has to parse as JSON.
    pub prior_bytes: &'a [u8],
    /// The candidate config's bytes, before the release's removed and renamed keys are migrated.
    pub candidate_bytes: &'a [u8],
    /// The explicit release migrations this change names.
    pub migrations: &'a [ReleaseMigration<'a>],
    /// [`ChangeContext::Installer`] for a cutover candidate: the candidate cannot authorize its own additions.
    pub context: ChangeContext,
    /// The caller's clock now, in the same milliseconds as `deadline_ms`.
    pub now_ms: u64,
    /// The absolute deadline of the whole operation. A gate that starts at or past it refuses before reading anything.
    pub deadline_ms: Option<u64>,
}

/// What a refused config change reports: every unnamed change with its key path and values (empty when the refusal is not
/// about keys: unreadable bytes, an invalid candidate, an expired deadline) and one message.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ConfigRefusal {
    pub unnamed: Vec<UnnamedChange>,
    pub message: String,
}

impl From<ConfigRefusal> for RkError {
    fn from(refusal: ConfigRefusal) -> Self {
        RkError::new(refusal.message)
    }
}

/// The complete record of an allowed config change, for the cutover's receipt and its rollback journal: digests of the
/// exact prior and installed bytes, the migration identifiers, every key the candidate migration removed or moved, and the
/// full semantic diff with the reason each change is allowed. The prior bytes themselves are held by
/// [`ConfigChangePlan::prior_bytes`] and written by the journal's `record_config_swap`.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ConfigChangeRecord {
    pub prior_sha256: String,
    pub candidate_sha256: String,
    pub migration_ids: Vec<String>,
    pub key_changes: Vec<KeyChange>,
    pub diff: Vec<ConfigDiffEntry>,
}

/// An allowed change: the validated typed candidate, the exact bytes to install, the exact prior bytes, and the record.
#[derive(Debug)]
pub struct ConfigChangePlan {
    pub candidate: BrokerConfig,
    /// The candidate's bytes with the removed and renamed keys migrated: what the cutover installs.
    pub candidate_bytes: Vec<u8>,
    /// The installed config's exact bytes, untouched: what a rollback restores.
    pub prior_bytes: Vec<u8>,
    pub record: ConfigChangeRecord,
}

impl ConfigChangePlan {
    /// Puts the exact prior bytes back at `config_path` and reads them back; see [`restore_prior_config`].
    pub fn restore(&self, config_path: &Path, platform: Platform) -> RkResult<ConfigRestoreOutcome> {
        restore_prior_config(config_path, Some(&self.prior_bytes), platform)
    }
}

/// The result of putting a config back: the digest it should have and the digest read back from disk.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ConfigRestoreOutcome {
    pub path: String,
    /// The digest of the prior bytes, or `None` when the config did not exist before.
    pub expected_sha256: Option<String>,
    /// The digest of the file as read back after the restore, or `None` when it is absent.
    pub readback_sha256: Option<String>,
}

/// Refuses an operation that starts at or past its absolute deadline, before it changes anything.
pub fn refuse_past_deadline(now_ms: u64, deadline_ms: Option<u64>, what: &str) -> RkResult<()> {
    match deadline_ms {
        Some(deadline) if now_ms >= deadline => Err(RkError::new(format!("{what} started at {now_ms} ms, at or past its deadline of {deadline} ms; nothing was changed"))),
        _ => Ok(()),
    }
}

fn parse_config_bytes(bytes: &[u8], what: &str) -> RkResult<Value> {
    let text = std::str::from_utf8(bytes).map_err(|_| RkError::new(format!("{what} is not UTF-8")))?;
    serde_json::from_str(text.trim_start_matches('\u{feff}')).map_err(|error| RkError::new(format!("{what} is not valid JSON: {error}")))
}

fn covers(entry: &str, path: &str) -> bool {
    path == entry || path.strip_prefix(entry).is_some_and(|rest| rest.starts_with('.'))
}

/// The semantic diff and migration identifiers of a change that passed.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ConfigJudgement {
    pub diff: Vec<ConfigDiffEntry>,
    pub migration_ids: Vec<String>,
}

/// Judges `candidate` against `prior` (both as JSON values; `prior` before any migration): every changed key must be named
/// by a release migration, a listed release addition, a retired default, a legacy move, a removed or renamed key, or be
/// declared generated. Returns the complete diff or a [`ConfigRefusal`] listing every unnamed change, so bootstrap and
/// the cutover apply the same gate. A prior that names both an old key and its new name with different values is refused.
pub fn judge_config_change(prior: &Value, candidate: &Value, migrations: &[ReleaseMigration<'_>], context: ChangeContext) -> Result<ConfigJudgement, ConfigRefusal> {
    let named: Vec<&str> = migrations.iter().flat_map(|migration| migration.keys.iter().copied()).collect();
    let authorized = authorize_config_change_in(prior, candidate, &named, context).map_err(|unnamed| {
        let lines: Vec<String> = unnamed.iter().map(UnnamedChange::describe).collect();
        ConfigRefusal {
            message: format!("the candidate config changes keys no migration names: {}; carry the live values over, or name each key in the change before anything is stopped (BR3)", lines.join("; ")),
            unnamed,
        }
    })?;
    let mut ids = BTreeSet::new();
    for entry in &authorized.diff {
        let reason = entry.reason.as_str();
        if let Some(from) = reason.strip_prefix("renamed from ") {
            ids.insert(format!("rename:{}->{}", from.split(';').next().unwrap_or(from), entry.key_path));
        } else if reason.starts_with("removed by this release") {
            ids.insert(format!("remove:{}", entry.key_path));
        } else if reason.starts_with("retired shipped default") {
            ids.insert(format!("retired-default:{}", entry.key_path));
        } else if reason.starts_with("release addition") {
            ids.insert(format!("release-addition:{}", entry.key_path));
        } else if reason.starts_with("moved from") {
            ids.insert(format!("move:{}", entry.key_path));
        }
        for migration in migrations {
            if migration.keys.iter().any(|key| covers(key, &entry.key_path)) && reason == "named migration" {
                ids.insert(migration.id.to_owned());
            }
        }
    }
    Ok(ConfigJudgement { diff: authorized.diff, migration_ids: ids.into_iter().collect() })
}

/// The gate for a candidate config, run before anything is stopped. In order: the deadline; the live bytes parse; the
/// candidate's removed and renamed keys are migrated as a byte splice; the migrated candidate passes this build's
/// validator; and every key it changes against the live config is named ([`judge_config_change`]). No key is named just
/// because only the candidate states it: an addition passes only through a listed release addition, a named migration, or
/// a declared generated key. On success the plan carries the typed candidate, the exact bytes to install and to restore,
/// the migration identifiers and the complete semantic diff.
pub fn gate_config_change(input: &ConfigGateInput<'_>) -> Result<ConfigChangePlan, ConfigRefusal> {
    let refuse = |message: String| ConfigRefusal { unnamed: Vec::new(), message };
    refuse_past_deadline(input.now_ms, input.deadline_ms, "the configuration check").map_err(|error| refuse(error.message))?;
    let prior = parse_config_bytes(input.prior_bytes, "the live config").map_err(|error| refuse(error.message))?;
    let (installed, key_changes) = migrate_key_bytes(input.candidate_bytes).map_err(|error| refuse(format!("the candidate config: {}", error.message)))?;
    let candidate_value = parse_config_bytes(&installed, "the candidate config").map_err(|error| refuse(error.message))?;
    let candidate = rustright_config::validate_broker_config(&candidate_value).map_err(|error| refuse(format!("the candidate config is invalid: {}", error.message)))?;
    let judgement = judge_config_change(&prior, &candidate_value, input.migrations, input.context)?;
    let mut ids: BTreeSet<String> = judgement.migration_ids.into_iter().collect();
    for change in &key_changes {
        ids.insert(match &change.moved_to {
            Some(to) => format!("rename:{}->{to}", change.key),
            None => format!("remove:{}", change.key),
        });
    }
    Ok(ConfigChangePlan {
        candidate,
        record: ConfigChangeRecord {
            prior_sha256: sha256_hex(input.prior_bytes),
            candidate_sha256: sha256_hex(&installed),
            migration_ids: ids.into_iter().collect(),
            key_changes,
            diff: judgement.diff,
        },
        candidate_bytes: installed,
        prior_bytes: input.prior_bytes.to_vec(),
    })
}

/// Puts `prior` back at `path` (atomically, owner-only), or removes the file when there was no prior config, then reads
/// the file back. A readback that is not exactly the prior bytes is an error, so a rollback never reports a restore it did
/// not make. Returns the expected and the read-back digests.
pub fn restore_prior_config(path: &Path, prior: Option<&[u8]>, platform: Platform) -> RkResult<ConfigRestoreOutcome> {
    match prior {
        Some(bytes) => write_atomic(path, bytes, 0o600, platform)?,
        None => match fs::remove_file(path) {
            Ok(()) => {}
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
            Err(error) => return Err(RkError::new(format!("cannot remove {}: {error}", path.display()))),
        },
    }
    let readback = match fs::read(path) {
        Ok(bytes) => Some(bytes),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => None,
        Err(error) => return Err(RkError::new(format!("cannot read back {}: {error}", path.display()))),
    };
    let outcome = ConfigRestoreOutcome { path: path.to_string_lossy().into_owned(), expected_sha256: prior.map(sha256_hex), readback_sha256: readback.as_deref().map(sha256_hex) };
    if readback.as_deref() != prior {
        return Err(RkError::new(format!("restoring {} did not read back the prior bytes (expected {:?}, read {:?})", path.display(), outcome.expected_sha256, outcome.readback_sha256)));
    }
    Ok(outcome)
}

/// One JSON value's place in the text: `start` is its first byte, `end` the byte after its last.
#[derive(Debug)]
struct Node {
    start: usize,
    end: usize,
    /// The members, when the value is an object.
    members: Option<Vec<Member>>,
}

/// One `"key": value` pair of an object. `key_start` is the opening quote of the key.
#[derive(Debug)]
struct Member {
    key: String,
    key_start: usize,
    node: Node,
}

struct Parser<'a> {
    text: &'a str,
    bytes: &'a [u8],
    pos: usize,
}

impl Parser<'_> {
    fn peek(&self) -> Option<u8> {
        self.bytes.get(self.pos).copied()
    }

    fn skip_ws(&mut self) {
        while matches!(self.peek(), Some(b' ' | b'\t' | b'\r' | b'\n')) {
            self.pos += 1;
        }
    }

    fn fail(&self, what: &str) -> RkError {
        RkError::new(format!("the config is not valid JSON at byte {}: {what}", self.pos))
    }

    fn expect(&mut self, byte: u8) -> RkResult<()> {
        self.skip_ws();
        if self.peek() == Some(byte) {
            self.pos += 1;
            Ok(())
        } else {
            Err(self.fail(&format!("expected '{}'", byte as char)))
        }
    }

    /// A string token, decoded. `pos` is on the opening quote.
    fn string(&mut self) -> RkResult<String> {
        let start = self.pos;
        if self.peek() != Some(b'"') {
            return Err(self.fail("expected a string"));
        }
        self.pos += 1;
        while let Some(byte) = self.peek() {
            match byte {
                b'\\' => self.pos += 2,
                b'"' => {
                    self.pos += 1;
                    return serde_json::from_str::<String>(&self.text[start..self.pos]).map_err(|error| self.fail(&error.to_string()));
                }
                _ => self.pos += 1,
            }
        }
        Err(self.fail("unterminated string"))
    }

    fn value(&mut self) -> RkResult<Node> {
        self.skip_ws();
        let start = self.pos;
        match self.peek() {
            Some(b'{') => {
                self.pos += 1;
                let mut members = Vec::new();
                self.skip_ws();
                if self.peek() == Some(b'}') {
                    self.pos += 1;
                } else {
                    loop {
                        self.skip_ws();
                        let key_start = self.pos;
                        let key = self.string()?;
                        self.expect(b':')?;
                        let node = self.value()?;
                        members.push(Member { key, key_start, node });
                        self.skip_ws();
                        match self.peek() {
                            Some(b',') => self.pos += 1,
                            Some(b'}') => {
                                self.pos += 1;
                                break;
                            }
                            _ => return Err(self.fail("expected ',' or '}'")),
                        }
                    }
                }
                Ok(Node { start, end: self.pos, members: Some(members) })
            }
            Some(b'[') => {
                self.pos += 1;
                self.skip_ws();
                if self.peek() == Some(b']') {
                    self.pos += 1;
                } else {
                    loop {
                        self.value()?;
                        self.skip_ws();
                        match self.peek() {
                            Some(b',') => self.pos += 1,
                            Some(b']') => {
                                self.pos += 1;
                                break;
                            }
                            _ => return Err(self.fail("expected ',' or ']'")),
                        }
                    }
                }
                Ok(Node { start, end: self.pos, members: None })
            }
            Some(b'"') => {
                self.string()?;
                Ok(Node { start, end: self.pos, members: None })
            }
            Some(b't') | Some(b'f') | Some(b'n') => {
                let rest = &self.text[self.pos..];
                let literal = ["true", "false", "null"].into_iter().find(|literal| rest.starts_with(*literal)).ok_or_else(|| self.fail("expected a value"))?;
                self.pos += literal.len();
                Ok(Node { start, end: self.pos, members: None })
            }
            Some(b'-' | b'0'..=b'9') => {
                while matches!(self.peek(), Some(b'-' | b'+' | b'.' | b'e' | b'E' | b'0'..=b'9')) {
                    self.pos += 1;
                }
                Ok(Node { start, end: self.pos, members: None })
            }
            _ => Err(self.fail("expected a value")),
        }
    }
}

/// Parses the whole text as one JSON object and returns its span tree. A leading BOM is skipped and stays in the text.
fn parse_root(text: &str) -> RkResult<Node> {
    let skip = if text.starts_with('\u{feff}') { '\u{feff}'.len_utf8() } else { 0 };
    let mut parser = Parser { text, bytes: text.as_bytes(), pos: skip };
    parser.skip_ws();
    if parser.peek() != Some(b'{') {
        return Err(RkError::new("the config is not a JSON object"));
    }
    let root = parser.value()?;
    parser.skip_ws();
    if parser.pos != text.len() {
        return Err(parser.fail("trailing content after the object"));
    }
    Ok(root)
}

/// Splits a dotted path into its segments; every segment must be non-empty.
fn split_path(path: &str) -> RkResult<Vec<&str>> {
    let segments: Vec<&str> = path.split('.').collect();
    if segments.iter().any(|segment| segment.is_empty()) {
        return Err(RkError::new(format!("config key {path} is not a dotted path")));
    }
    Ok(segments)
}

/// The index of the one member called `key`. More than one refuses: the migration would change which value counts.
fn unique_index(members: &[Member], key: &str) -> RkResult<Option<usize>> {
    let mut found = None;
    for (index, member) in members.iter().enumerate() {
        if member.key == key {
            if found.is_some() {
                return Err(RkError::new(format!("the config names {key} more than once; keep one and rerun")));
            }
            found = Some(index);
        }
    }
    Ok(found)
}

/// The object at the dotted `parents` path (empty: the root), or `None` when a parent is missing. A parent that is not an
/// object is an error: nothing can be moved out of, or into, a value that is not an object.
fn object_at<'a>(root: &'a Node, parents: &[&str]) -> RkResult<Option<&'a Node>> {
    let mut node = root;
    for (depth, segment) in parents.iter().enumerate() {
        let members = node.members.as_deref().unwrap_or(&[]);
        let Some(index) = unique_index(members, segment)? else { return Ok(None) };
        node = &members[index].node;
        if node.members.is_none() {
            return Err(RkError::new(format!("config section {} is not an object", parents[..=depth].join("."))));
        }
    }
    Ok(Some(node))
}

/// Removes the member at `index` of `object`, with its separator, and nothing else.
fn remove_member(text: &mut String, object: &Node, index: usize) {
    let members = object.members.as_deref().unwrap_or(&[]);
    let member = &members[index];
    if index + 1 < members.len() {
        // The member, its comma and the space before the next key: the next key takes its place on the line.
        text.replace_range(member.key_start..members[index + 1].key_start, "");
    } else if index > 0 {
        // The last member: its comma and everything after the previous value, up to the closing brace.
        text.replace_range(members[index - 1].node.end..member.node.end, "");
    } else {
        // The only member: the object is left empty.
        text.replace_range(object.start + 1..object.end - 1, "");
    }
}

/// Appends `"key": value_text` to `object` as its last member, after the last member's value. The new member takes the
/// last member's indentation when that member starts its own line. An empty object takes the member straight away.
fn append_member(text: &mut String, object: &Node, key: &str, value_text: &str) -> RkResult<()> {
    let key_json = key_json(key);
    let members = object.members.as_deref().unwrap_or(&[]);
    let Some(last) = members.last() else {
        text.insert_str(object.start + 1, &format!("{key_json}: {value_text}"));
        return Ok(());
    };
    let line_start = text[..last.key_start].rfind('\n').map_or(0, |index| index + 1);
    let lead = &text[line_start..last.key_start];
    let insertion = if !lead.is_empty() && lead.bytes().all(|byte| byte == b' ' || byte == b'\t') { format!(",\n{lead}{key_json}: {value_text}") } else { format!(", {key_json}: {value_text}") };
    text.insert_str(last.node.end, &insertion);
    Ok(())
}

/// A key as a JSON string literal.
fn key_json(key: &str) -> String {
    serde_json::to_string(key).unwrap_or_else(|_| format!("\"{key}\""))
}

/// The value at `node`, parsed.
fn old_value(text: &str, node: &Node) -> RkResult<Value> {
    serde_json::from_str::<Value>(&text[node.start..node.end]).map_err(|error| RkError::new(format!("cannot read a removed config value: {error}")))
}

/// Removes the dotted `path` when the config holds it. Returns the change, or `None` when the key is absent.
fn remove_key(text: &mut String, path: &str) -> RkResult<Option<KeyChange>> {
    let segments = split_path(path)?;
    let Some((leaf, parents)) = segments.split_last() else { return Ok(None) };
    let root = parse_root(text)?;
    let Some(object) = object_at(&root, parents)? else { return Ok(None) };
    let members = object.members.as_deref().unwrap_or(&[]);
    let Some(index) = unique_index(members, leaf)? else { return Ok(None) };
    let old_value = old_value(text, &members[index].node)?;
    remove_member(text, object, index);
    Ok(Some(KeyChange { key: path.to_owned(), moved_to: None, old_value }))
}

/// Moves the value at the dotted `from` path to the dotted `to` path, creating any missing section on the way. The value's
/// text moves as it is, except for the fields [`TRIMMED_RENAMES`] keeps. Returns the change, or `None` when `from` is
/// absent. Refuses when `to` is already set.
fn move_key(text: &mut String, from: &str, to: &str) -> RkResult<Option<KeyChange>> {
    let from_segments = split_path(from)?;
    let to_segments = split_path(to)?;
    let (Some((from_leaf, from_parents)), Some((to_leaf, to_parents))) = (from_segments.split_last(), to_segments.split_last()) else { return Ok(None) };
    let root = parse_root(text)?;
    let Some(source) = object_at(&root, from_parents)? else { return Ok(None) };
    let source_members = source.members.as_deref().unwrap_or(&[]);
    let Some(index) = unique_index(source_members, from_leaf)? else { return Ok(None) };
    if let Some(target) = object_at(&root, to_parents)? {
        if unique_index(target.members.as_deref().unwrap_or(&[]), to_leaf)?.is_some() {
            return Err(RkError::new(format!("the config already sets {to}; remove one of {from} and {to} by hand and rerun")));
        }
    }
    let node = &source_members[index].node;
    let old_value = old_value(text, node)?;
    let value_text = match (TRIMMED_RENAMES.iter().find(|(name, _)| *name == from), &old_value) {
        (Some((_, keep)), Value::Object(map)) => {
            let kept: serde_json::Map<String, Value> = map.iter().filter(|(field, _)| keep.contains(&field.as_str())).map(|(field, value)| (field.clone(), value.clone())).collect();
            serde_json::to_string(&Value::Object(kept)).map_err(|error| RkError::new(error.to_string()))?
        }
        _ => text[node.start..node.end].to_owned(),
    };
    remove_member(text, source, index);

    // The text moved: parse it again before the target is located.
    let root = parse_root(text)?;
    let (mut ancestor, mut found) = (&root, 0);
    while found < to_parents.len() {
        let members = ancestor.members.as_deref().unwrap_or(&[]);
        let Some(index) = unique_index(members, to_parents[found])? else { break };
        let child = &members[index].node;
        if child.members.is_none() {
            return Err(RkError::new(format!("config section {} is not an object", to_parents[..=found].join("."))));
        }
        ancestor = child;
        found += 1;
    }
    if found == to_parents.len() {
        append_member(text, ancestor, to_leaf, &value_text)?;
    } else {
        // The first missing section takes the whole rest of the path, nested, holding the value.
        let remaining = &to_parents[found..];
        let mut wrapped = format!("{{{}: {value_text}}}", key_json(to_leaf));
        for segment in remaining[1..].iter().rev() {
            wrapped = format!("{{{}: {wrapped}}}", key_json(segment));
        }
        append_member(text, ancestor, remaining[0], &wrapped)?;
    }
    Ok(Some(KeyChange { key: from.to_owned(), moved_to: Some(to.to_owned()), old_value }))
}
