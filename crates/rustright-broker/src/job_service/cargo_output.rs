//! Bounded Cargo JSON diagnostics & complete test-executable enumeration.
use serde_json::{json, Value};
use std::collections::BTreeMap;
const UNITS_CAP: usize = 2000;
const TEST_EXECUTABLES_CAP: usize = 10_000;
const PARTIAL_CAP: usize = 64 * 1024;
pub(super) fn strip_ansi(value: &str) -> String {
    let mut out = String::with_capacity(value.len());
    let mut chars = value.chars().peekable();
    while let Some(c) = chars.next() {
        if c != '\u{1b}' || chars.peek() != Some(&'[') {
            out.push(c);
            continue;
        }
        chars.next();
        while chars.peek().is_some_and(|c| ('\u{30}'..='\u{3f}').contains(c)) {
            chars.next();
        }
        while chars.peek().is_some_and(|c| (' '..='/').contains(c)) {
            chars.next();
        }
        if chars.peek().is_some_and(|c| ('@'..='~').contains(c)) {
            chars.next();
        }
    }
    out
}

pub(super) fn compile_finished(tail: &str) -> bool {
    strip_ansi(tail).lines().any(|line| line.trim_start().strip_prefix("Finished").is_some_and(|rest| rest.starts_with(' ')))
}

/// Whether Cargo's JSON messages so far (stdout, `--message-format=json`) include `{"reason":"build-finished"}`. `tail`
/// is the recent output: a message is one line, and one split across chunks is read once it is whole.
pub(super) fn build_finished_json(tail: &str) -> bool {
    tail.lines().any(|line| {
        let line = line.trim();
        line.starts_with('{') && line.contains("build-finished") && serde_json::from_str::<Value>(line).is_ok_and(|message| message["reason"] == "build-finished")
    })
}

/// Per package and target counts of Cargo's JSON stream on standard output.
#[derive(Debug, Default)]
pub(crate) struct Attribution {
    buffer: String,
    units: BTreeMap<(String, String, String), UnitCounts>,
    overflow: u64,
    saw_json: bool,
    /// Every test executable the stream named (`compiler-artifact` with `profile.test` and an `executable`): `(package_id, target, kind, path)`.
    test_executables: Vec<(String, String, String, String)>,
    test_executables_overflow: bool,
    discarding_line: bool,
    /// Partial line of the job's standard error (human status lines), kept until its newline arrives.
    stderr_buffer: String,
    stderr_discarding: bool,
    /// Units Cargo's status lines said it compiled, checked or documented, in order, capped at [`UNITS_CAP`].
    rebuilt: Vec<RebuiltUnit>,
    /// Every status line seen, past the cap too.
    rebuilt_total: u64,
    /// `compiler-artifact` messages with `fresh: true` / otherwise (JSON stream only), counted before any cap.
    fresh_artifacts: u64,
    rebuilt_artifacts: u64,
}

/// One status line of Cargo's human output: `   Compiling serde v1.0.0 (path)`.
#[derive(Debug, Clone, PartialEq, Eq)]
struct RebuiltUnit {
    verb: &'static str,
    package: String,
    version: String,
}

#[derive(Debug, Default, Clone)]
struct UnitCounts {
    package_id: String,
    errors: u64,
    warnings: u64,
    other: u64,
    artifact: Option<bool>,
}

impl Attribution {
    pub(crate) fn new() -> Self {
        Self::default()
    }

    pub(crate) fn feed(&mut self, chunk: &str) {
        // Keep memory bounded even when a caller emits a huge chunk without newlines.
        for fragment in chunk.split_inclusive('\n') {
            let newline = fragment.ends_with('\n');
            if self.discarding_line || self.buffer.len().saturating_add(fragment.len()) > PARTIAL_CAP {
                self.buffer.clear();
                self.test_executables_overflow = true;
                self.discarding_line = !newline;
                continue;
            }
            self.buffer.push_str(fragment);
            if newline {
                let line = std::mem::take(&mut self.buffer);
                self.line(line.trim());
            }
        }
    }

