//! Sccache counter classification and cohort
//! aggregation. Pure functions over JSON values; no I/O.

use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};
use std::collections::BTreeMap;

/// Reuse status of one attributable sccache counter window.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "SCREAMING_SNAKE_CASE")]
pub enum ReuseStatus {
    NotMeasured,
    NoCompilation,
    Bypassed,
    Miss,
    Proven,
    Mixed,
}

/// Classified reuse truth. Serialised with camelCase field names.
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct CacheReuse {
    pub status: ReuseStatus,
    pub hits: Option<u64>,
    pub misses: Option<u64>,
    pub bypassed: Option<u64>,
    pub hit_rate: Option<f64>,
}

/// Sum a counter value. Accepts a bare number, or an object whose `counts`
/// member (or the object itself) holds numeric entries.
pub fn total_counts(value: Option<&Value>) -> u64 {
    let Some(value) = value else { return 0 };
    if let Some(n) = value.as_f64() {
        return if n.is_finite() && n >= 0.0 { n as u64 } else { 0 };
    }
    let Some(object) = value.as_object() else { return 0 };
    let selected: &Map<String, Value> = match object.get("counts").and_then(Value::as_object) {
        Some(counts) => counts,
        None => object,
    };
    selected.values().filter_map(Value::as_f64).filter(|n| n.is_finite()).map(|n| n.max(0.0) as u64).sum()
}

/// Convert one attributable sccache counter window into reuse truth.
/// `None` (no measurement) is always `NotMeasured`, never a hit rate.
pub fn classify_cache_reuse(delta: Option<&Value>) -> CacheReuse {
    let Some(delta) = delta.and_then(Value::as_object) else {
        return CacheReuse { status: ReuseStatus::NotMeasured, hits: None, misses: None, bypassed: None, hit_rate: None };
    };
    let get = |key: &str| delta.get(key);
    let hits = total_counts(get("cache_hits"));
    let misses = total_counts(get("cache_misses"));
    let bypassed = total_counts(get("requests_not_cacheable")) + total_counts(get("requests_unsupported_compiler")) + total_counts(get("non_cacheable_compilations"));
    let cacheable = hits + misses;
    let status = if cacheable == 0 {
        if bypassed == 0 {
            ReuseStatus::NoCompilation
        } else {
            ReuseStatus::Bypassed
        }
    } else if hits == 0 {
        ReuseStatus::Miss
    } else if misses == 0 {
        ReuseStatus::Proven
    } else {
        ReuseStatus::Mixed
    };
    CacheReuse { status, hits: Some(hits), misses: Some(misses), bypassed: Some(bypassed), hit_rate: if cacheable == 0 { None } else { Some(hits as f64 / cacheable as f64) } }
}

/// Exact cohort identity of a Cargo invocation. Field names are camelCase in JSON.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct CargoCohort {
    pub host: CohortHost,
    pub workspace: String,
    pub command: String,
    pub profile: String,
    pub features: Vec<String>,
    pub all_features: bool,
    pub default_features: bool,
    pub target_triple: Option<String>,
    pub toolchain: Option<String>,
    pub compiler_identity: Option<Value>,
    pub cache_epoch: Option<String>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct CohortHost {
    pub name: String,
    pub platform: String,
    pub arch: String,
}

/// Inputs to [`cargo_cohort`]. Host fields are explicit so tests are
/// deterministic.
#[derive(Debug, Clone, Default)]
pub struct CohortInput {
    pub argv: Vec<String>,
    pub command: Option<String>,
    pub workspace: String,
    pub profile: Option<String>,
    pub target_triple: Option<String>,
    pub toolchain: Option<String>,
    pub compiler_identity: Option<Value>,
    pub cache_epoch: Option<String>,
    pub platform: String,
    pub host_arch: String,
    pub host_name: String,
}

/// All values of a long option, supporting `--opt value` and `--opt=value`,
/// plus an optional short alias (`-F value`).
fn option_values(argv: &[String], long: &str, short: Option<&str>) -> Vec<String> {
    let mut values = Vec::new();
    let mut index = 0;
    let prefix = format!("{long}=");
    while index < argv.len() {
        let value = argv[index].as_str();
        if value == long || short.is_some_and(|s| value == s) {
            if let Some(next) = argv.get(index + 1) {
                values.push(next.clone());
                index += 1;
            }
        } else if let Some(rest) = value.strip_prefix(&prefix) {
            values.push(rest.to_string());
        }
        index += 1;
    }
    values
}

