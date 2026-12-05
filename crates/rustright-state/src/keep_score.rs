//! Keep-score ranking of the primary checkouts' warm targets, for the cache budget. Pure: it reads no disk, no
//! clock and no forecast table; the caller supplies the pinned roots and each checkout's rebuild-saved time.
//!
//! score = recency x frequency x (minutes a warm target saves over a cold rebuild) / GiB held
//!
//! The lowest score is evicted first. Pinned checkouts and the highest-scoring prefix that fits the protection
//! budget are kept from the budget pass (never from the free-space floor). Targets under `min_scored_bytes` are
//! not scored: they stay evictable, after every scored one.

use crate::gc::{IdleCandidate, DAY_MS};
use serde_json::{json, Value};
use std::cmp::Ordering;
use std::collections::{BTreeMap, HashMap, HashSet};
use std::path::PathBuf;

pub const GIB: u64 = 1 << 30;
/// Cold-minus-warm time assumed for a checkout the forecast table has no cold and warm pair for.
pub const FALLBACK_REBUILD_SAVED_MS: u64 = 600_000;
/// Targets smaller than this are not scored.
pub const MIN_SCORED_BYTES: u64 = 5 * GIB;
/// Share of the effective cap the protected targets may hold.
pub const PROTECT_PERCENT: u64 = 60;

const HOUR_MS: f64 = 3_600_000.0;
/// Builds in the window at which frequency saturates (the size of the build ring).
const FREQUENCY_SATURATES_AT: f64 = 5.0;
/// Hours of idleness that halve the recency factor.
const RECENCY_HALF_LIFE_HOURS: f64 = 24.0;

/// Caller-supplied inputs of the ranking.
#[derive(Debug, Clone)]
pub struct KeepScore {
    /// Canonical checkout roots that stay warm for the cache budget (`buildRules.warmRepositories`).
    pub pinned_roots: Vec<PathBuf>,
    /// Cold-minus-warm rebuild time per checkout root text (no trailing separator), from the forecast table.
    pub rebuild_saved_ms: BTreeMap<String, u64>,
    pub fallback_saved_ms: u64,
    pub min_scored_bytes: u64,
    pub protect_percent: u64,
}

impl Default for KeepScore {
    fn default() -> Self {
        Self { pinned_roots: Vec::new(), rebuild_saved_ms: BTreeMap::new(), fallback_saved_ms: FALLBACK_REBUILD_SAVED_MS, min_scored_bytes: MIN_SCORED_BYTES, protect_percent: PROTECT_PERCENT }
    }
}

/// How the budget pass treats one ranked target.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Keep {
    /// A warm repository: kept from the budget and from the stale pass.
    Pinned,
    /// Among the highest scores that fit the protection budget: kept from the budget.
    TopK,
    Evictable,
    /// Under the scoring floor: evictable, ordered after every scored target.
    Unscored,
}

impl Keep {
    pub fn as_str(self) -> &'static str {
        match self {
            Keep::Pinned => "pinned",
            Keep::TopK => "top-k",
            Keep::Evictable => "evictable",
            Keep::Unscored => "unscored",
        }
    }
}

/// One primary target with its score and the inputs behind it.
#[derive(Debug, Clone, PartialEq)]
pub struct KeepRank {
    pub workspace_key: String,
    pub canonical_root: String,
    pub size_bytes: u64,
    pub idle_hours: f64,
    pub builds_7d: u32,
    pub builds_24h: u32,
    pub recency: f64,
    pub frequency: f64,
    pub rebuild_saved_ms: u64,
    /// `forecast` when the table supplied the time, `fallback` otherwise.
    pub rebuild_saved_source: &'static str,
    /// `None` for a pinned or unscored target.
    pub score: Option<f64>,
    pub keep: Keep,
    /// What the pass did with it: `evicted`, `planned`, `declined`, `grace`, `pinned`, `top-k` or `kept`.
    pub outcome: &'static str,
}

impl KeepRank {
    pub fn to_json(&self) -> Value {
        json!({
            "workspaceKey": self.workspace_key,
            "canonicalRoot": self.canonical_root,
            "sizeBytes": self.size_bytes,
            "score": self.score,
            "keep": self.keep.as_str(),
            "outcome": self.outcome,
            "idleHours": self.idle_hours,
            "builds7d": self.builds_7d,
            "builds24h": self.builds_24h,
            "recency": self.recency,
            "frequency": self.frequency,
            "rebuildSavedMs": self.rebuild_saved_ms,
            "rebuildSavedSource": self.rebuild_saved_source,
        })
    }
}

/// A candidate with the instant it was last used.
pub(crate) struct RankInput<'a> {
    pub candidate: &'a IdleCandidate,
    pub lru_ms: u64,
}