    fn line(&mut self, line: &str) {
        if !line.starts_with('{') {
            return;
        }
        let Ok(message) = serde_json::from_str::<Value>(line) else {
            if line.starts_with('{') {
                self.test_executables_overflow = true;
            }
            return;
        };
        let reason = message.get("reason").and_then(Value::as_str).unwrap_or_default();
        // A successful Cargo invocation with no selected test targets may emit only
        // build-finished. That is a complete empty list, not missing JSON evidence.
        if reason == "build-finished" && message.get("success").and_then(Value::as_bool) == Some(true) {
            self.saw_json = true;
            return;
        }
        if reason != "compiler-message" && reason != "compiler-artifact" {
            return;
        }
        self.saw_json = true;
        let package_id = message.get("package_id").and_then(Value::as_str).unwrap_or("unknown").to_owned();
        let target = message.get("target");
        let name = target.and_then(|t| t.get("name")).and_then(Value::as_str).unwrap_or("unknown").to_owned();
        let kind = target.and_then(|t| t.get("kind")).and_then(Value::as_array).map(|kinds| kinds.iter().filter_map(Value::as_str).collect::<Vec<_>>().join(",")).unwrap_or_default();
        if reason == "compiler-artifact" {
            if message.get("fresh").and_then(Value::as_bool) == Some(true) {
                self.fresh_artifacts += 1;
            } else {
                self.rebuilt_artifacts += 1;
            }
            let test = message.pointer("/profile/test").and_then(Value::as_bool) == Some(true);
            if let (true, Some(path)) = (test, message.get("executable").and_then(Value::as_str)) {
                if self.test_executables.len() < TEST_EXECUTABLES_CAP {
                    self.test_executables.push((package_id.clone(), name.clone(), kind.clone(), path.to_owned()));
                } else {
                    self.test_executables_overflow = true;
                }
            }
        }
        let key = (package_name(&package_id), name, kind);
        if !self.units.contains_key(&key) && self.units.len() >= UNITS_CAP {
            self.overflow += 1;
            return;
        }
        let unit = self.units.entry(key).or_insert_with(|| UnitCounts { package_id: package_id.clone(), ..UnitCounts::default() });
        if reason == "compiler-artifact" {
            unit.artifact = Some(message.get("fresh").and_then(Value::as_bool) == Some(true));
            return;
        }
        match message.get("message").and_then(|m| m.get("level")).and_then(Value::as_str) {
            Some("error") | Some("error: internal compiler error") => unit.errors += 1,
            Some("warning") => unit.warnings += 1,
            _ => unit.other += 1,
        }
    }

    /// Feeds text of the job's standard error, in chunks of any size. Cargo's human status lines `Compiling <name> v<version>[ (<path>)]`,
    /// `Checking ...` and `Documenting ...` (leading spaces and ANSI colour allowed) are recorded as rebuilt units; every other line is ignored.
    /// A line split across chunks is read once it is whole.
    pub(crate) fn feed_stderr(&mut self, text: &str) {
        for fragment in text.split_inclusive('\n') {
            let newline = fragment.ends_with('\n');
            if self.stderr_discarding || self.stderr_buffer.len().saturating_add(fragment.len()) > PARTIAL_CAP {
                self.stderr_buffer.clear();
                self.stderr_discarding = !newline;
                continue;
            }
            self.stderr_buffer.push_str(fragment);
            if newline {
                let line = std::mem::take(&mut self.stderr_buffer);
                self.status_line(&line);
            }
        }
    }

    fn status_line(&mut self, raw: &str) {
        let Some(unit) = parse_status_line(raw) else { return };
        self.rebuilt_total += 1;
        if self.rebuilt.len() < UNITS_CAP {
            self.rebuilt.push(unit);
        }
    }