/// Build the exact cohort for a Cargo argv. Features are split on spaces and
/// commas and sorted; the profile resolves `--release`, then `--profile`,
/// then the default.
pub fn cargo_cohort(input: &CohortInput) -> CargoCohort {
    let argv = &input.argv;
    let default_profile = input.profile.clone().unwrap_or_else(|| "development".to_string());
    let selected_profile = if argv.iter().any(|a| a == "--release") { "release".to_string() } else { option_values(argv, "--profile", None).pop().unwrap_or(default_profile) };
    let mut features: Vec<String> = option_values(argv, "--features", Some("-F")).iter().flat_map(|v| v.split([' ', ',']).map(str::to_string).collect::<Vec<_>>()).filter(|s| !s.is_empty()).collect();
    features.sort();
    let target = option_values(argv, "--target", None).pop().or_else(|| input.target_triple.clone());
    let command = input.command.clone().unwrap_or_else(|| format!("cargo {}", argv.join(" ")).trim().to_string());
    CargoCohort {
        host: CohortHost { name: input.host_name.clone(), platform: input.platform.clone(), arch: input.host_arch.clone() },
        workspace: input.workspace.clone(),
        command,
        profile: selected_profile,
        features,
        all_features: argv.iter().any(|a| a == "--all-features"),
        default_features: !argv.iter().any(|a| a == "--no-default-features"),
        target_triple: target,
        toolchain: input.toolchain.clone(),
        compiler_identity: input.compiler_identity.clone(),
        cache_epoch: input.cache_epoch.clone(),
    }
}

/// Canonical cohort key (JSON text). Serialisation order follows struct field
/// order, which is stable.
pub fn cache_cohort_key(cohort: &CargoCohort) -> String {
    serde_json::to_string(cohort).expect("cohort serialises")
}

/// One receipt's cache view, as far as cohort aggregation needs it.
#[derive(Debug, Clone)]
pub struct CohortReceipt {
    pub cohort: Option<CargoCohort>,
    pub reuse: Option<CacheReuse>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct CohortSummary {
    pub cohort: CargoCohort,
    pub jobs: u64,
    pub measured_jobs: u64,
    pub not_measured_jobs: u64,
    pub no_compilation_jobs: u64,
    pub bypassed_jobs: u64,
    pub hits: u64,
    pub misses: u64,
    pub bypassed: u64,
    pub hit_rate: Option<f64>,
}

/// Aggregate only exact receipt cohorts. Unmeasured jobs never create a hit
/// rate. Output order is by canonical cohort key.
pub fn summarize_cache_cohorts(receipts: &[CohortReceipt]) -> Vec<CohortSummary> {
    let mut groups: BTreeMap<String, CohortSummary> = BTreeMap::new();
    for receipt in receipts {
        let Some(cohort) = &receipt.cohort else { continue };
        let key = cache_cohort_key(cohort);
        let group = groups.entry(key).or_insert_with(|| CohortSummary {
            cohort: cohort.clone(),
            jobs: 0,
            measured_jobs: 0,
            not_measured_jobs: 0,
            no_compilation_jobs: 0,
            bypassed_jobs: 0,
            hits: 0,
            misses: 0,
            bypassed: 0,
            hit_rate: None,
        });
        group.jobs += 1;
        match &receipt.reuse {
            None => group.not_measured_jobs += 1,
            Some(r) if r.status == ReuseStatus::NotMeasured => group.not_measured_jobs += 1,
            Some(r) if r.status == ReuseStatus::NoCompilation => group.no_compilation_jobs += 1,
            Some(r) => {
                group.measured_jobs += 1;
                if r.status == ReuseStatus::Bypassed {
                    group.bypassed_jobs += 1;
                }
                group.hits += r.hits.unwrap_or(0);
                group.misses += r.misses.unwrap_or(0);
                group.bypassed += r.bypassed.unwrap_or(0);
            }
        }
    }
    groups
        .into_values()
        .map(|mut g| {
            let cacheable = g.hits + g.misses;
            g.hit_rate = if cacheable == 0 { None } else { Some(g.hits as f64 / cacheable as f64) };
            g
        })
        .collect()
}