struct Entry {
    rank: KeepRank,
    lru_ms: u64,
}

/// The ranking of one pass: eviction order, and which targets the budget pass must keep.
pub(crate) struct Ranking {
    entries: HashMap<String, Entry>,
    /// Workspace keys in eviction order.
    order: Vec<String>,
    pub protect_budget_bytes: u64,
    /// Bytes of the pinned and top-K targets.
    pub protected_bytes: u64,
}

/// Eviction class: scored targets first, then unscored ones, pinned ones last.
fn class(rank: &KeepRank) -> u8 {
    match rank.keep {
        Keep::Pinned => 2,
        Keep::Unscored => 1,
        Keep::TopK | Keep::Evictable => 0,
    }
}

fn compare(a: &Entry, b: &Entry) -> Ordering {
    class(&a.rank)
        .cmp(&class(&b.rank))
        .then_with(|| match (a.rank.score, b.rank.score) {
            (Some(x), Some(y)) => x.total_cmp(&y),
            _ => Ordering::Equal,
        })
        .then_with(|| a.lru_ms.cmp(&b.lru_ms))
        .then_with(|| a.rank.workspace_key.cmp(&b.rank.workspace_key))
}

/// A checkout root as the forecast table spells it: without the slot suffix or a trailing separator.
fn forecast_key(canonical_root: &str) -> String {
    let (root, _) = crate::split_slot(std::path::Path::new(canonical_root));
    root.to_string_lossy().trim_end_matches(['/', '\\']).to_string()
}

