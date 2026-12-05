//! On-disk record shapes. Field names are camelCase exactly as stored; `pins` and
//! `missingRoot` are additive keys. Unknown keys
//! are kept in `extra` so a read-modify-write never drops data written elsewhere.

use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};

pub const SCHEMA_VERSION: u32 = 1;
/// How many build times `State::recent_builds` keeps.
pub const RECENT_BUILDS_KEPT: usize = 5;
pub const STATE_FILE: &str = "state.json";
pub const IDENTITY_FILE: &str = "identity.json";
pub const ADOPTION_FILE: &str = "adoption.json";

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Identity {
    pub schema_version: u32,
    pub key: String,
    pub canonical_root: String,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Active {
    pub id: String,
    pub generation: u32,
    pub started_at: String,
    #[serde(default)]
    pub ownership: Option<Value>,
    #[serde(default)]
    pub command: Option<Value>,
    /// Present only on residents (`residentAt`); absent on active writers.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub resident_at: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Leaf {
    pub leaf: String,
    #[serde(default)]
    pub reason: String,
    /// Absent on some entries; informational only.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub selected_at: Option<String>,
}

/// Unreaped-writer pin (P1) or consumer pin (§13.2.4) on one generation.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Pin {
    pub id: String,
    /// `"unreapedWriter"` or `"consumer"`.
    pub kind: String,
    pub generation: u32,
    /// Process identity of the writer tree (unreapedWriter) or consumer (consumer).
    pub process: Value,
    /// Bytes charged against the cap while the pin holds the generation.
    pub charged_bytes: u64,
    pub pinned_at: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub job_id: Option<String>,
}

/// First observation that a workspace's source root is missing (§13.1.3).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct MissingRoot {
    pub first_observed_at: String,
    pub last_observed_at: String,
    pub observations: u32,
}

/// The inputs a generation's target directory was last successfully built from. A later root whose inputs
/// differ is not warm: its target holds artifacts of another toolchain or another dependency set.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct LastGoodBuild {
    /// The generation the build wrote to. A record for any other generation says nothing about this one.
    pub generation: u32,
    /// Identity of the toolchain that built it (opaque to this crate; the broker defines and compares it).
    pub toolchain: String,
    /// SHA-256 of the workspace's `Cargo.lock` after the build; `None` when the workspace had none.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cargo_lock_sha256: Option<String>,
    pub at: String,
    /// The `rustc` hash the build's fingerprints carry for the compiler that built the target (decimal). Absent
    /// in a record written before it was recorded, and when the build left it unknowable: eviction then judges
    /// no unit by toolchain.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub rustc: Option<String>,
    /// The build profile (`development`, `release`, `release-iterate`). Absent in an older record.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub profile: Option<String>,
    /// The compilation target triple, or `host` for a build that named none. Absent in an older record.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub target: Option<String>,
}

/// Incremental-session trim bookkeeping of one workspace (ADR-0003): when it was last trimmed, and how many
/// passes in a row found it busy. Written only under the workspace's transition lock.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct TrimStatus {
    #[serde(default)]
    pub last_trim_at: Option<String>,
    /// The last pass only planned (`bounds.incrementalTrim` `dry-run`): it does not stand in for an applied pass.
    #[serde(default)]
    pub last_dry_run: bool,
    /// Consecutive passes that could not take the workspace's Write permit.
    #[serde(default)]
    pub skipped_busy_streak: u32,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct State {
    pub schema_version: u32,
    pub current_generation: u32,
    #[serde(default)]
    pub active: Option<Active>,
    #[serde(default)]
    pub residents: Vec<Active>,
    #[serde(default)]
    pub leaves: Option<std::collections::BTreeMap<String, Leaf>>,
    #[serde(default)]
    pub natives: Option<Map<String, Value>>,
    #[serde(default)]
    pub updated_at: Option<String>,
    #[serde(default)]
    pub last_used_at: Option<String>,
    #[serde(default)]
    pub size_dirty: Option<bool>,
    #[serde(default)]
    pub last_measured_generation: Option<u32>,
    #[serde(default)]
    pub last_measured_bytes: Option<u64>,
    #[serde(default)]
    pub last_measured_at: Option<String>,
    /// Legacy, read-only: the generation an earlier broker rotated away from. Nothing writes it now (BROKER-CONTRACT §3:
    /// the build folder never changes); state files it was written into still carry it, and receipts report it.
    #[serde(default)]
    pub rotated_from: Option<u32>,
    /// Legacy, read-only: why that rotation happened. See [`State::rotated_from`].
    #[serde(default)]
    pub rotation_reason: Option<String>,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub pins: Vec<Pin>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub missing_root: Option<MissingRoot>,
    /// What the last successful compile root in the current generation was built with. Absent for a generation
    /// that has not had one yet, which includes a freshly rotated generation.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub last_good_build: Option<LastGoodBuild>,
    /// Incremental-session trim bookkeeping; absent until the trim has looked at the workspace.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub trim: Option<TrimStatus>,
    /// When the last [`RECENT_BUILDS_KEPT`] successful compile roots finished (ISO, oldest first). The keep-score
    /// ranking reads build frequency from it; five stamps give the exact value because frequency saturates at five.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub recent_builds: Vec<String>,
    /// Any other key another version wrote; preserved verbatim.
    #[serde(flatten)]
    pub extra: Map<String, Value>,
}

impl State {
    pub fn fresh(now_iso: String) -> Self {
        Self {
            schema_version: SCHEMA_VERSION,
            current_generation: 1,
            active: None,
            residents: Vec::new(),
            leaves: None,
            natives: None,
            updated_at: Some(now_iso),
            last_used_at: None,
            size_dirty: None,
            last_measured_generation: None,
            last_measured_bytes: None,
            last_measured_at: None,
            rotated_from: None,
            rotation_reason: None,
            pins: Vec::new(),
            missing_root: None,
            last_good_build: None,
            trim: None,
            recent_builds: Vec::new(),
            extra: Map::new(),
        }
    }

    /// True when the generation has a live writer or resident executable.
    pub fn is_in_use(&self, generation: u32) -> bool {
        self.active.as_ref().is_some_and(|a| a.generation == generation) || self.residents.iter().any(|r| r.generation == generation)
    }

    pub fn is_pinned(&self, generation: u32) -> bool {
        self.pins.iter().any(|p| p.generation == generation)
    }
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Adoption {
    pub schema_version: u32,
    /// Absent in older decisions (e.g. `own-target-warm` from before
    /// these fields existed). Such a decision is treated as stale and decided
    /// again; `None` here does the same.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub own_generation: Option<u32>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub own_bytes: Option<u64>,
    pub decided_at: String,
    pub result: String,
    #[serde(default)]
    pub key: Option<String>,
    #[serde(default)]
    pub canonical_root: Option<String>,
    #[serde(default)]
    pub reason: Option<String>,
    #[serde(default)]
    pub candidates: Option<Value>,
}
