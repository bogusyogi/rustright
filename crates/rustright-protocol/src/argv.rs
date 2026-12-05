//! Argv helpers. Ports `parseCargoJobsArgv` and `resolveEffectiveJobs`
//! (build-control-core) and `redactCredentialArgv` (thin-job-service).

use serde::Serialize;

/// Explicit Cargo job count from argv: `-j N`, `-jN`, `--jobs N`, `--jobs=N`.
/// Everything after `--` is ignored and the last occurrence wins. The result
/// is the raw text, which may be empty for `--jobs=`. `None` means no flag.
pub fn parse_cargo_jobs_argv(argv: &[String]) -> Option<String> {
    let mut found = None;
    for (index, item) in argv.iter().enumerate() {
        let item = item.as_str();
        if item == "--" {
            break;
        }
        let raw = if item == "-j" || item == "--jobs" {
            argv.get(index + 1).cloned()
        } else if let Some(value) = item.strip_prefix("--jobs=") {
            Some(value.to_owned())
        } else if is_short_jobs_attached(item) {
            Some(item[2..].to_owned())
        } else {
            None
        };
        if raw.is_some() {
            found = raw;
        }
    }
    found
}

/// `/^-j.+/` without a leading `--`: the value must be at least one character
/// and contain no line terminator (`\n`, `\r`, U+2028, U+2029).
fn is_short_jobs_attached(item: &str) -> bool {
    item.starts_with("-j") && !item.starts_with("--") && item.len() > 2 && !item[2..].chars().any(|c| matches!(c, '\n' | '\r' | '\u{2028}' | '\u{2029}'))
}

/// A job count as reported: a safe positive integer, else the raw text.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(untagged)]
pub enum JobsValue {
    Count(u64),
    Text(String),
}

/// Effective Cargo parallelism evidence (`resolveEffectiveJobs`).
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct EffectiveJobs {
    pub requested: Option<JobsValue>,
    pub broker_configured: Option<JobsValue>,
    pub effective: Option<JobsValue>,
    pub source: &'static str,
}

/// Precedence: CLI `--jobs`/`-j` beats broker-injected `CARGO_BUILD_JOBS`,
/// which beats the request's own `CARGO_BUILD_JOBS`. `requested_cargo_build_jobs`
/// and `broker_cargo_build_jobs` are the raw values of those two environment keys.
pub fn resolve_effective_jobs(argv: &[String], requested_cargo_build_jobs: Option<&str>, broker_cargo_build_jobs: Option<&str>) -> EffectiveJobs {
    let from_argv = as_jobs_value(parse_cargo_jobs_argv(argv).as_deref());
    let from_request_env = as_jobs_value(requested_cargo_build_jobs);
    let broker = as_jobs_value(broker_cargo_build_jobs);
    let requested = from_argv.clone().or_else(|| from_request_env.clone());
    if from_argv.is_some() {
        return EffectiveJobs { requested, broker_configured: broker, effective: from_argv, source: "cli-argv" };
    }
    if broker.is_some() {
        let source = if from_request_env.is_some() { "broker-injected-overrode-request-env" } else { "broker-injected-env" };
        return EffectiveJobs { requested, broker_configured: broker.clone(), effective: broker, source };
    }
    if from_request_env.is_some() {
        return EffectiveJobs { requested, broker_configured: None, effective: from_request_env, source: "request-env" };
    }
    EffectiveJobs { requested: None, broker_configured: None, effective: None, source: "cargo-default" }
}

/// `asValue` from `resolveEffectiveJobs`: absent or empty is `None`; a safe
/// positive integer is a count; anything else is kept as text.
fn as_jobs_value(raw: Option<&str>) -> Option<JobsValue> {
    let text = raw.filter(|text| !text.is_empty())?;
    match js_safe_positive_integer(text) {
        Some(count) => Some(JobsValue::Count(count)),
        None => Some(JobsValue::Text(text.to_owned())),
    }
}

/// The text as a safe positive integer, covering decimal
/// and `0x`/`0o`/`0b` forms.
fn js_safe_positive_integer(text: &str) -> Option<u64> {
    let trimmed = text.trim();
    let number = if trimmed.is_empty() {
        0.0
    } else if let Some(digits) = strip_radix(trimmed, &["0x", "0X"]) {
        u64::from_str_radix(digits, 16).ok()? as f64
    } else if let Some(digits) = strip_radix(trimmed, &["0o", "0O"]) {
        u64::from_str_radix(digits, 8).ok()? as f64
    } else if let Some(digits) = strip_radix(trimmed, &["0b", "0B"]) {
        u64::from_str_radix(digits, 2).ok()? as f64
    } else if trimmed.chars().all(|c| c.is_ascii_digit() || matches!(c, '.' | 'e' | 'E' | '+' | '-')) {
        trimmed.parse::<f64>().ok()?
    } else {
        return None;
    };
    const MAX_SAFE: f64 = 9_007_199_254_740_991.0;
    (number.fract() == 0.0 && (1.0..=MAX_SAFE).contains(&number)).then_some(number as u64)
}

fn strip_radix<'a>(text: &'a str, prefixes: &[&str]) -> Option<&'a str> {
    prefixes.iter().find_map(|prefix| text.strip_prefix(prefix))
}

/// Redact credential material from argv before it reaches a receipt or log
/// (`redactCredentialArgv`). Only `cargo` is screened. Everything after `login`
/// that is not a flag becomes `<redacted>`; `--token=X` becomes `--token=<redacted>`;
/// the value following `--token` becomes `<redacted>`.
pub fn redact_credential_argv(shim: &str, argv: &[String]) -> Vec<String> {
    if shim != "cargo" {
        return argv.to_vec();
    }
    let redacted: Vec<String> = match argv.iter().position(|value| value == "login") {
        None => argv.to_vec(),
        Some(login) => {
            let mut out = argv[..=login].to_vec();
            out.extend(argv[login + 1..].iter().map(|value| if value.starts_with('-') && !value.starts_with("--token") { value.clone() } else { "<redacted>".to_owned() }));
            out
        }
    };
    redacted
        .iter()
        .enumerate()
        .map(|(index, value)| {
            if value.starts_with("--token=") {
                "--token=<redacted>".to_owned()
            } else if index > 0 && redacted[index - 1] == "--token" {
                "<redacted>".to_owned()
            } else {
                value.clone()
            }
        })
        .collect()
}