    /// The receipt's `attribution.rebuilt`: what Cargo said it recompiled, from standard error.
    fn rebuilt_summary(&self) -> Value {
        let packages: Vec<Value> = self.rebuilt.iter().map(|unit| json!({ "verb": unit.verb, "package": unit.package, "version": unit.version })).collect();
        json!({ "count": self.rebuilt_total, "packages": packages, "truncated": self.rebuilt_total > self.rebuilt.len() as u64 })
    }

    /// The test executables of a compile-only `cargo test` (#224), as `(package_id, target, kind, path)`, or why there is no list: `no-json` when the
    /// stream carried no compiler messages, `truncated` past [`TEST_EXECUTABLES_CAP`] (a partial list would let the gate run an unlisted binary).
    pub(crate) fn test_executables(&mut self) -> Result<Vec<(String, String, String, String)>, &'static str> {
        let rest = std::mem::take(&mut self.buffer);
        self.line(rest.trim());
        if self.test_executables_overflow || self.discarding_line {
            return Err("truncated");
        }
        if !self.saw_json {
            return Err("no-json");
        }
        Ok(self.test_executables.clone())
    }

    /// The receipt's `attribution`: one row per package and target, in name order.
    pub(crate) fn summary(mut self) -> Value {
        let rest = std::mem::take(&mut self.buffer);
        self.line(rest.trim());
        let stderr_rest = std::mem::take(&mut self.stderr_buffer);
        if !self.stderr_discarding {
            self.status_line(&stderr_rest);
        }
        let rebuilt = self.rebuilt_summary();
        if !self.saw_json {
            return json!({ "available": false, "reason": "no-cargo-json-messages", "rebuilt": rebuilt });
        }
        let units: Vec<Value> = self
            .units
            .into_iter()
            .map(|((package, target, kind), counts)| {
                json!({
                    "package": package,
                    "packageId": counts.package_id,
                    "target": target,
                    "kind": kind,
                    "errors": counts.errors,
                    "warnings": counts.warnings,
                    "otherMessages": counts.other,
                    "fresh": counts.artifact,
                })
            })
            .collect();
        json!({
            "available": true,
            "source": "cargo-json",
            "units": units,
            "truncated": self.overflow,
            "rebuilt": rebuilt,
            "freshCount": self.fresh_artifacts,
            "rebuiltCount": self.rebuilt_artifacts,
        })
    }
}

/// `Compiling|Checking|Documenting <name> v<version>[ (<path>)]` with leading spaces and ANSI colour, else `None`. Only a line that starts with
/// the verb counts: `warning: ... Compiling x v1` and indented diagnostic text do not.
fn parse_status_line(raw: &str) -> Option<RebuiltUnit> {
    let plain = strip_ansi(raw);
    let line = plain.trim();
    let (verb, rest) = ["Compiling", "Checking", "Documenting"].into_iter().find_map(|verb| line.strip_prefix(verb).and_then(|rest| rest.strip_prefix(' ')).map(|rest| (verb, rest)))?;
    let mut words = rest.trim_start().splitn(3, ' ');
    let package = words.next().filter(|name| !name.is_empty() && name.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'_' || b == b'-'))?;
    let version = words
        .next()?
        .strip_prefix('v')
        .filter(|version| version.bytes().next().is_some_and(|b| b.is_ascii_digit()) && version.bytes().all(|b| b.is_ascii_alphanumeric() || matches!(b, b'.' | b'-' | b'+')))?;
    if words.next().is_some_and(|tail| !tail.starts_with('(')) {
        return None;
    }
    Some(RebuiltUnit { verb, package: package.to_owned(), version: version.to_owned() })
}

