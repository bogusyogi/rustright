//! Resource snapshot normalisation and build-report summary.
//! Snapshots are JSON: a missing field must stay missing, never become zero.

use serde_json::{json, Map, Value};
use std::collections::BTreeSet;

const CPU_FIELDS: [&str; 5] = ["cpuUserMs", "cpuKernelMs", "cpuTotalMs", "totalProcesses", "activeProcesses"];
const PHYSICAL: &str = "physical-footprint";
const COMMITTED: &str = "committed";

fn error(reason: &str) -> Value {
    json!({"status": "ERROR", "reason": reason})
}

fn invalid() -> Value {
    error("resource-snapshot-invalid")
}

fn valid_number(value: Option<&Value>) -> Option<f64> {
    value.and_then(Value::as_f64).filter(|number| number.is_finite() && *number >= 0.0)
}

/// JavaScript-style truthiness for JSON values.
fn truthy(value: &Value) -> bool {
    match value {
        Value::Null => false,
        Value::Bool(flag) => *flag,
        Value::Number(number) => number.as_f64().is_some_and(|n| n != 0.0 && !n.is_nan()),
        Value::String(text) => !text.is_empty(),
        Value::Array(_) | Value::Object(_) => true,
    }
}

fn stringify(value: &Value) -> String {
    value.as_str().map_or_else(|| value.to_string(), str::to_owned)
}

/// Normalises one reader result. `Err` is a reader that failed outright.
/// Missing or non-finite values become typed `ERROR`/`UNAVAILABLE`, never zeros.
pub fn safe_resource_snapshot(reading: Result<Value, String>) -> Value {
    match reading {
        Err(message) => {
            json!({"status": "ERROR", "reason": "resource-reader-threw", "error": message})
        }
        Ok(value) => normalize(&value),
    }
}

fn normalize(value: &Value) -> Value {
    let Some(object) = value.as_object() else {
        return invalid();
    };
    let Some(status) = object.get("status").and_then(Value::as_str) else {
        return invalid();
    };
    match status {
        "OK" => normalize_ok(object),
        "UNAVAILABLE" | "ERROR" => {
            let mut out = Map::new();
            out.insert("status".into(), json!(status));
            if let Some(reason) = object.get("reason").filter(|value| truthy(value)) {
                out.insert("reason".into(), json!(stringify(reason)));
            }
            if let Some(detail) = object.get("error").filter(|value| truthy(value)) {
                out.insert("error".into(), json!(stringify(detail)));
            }
            if let Some(epoch) = object.get("epoch") {
                out.insert("epoch".into(), epoch.clone());
            }
            Value::Object(out)
        }
        _ => invalid(),
    }
}

fn normalize_ok(object: &Map<String, Value>) -> Value {
    if CPU_FIELDS.iter().any(|field| valid_number(object.get(*field)).is_none()) {
        return invalid();
    }
    let memory_kind = match object.get("memoryKind") {
        None => {
            if valid_number(object.get("peakCommittedBytes")).is_some() {
                COMMITTED.to_owned()
            } else {
                PHYSICAL.to_owned()
            }
        }
        Some(kind) => stringify(kind),
    };
    if memory_kind != COMMITTED && memory_kind != PHYSICAL {
        return error("resource-memory-kind-unsupported");
    }
    let memory_field = if memory_kind == COMMITTED { "peakCommittedBytes" } else { "peakMemoryBytes" };
    if valid_number(object.get(memory_field)).is_none() {
        return invalid();
    }
    let mut out = Map::new();
    out.insert("status".into(), json!("OK"));
    for field in CPU_FIELDS {
        out.insert(field.into(), object[field].clone());
    }
    out.insert(memory_field.into(), object[memory_field].clone());
    if memory_kind != COMMITTED {
        out.insert("memoryKind".into(), json!(memory_kind));
    }
    if let Some(semantics) = object.get("memorySemantics").and_then(Value::as_str) {
        out.insert("memorySemantics".into(), json!(semantics));
    }
    if let Some(epoch) = object.get("epoch") {
        out.insert("epoch".into(), epoch.clone());
    }
    Value::Object(out)
}