/// Rank `units` (the primary checkouts' targets) at `now_ms`. `protect_budget_bytes` bounds the bytes the pinned
/// and top-K targets may hold together; pinned targets stay protected even when they alone exceed it.
pub(crate) fn rank(units: &[RankInput<'_>], now_ms: u64, policy: &KeepScore, protect_budget_bytes: u64) -> Ranking {
    let mut entries: HashMap<String, Entry> = HashMap::new();
    for unit in units {
        let candidate = unit.candidate;
        let idle_ms = now_ms.saturating_sub(unit.lru_ms);
        let idle_hours = idle_ms as f64 / HOUR_MS;
        let recency = 0.5f64.powf(idle_hours / RECENCY_HALF_LIFE_HOURS);
        // A workspace with no recorded builds (it predates the ring) counts as one build at its last use.
        let mut stamps: Vec<u64> = candidate.recent_builds.iter().filter_map(|at| crate::time::ms_from_iso(at)).collect();
        if candidate.recent_builds.is_empty() {
            stamps.push(unit.lru_ms);
        }
        let builds_7d = stamps.iter().filter(|at| now_ms.saturating_sub(**at) <= 7 * DAY_MS).count() as u32;
        let builds_24h = stamps.iter().filter(|at| now_ms.saturating_sub(**at) <= DAY_MS).count() as u32;
        // A build in the last 24 hours counts twice.
        let frequency = ((builds_7d + builds_24h) as f64 / FREQUENCY_SATURATES_AT).min(1.0);
        let (saved, source) = match policy.rebuild_saved_ms.get(&forecast_key(&candidate.canonical_root)) {
            Some(ms) => (*ms, "forecast"),
            None => (policy.fallback_saved_ms, "fallback"),
        };
        let pinned = {
            let (root, _) = crate::split_slot(std::path::Path::new(&candidate.canonical_root));
            policy.pinned_roots.contains(&root)
        };
        let scored = !pinned && candidate.size_bytes >= policy.min_scored_bytes.max(1);
        let score = scored.then(|| recency * frequency * (saved as f64 / 60_000.0) / (candidate.size_bytes as f64 / GIB as f64));
        let keep = if pinned {
            Keep::Pinned
        } else if scored {
            Keep::Evictable
        } else {
            Keep::Unscored
        };
        let rank = KeepRank {
            workspace_key: candidate.workspace_key.clone(),
            canonical_root: candidate.canonical_root.clone(),
            size_bytes: candidate.size_bytes,
            idle_hours,
            builds_7d,
            builds_24h,
            recency,
            frequency,
            rebuild_saved_ms: saved,
            rebuild_saved_source: source,
            score,
            keep,
            outcome: "kept",
        };
        entries.insert(candidate.workspace_key.clone(), Entry { rank, lru_ms: unit.lru_ms });
    }
    let mut order: Vec<String> = entries.keys().cloned().collect();
    order.sort_by(|a, b| compare(&entries[a], &entries[b]));

    // Top-K: the highest scores first, until one no longer fits beside the pinned bytes.
    let mut protected_bytes: u64 = entries.values().filter(|e| e.rank.keep == Keep::Pinned).map(|e| e.rank.size_bytes).sum();
    for key in order.iter().rev() {
        let entry = entries.get_mut(key).expect("ordered key is ranked");
        if entry.rank.keep != Keep::Evictable {
            continue;
        }
        if !entry.rank.score.is_some_and(|s| s > 0.0) {
            continue;
        }
        if protected_bytes.saturating_add(entry.rank.size_bytes) > protect_budget_bytes {
            break;
        }
        protected_bytes += entry.rank.size_bytes;
        entry.rank.keep = Keep::TopK;
    }
    Ranking { entries, order, protect_budget_bytes, protected_bytes }
}

impl Ranking {
    /// Eviction order of two ranked targets; `Equal` when either is not ranked.
    pub fn order(&self, a: &str, b: &str) -> Ordering {
        match (self.entries.get(a), self.entries.get(b)) {
            (Some(x), Some(y)) => compare(x, y),
            _ => Ordering::Equal,
        }
    }

    /// Kept from the budget pass: pinned or top-K.
    pub fn is_kept(&self, key: &str) -> bool {
        self.entries.get(key).is_some_and(|e| matches!(e.rank.keep, Keep::Pinned | Keep::TopK))
    }

    pub fn is_pinned(&self, key: &str) -> bool {
        self.entries.get(key).is_some_and(|e| e.rank.keep == Keep::Pinned)
    }

    pub fn pinned_count(&self) -> usize {
        self.entries.values().filter(|e| e.rank.keep == Keep::Pinned).count()
    }

    /// Top-K targets not in `gone` (already evicted by an earlier pass).
    pub fn top_k_count(&self, gone: &HashSet<String>) -> usize {
        self.entries.values().filter(|e| e.rank.keep == Keep::TopK && !gone.contains(&e.rank.workspace_key)).count()
    }

    /// Record what the pass did with each target. `evicted` holds applied evictions, or planned ones in a dry run.
    pub fn settle(&mut self, evicted: &HashSet<String>, attempted: &HashSet<String>, grace: &HashSet<String>, dry_run: bool) {
        for entry in self.entries.values_mut() {
            let key = &entry.rank.workspace_key;
            entry.rank.outcome = if evicted.contains(key) {
                if dry_run {
                    "planned"
                } else {
                    "evicted"
                }
            } else if attempted.contains(key) {
                "declined"
            } else if grace.contains(key) {
                "grace"
            } else {
                match entry.rank.keep {
                    Keep::Pinned => "pinned",
                    Keep::TopK => "top-k",
                    Keep::Evictable | Keep::Unscored => "kept",
                }
            };
        }
    }

    /// The ranks in eviction order.
    pub fn into_ranks(mut self) -> Vec<KeepRank> {
        self.order.drain(..).filter_map(|key| self.entries.remove(&key)).map(|e| e.rank).collect()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn candidate(key: &str, size_bytes: u64, recent_builds: Vec<String>) -> IdleCandidate {
        IdleCandidate {
            workspace_key: key.to_owned(),
            canonical_root: format!("/tmp/{key}"),
            generation: 1,
            size_bytes,
            last_used_at: None,
            updated_at: None,
            revalidate_updated_at: None,
            modified_ms: 0,
            reason: String::new(),
            recent_builds,
            goal_bytes: None,
            plan_only: false,
        }
    }

    #[test]
    fn zero_score_targets_are_never_promoted_into_top_k() {
        let now_ms = 1_732_924_800_000u64;
        let old_iso = crate::time::iso_from_ms(now_ms - 20 * DAY_MS);
        let recent_iso = crate::time::iso_from_ms(now_ms - 2 * 3_600_000);
        let stale_zero = candidate("stale-zero", 10 * GIB, vec![old_iso]);
        let warm_active = candidate("warm-active", 10 * GIB, vec![recent_iso]);
        let units = vec![RankInput { candidate: &stale_zero, lru_ms: now_ms - 20 * DAY_MS }, RankInput { candidate: &warm_active, lru_ms: now_ms - 2 * 3_600_000 }];
        let ranking = rank(&units, now_ms, &KeepScore::default(), 100 * GIB);
        assert!(ranking.is_kept("warm-active"));
        assert!(!ranking.is_kept("stale-zero"));
        let ranks = ranking.into_ranks();
        let stale_rank = ranks.iter().find(|r| r.workspace_key == "stale-zero").unwrap();
        assert_eq!(stale_rank.score, Some(0.0));
        assert_eq!(stale_rank.keep, Keep::Evictable);
        let warm_rank = ranks.iter().find(|r| r.workspace_key == "warm-active").unwrap();
        assert!(warm_rank.score.is_some_and(|s| s > 0.0));
        assert_eq!(warm_rank.keep, Keep::TopK);
    }
}