fn package_name(package_id: &str) -> String {
    match package_id.rsplit_once('#') {
        Some((source, fragment)) => match fragment.split_once('@') {
            Some((name, _)) => name.to_owned(),
            None => source.trim_end_matches('/').rsplit(['/', '\\']).next().unwrap_or(source).to_owned(),
        },
        None => package_id.split(' ').next().unwrap_or(package_id).to_owned(),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    fn artifact(path: &str) -> String {
        format!("{}\n", json!({"reason":"compiler-artifact","package_id":"fixture@1","target":{"name":"fixture","kind":["lib"]},"profile":{"test":true},"executable":path,"fresh":true}))
    }
    #[test]
    fn completed_empty_cargo_stream_is_an_empty_executable_list() {
        let mut output = Attribution::new();
        assert_eq!(output.test_executables(), Err("no-json"));
        output.feed("{\"reason\":\"build-finished\",\"success\":true}\n");
        assert_eq!(output.test_executables(), Ok(Vec::new()));
        let mut truncated = Attribution::new();
        truncated.feed("{broken-json}\n{\"reason\":\"build-finished\",\"success\":true}\n");
        assert_eq!(truncated.test_executables(), Err("truncated"));
    }
    #[test]
    fn chunk_boundaries_keep_every_executable() {
        let stream = artifact("first") + &artifact("second");
        for split in 0..stream.len() {
            let mut output = Attribution::new();
            output.feed(&stream[..split]);
            output.feed(&stream[split..]);
            let paths: Vec<_> = output.test_executables().unwrap().into_iter().map(|row| row.3).collect();
            assert_eq!(paths, ["first", "second"]);
        }
    }
    #[test]
    fn oversize_or_malformed_lines_never_produce_a_partial_executable_list() {
        for bad in ["x".repeat(PARTIAL_CAP + 1), "{broken-json}".into()] {
            let mut output = Attribution::new();
            output.feed(&artifact("first"));
            output.feed(&bad);
            output.feed("\n");
            output.feed(&artifact("last"));
            assert_eq!(output.test_executables(), Err("truncated"));
            assert!(output.buffer.len() <= PARTIAL_CAP);
        }
    }
    fn rebuilt(summary: &Value) -> Vec<(String, String, String)> {
        summary["rebuilt"]["packages"]
            .as_array()
            .unwrap()
            .iter()
            .map(|row| (row["verb"].as_str().unwrap().to_owned(), row["package"].as_str().unwrap().to_owned(), row["version"].as_str().unwrap().to_owned()))
            .collect()
    }
    const STDERR: &str = "   Compiling libc v0.2.150\n\u{1b}[0m\u{1b}[1m\u{1b}[32m   Compiling\u{1b}[0m my-app v0.1.0 (D:\\snap\\app)\n    Checking serde_json v1.0.108\n Documenting regex v1.10.2\nwarning: unused import\n    Finished `release` profile [optimized] target(s) in 3.21s\n";
    fn expected() -> Vec<(String, String, String)> {
        [("Compiling", "libc", "0.2.150"), ("Compiling", "my-app", "0.1.0"), ("Checking", "serde_json", "1.0.108"), ("Documenting", "regex", "1.10.2")]
            .iter()
            .map(|(a, b, c)| (a.to_string(), b.to_string(), c.to_string()))
            .collect()
    }
    #[test]
    fn stderr_status_lines_are_read_at_every_chunk_boundary() {
        for split in 0..=STDERR.len() {
            if !STDERR.is_char_boundary(split) {
                continue;
            }
            let mut output = Attribution::new();
            output.feed_stderr(&STDERR[..split]);
            output.feed_stderr(&STDERR[split..]);
            let summary = output.summary();
            assert_eq!(rebuilt(&summary), expected(), "split at {split}");
            assert_eq!(summary["rebuilt"]["count"], 4);
            assert_eq!(summary["rebuilt"]["truncated"], false);
        }
        let mut bytewise = Attribution::new();
        for ch in STDERR.chars() {
            bytewise.feed_stderr(&ch.to_string());
        }
        assert_eq!(rebuilt(&bytewise.summary()), expected());
    }
    #[test]
    fn stderr_lines_that_only_mention_a_status_word_are_not_rebuilt_units() {
        let mut output = Attribution::new();
        output.feed_stderr("warning: Compiling foo v1.0.0 is slow\n");
        output.feed_stderr("  = note: Compiling foo v1.0.0\n");
        output.feed_stderr("error: could not compile `foo` due to Compiling bar v1.0.0\n");
        output.feed_stderr("Compiling\nCompiling foo\nCompiling foo version\nCompiling foo v1.0.0 trailing\nCompilingfoo v1.0.0\n");
        output.feed_stderr("   Compiling bar v2.0.0-rc.1+build (path)\n");
        let summary = output.summary();
        assert_eq!(rebuilt(&summary), [("Compiling".to_owned(), "bar".to_owned(), "2.0.0-rc.1+build".to_owned())]);
    }
    #[test]
    fn a_final_stderr_line_without_a_newline_counts_and_no_status_lines_report_zero() {
        let mut output = Attribution::new();
        output.feed_stderr("   Compiling last v0.0.1");
        assert_eq!(output.summary()["rebuilt"]["count"], 1);
        let quiet = Attribution::new().summary();
        assert_eq!(quiet["available"], false);
        assert_eq!(quiet["rebuilt"], json!({ "count": 0, "packages": [], "truncated": false }));
    }
    #[test]
    fn rebuilt_list_is_capped_but_the_count_is_not() {
        let mut output = Attribution::new();
        for index in 0..UNITS_CAP + 5 {
            output.feed_stderr(&format!("   Compiling pkg{index} v0.1.0\n"));
        }
        let summary = output.summary();
        assert_eq!(summary["rebuilt"]["count"], (UNITS_CAP + 5) as u64);
        assert_eq!(summary["rebuilt"]["packages"].as_array().unwrap().len(), UNITS_CAP);
        assert_eq!(summary["rebuilt"]["truncated"], true);
    }
    #[test]
    fn an_oversize_stderr_line_is_dropped_without_breaking_later_lines() {
        let mut output = Attribution::new();
        output.feed_stderr(&"x".repeat(PARTIAL_CAP + 1));
        output.feed_stderr("tail of the long line\n");
        output.feed_stderr("   Compiling after v1.2.3\n");
        assert!(output.stderr_buffer.len() <= PARTIAL_CAP);
        assert_eq!(rebuilt(&output.summary()), [("Compiling".to_owned(), "after".to_owned(), "1.2.3".to_owned())]);
    }
    #[test]
    fn summary_adds_fresh_and_rebuilt_counts_from_the_json_stream_and_keeps_existing_fields() {
        let mut output = Attribution::new();
        for (name, fresh) in [("a", true), ("b", false), ("c", true), ("d", false), ("e", false)] {
            let line = json!({"reason":"compiler-artifact","package_id":format!("{name}@1.0.0"),"target":{"name":name,"kind":["lib"]},"fresh":fresh});
            output.feed(&format!("{line}\n"));
        }
        output.feed_stderr("   Compiling b v1.0.0\n   Compiling d v1.0.0\n");
        let summary = output.summary();
        assert_eq!(summary["available"], true);
        assert_eq!(summary["source"], "cargo-json");
        assert_eq!(summary["units"].as_array().unwrap().len(), 5);
        assert_eq!(summary["truncated"], 0);
        assert_eq!(summary["freshCount"], 2);
        assert_eq!(summary["rebuiltCount"], 3);
        assert_eq!(summary["rebuilt"]["count"], 2);
    }
    #[test]
    fn executable_cap_refuses_whole_list_while_diagnostic_cap_does_not_drop_executables() {
        let mut output = Attribution::new();
        for index in 0..=TEST_EXECUTABLES_CAP {
            output.feed(&artifact(&index.to_string()));
        }
        assert_eq!(output.test_executables(), Err("truncated"));
        let mut output = Attribution::new();
        for index in 0..=UNITS_CAP {
            let line = json!({"reason":"compiler-artifact","package_id":format!("package-{index}@1"),"target":{"name":format!("target-{index}"),"kind":["test"]},"profile":{"test":true},"executable":index.to_string()});
            output.feed(&format!("{line}\n"));
        }
        assert_eq!(output.test_executables().unwrap().len(), UNITS_CAP + 1);
    }
}