/// The resource snapshot of a Windows Job Object from its accounting (GB-81): CPU times are the job's `TotalUserTime`/`TotalKernelTime` in 100 ns units
/// (every process that ever ran in it, so the total only grows while the tree works), the counts its `TotalProcesses`/`ActiveProcesses`, and the memory its
/// peak committed bytes (`committed` kind). A negative or impossible reading is `ERROR`, never a zero. Platform-neutral so every host tests the conversion.
#[cfg_attr(not(windows), allow(dead_code))] // installed on Windows only; every host tests the conversion
pub(crate) fn job_accounting_json(total_user_100ns: i64, total_kernel_100ns: i64, active: u32, total: u32, peak_committed_bytes: u64) -> Value {
    let (Ok(user), Ok(kernel)) = (u64::try_from(total_user_100ns), u64::try_from(total_kernel_100ns)) else {
        return error("process-resources-accounting-invalid");
    };
    let (user_ms, kernel_ms) = (user / 10_000, kernel / 10_000);
    json!({
        "status": "OK",
        "cpuUserMs": user_ms,
        "cpuKernelMs": kernel_ms,
        "cpuTotalMs": user_ms.saturating_add(kernel_ms),
        "totalProcesses": total,
        "activeProcesses": active,
        "peakCommittedBytes": peak_committed_bytes,
    })
}

/// Inputs for [`summarize_build_resources`]. Absent cache readings are `Null`.
#[derive(Debug, Clone, Copy)]
pub struct BuildResourceInputs<'a> {
    pub process_tree: &'a Value,
    pub delegated: &'a [Value],
    pub cache_before: Option<&'a Value>,
    pub cache_after: Option<&'a Value>,
    pub cache_attribution: Option<&'a Value>,
    pub cache_expected: bool,
    pub run_ms: Option<f64>,
    pub host: Option<&'a str>,
}

impl<'a> BuildResourceInputs<'a> {
    /// Defaults: no delegated children, cache expected.
    pub fn new(process_tree: &'a Value) -> Self {
        Self { process_tree, delegated: &[], cache_before: None, cache_after: None, cache_attribution: None, cache_expected: true, run_ms: None, host: None }
    }
}

fn field<'v>(snapshot: &'v Value, name: &str) -> Option<&'v Value> {
    snapshot.get(name)
}

fn status_of(snapshot: &Value) -> &str {
    snapshot.get("status").and_then(Value::as_str).unwrap_or("")
}

fn number(snapshot: &Value, name: &str) -> f64 {
    field(snapshot, name).and_then(Value::as_f64).unwrap_or(0.0)
}

fn summarize_cache(before: Option<&Value>, after: Option<&Value>, attribution: Option<&Value>, expected: bool) -> Value {
    let exclusive = attribution.and_then(|value| value.get("exact")).and_then(Value::as_bool) == Some(true);
    let scope = "shared-cache-gateway-window";
    let attribution_name = if exclusive { "exclusive" } else { "shared" };
    if !expected {
        return json!({"status": "NOT_APPLICABLE", "scope": scope, "attribution": attribution_name});
    }
    let absent = Value::Null;
    let before = normalize(before.unwrap_or(&absent));
    let after = normalize(after.unwrap_or(&absent));
    let unavailable = |reason: &str| json!({"status": "UNAVAILABLE", "scope": scope, "attribution": attribution_name, "reason": reason});
    if status_of(&before) != "OK" || status_of(&after) != "OK" {
        return unavailable("shared-cache-resource-unavailable");
    }
    let (Some(epoch_before), Some(epoch_after)) = (field(&before, "epoch"), field(&after, "epoch")) else {
        return unavailable("shared-cache-epoch-changed");
    };
    if epoch_before != epoch_after {
        return unavailable("shared-cache-epoch-changed");
    }
    if number(&after, "cpuTotalMs") < number(&before, "cpuTotalMs") {
        return unavailable("shared-cache-counter-reset");
    }
    let memory_kind = field(&after, "memoryKind").and_then(Value::as_str).unwrap_or(COMMITTED);
    let (memory_out, memory_source) = if memory_kind == PHYSICAL { ("peakMemoryBytesSinceGatewayStart", "peakMemoryBytes") } else { ("peakCommittedBytesSinceGatewayStart", "peakCommittedBytes") };
    let mut out = Map::new();
    out.insert("status".into(), json!("OK"));
    out.insert("scope".into(), json!(scope));
    out.insert("attribution".into(), json!(attribution_name));
    out.insert("cpuTotalMs".into(), json!(number(&after, "cpuTotalMs") - number(&before, "cpuTotalMs")));
    out.insert("memoryKind".into(), json!(memory_kind));
    out.insert(memory_out.into(), field(&after, memory_source).cloned().unwrap_or(Value::Null));
    if let Some(semantics) = field(&after, "memorySemantics") {
        out.insert("memorySemantics".into(), semantics.clone());
    }
    Value::Object(out)
}

/// Builds the `rustright.build-resources.v1` report from already-collected readings.
/// Pure: no clock, no I/O.
pub fn summarize_build_resources(input: &BuildResourceInputs<'_>) -> Value {
    let tree = normalize(input.process_tree);
    let mut process_report = tree.as_object().cloned().unwrap_or_default();
    process_report.entry("memoryKind").or_insert_with(|| json!(COMMITTED));

    let children: Vec<Value> = input.delegated.iter().map(normalize).collect();
    let child_errors = children.iter().filter(|c| status_of(c) == "ERROR").count();
    let all_children_ok = children.iter().all(|c| status_of(c) == "OK");
    let child_kinds: BTreeSet<String> = children.iter().filter(|c| status_of(c) == "OK").map(|c| field(c, "memoryKind").and_then(Value::as_str).unwrap_or(COMMITTED).to_owned()).collect();
    let mixed = all_children_ok && child_kinds.len() > 1;
    let delegated_kind: String = if child_kinds.len() == 1 { child_kinds.iter().next().cloned().unwrap_or_else(|| COMMITTED.to_owned()) } else { COMMITTED.to_owned() };
    let physical_children = delegated_kind == PHYSICAL;
    let memory_field = if physical_children { "peakMemoryBytes" } else { "peakCommittedBytes" };
    let semantics = match children.first() {
        Some(first) if children.iter().all(|c| field(c, "memorySemantics") == field(first, "memorySemantics")) => field(first, "memorySemantics").cloned(),
        _ => None,
    };

    let delegated_report = if mixed {
        json!({"status": "ERROR", "count": children.len(), "reason": "delegated-resource-memory-kind-mixed"})
    } else if all_children_ok {
        let memory_sum: f64 = children.iter().map(|c| number(c, memory_field)).sum();
        let mut out = Map::new();
        out.insert("status".into(), json!("OK"));
        out.insert("count".into(), json!(children.len()));
        out.insert("cpuTotalMs".into(), json!(children.iter().map(|c| number(c, "cpuTotalMs")).sum::<f64>()));
        let sum_field = if physical_children { "sumPeakMemoryBytes" } else { "sumPeakCommittedBytes" };
        out.insert(sum_field.into(), json!(memory_sum));
        out.insert("memoryKind".into(), json!(delegated_kind));
        if let Some(semantics) = semantics.clone() {
            out.insert("memorySemantics".into(), semantics);
        }
        Value::Object(out)
    } else {
        let (status, reason) = if child_errors > 0 { ("ERROR", "delegated-resource-error") } else { ("UNAVAILABLE", "delegated-resource-unavailable") };
        json!({"status": status, "count": children.len(), "reason": reason})
    };

    let cache = summarize_cache(input.cache_before, input.cache_after, input.cache_attribution, input.cache_expected);
    let duration_ms = input.run_ms.filter(|ms| ms.is_finite() && *ms > 0.0);
    let delegated_available = status_of(&delegated_report) == "OK" && !children.is_empty();
    let available = [status_of(&tree) == "OK", delegated_available, status_of(&cache) == "OK"].iter().filter(|flag| **flag).count();
    let components_complete = status_of(&tree) == "OK" && status_of(&delegated_report) == "OK" && (status_of(&cache) == "OK" || status_of(&cache) == "NOT_APPLICABLE");
    let status = if components_complete {
        "OK"
    } else if available == 0 {
        "UNAVAILABLE"
    } else {
        "PARTIAL"
    };
    let cache_ok = status_of(&cache) == "OK";
    let can_combine = status_of(&tree) == "OK"
        && status_of(&delegated_report) == "OK"
        && (status_of(&cache) == "NOT_APPLICABLE" || (cache_ok && field(&cache, "attribution").and_then(Value::as_str) == Some("exclusive")));
    let cpu_total = can_combine.then(|| number(&tree, "cpuTotalMs") + number(&delegated_report, "cpuTotalMs") + if cache_ok { number(&cache, "cpuTotalMs") } else { 0.0 });
    let cpu_scope = can_combine.then_some(if cache_ok { "owned-processes-and-exclusive-cache-window" } else { "owned-processes" });
    let average = cpu_total.zip(duration_ms).map(|(total, ms)| total / ms);

    let mut out = Map::new();
    out.insert("schema".into(), json!("rustright.build-resources.v1"));
    out.insert("status".into(), json!(status));
    out.insert("scope".into(), json!("build"));
    out.insert("processTree".into(), Value::Object(process_report));
    out.insert("delegatedCompilers".into(), delegated_report);
    out.insert("sharedCompilerCache".into(), cache);
    if let Some(total) = cpu_total {
        out.insert("cpuTotalMs".into(), json!(total));
    }
    if let Some(scope) = cpu_scope {
        out.insert("cpuScope".into(), json!(scope));
    }
    if let Some(cores) = average {
        out.insert("averageCpuCores".into(), json!(cores));
    }
    if let Some(host) = input.host {
        out.insert("host".into(), json!(host));
    }
    Value::Object(out)
}
