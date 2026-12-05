//! The three install helpers that used to be Node scripts under `tools/install` (`post-cutover.mjs`, `gate-output.mjs`, `trusted-gate.mjs`), now
//! `rustright-install post-cutover`, `gate-output` and `trusted-gate`, so an install needs no Node on `PATH`.
//!
//! Each takes the arguments its script took and gives the same stdout, stderr and exit status. This module holds what they share: the exit record the
//! binary prints, the dispatch from the first argument, and the few JavaScript behaviours the output depends on (`String(undefined)`, `path.resolve`).

use crate::{gate_output, post_cutover, trusted_gate};
use serde_json::Value;
use std::path::{Component, Path, PathBuf};

/// What a helper subcommand ends with: the exit status and the two streams, written by the binary exactly as given.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct Exit {
    pub code: u8,
    pub stdout: String,
    pub stderr: String,
}

impl Exit {
    /// Status 0 with `stdout`.
    pub fn ok(stdout: String) -> Self {
        Self { code: 0, stdout, stderr: String::new() }
    }

    /// `stdout` with a chosen status (the helpers use 2, 3, 4 and 5 as answers, not as failures).
    pub fn with_code(code: u8, stdout: String) -> Self {
        Self { code, stdout, stderr: String::new() }
    }

    /// Status 1 with one line on stderr, `<who>: <message>`.
    pub fn failed(who: &str, message: &str, stdout: String) -> Self {
        Self { code: 1, stdout, stderr: format!("{who}: {message}\n") }
    }
}

/// The helper subcommand `argv` names, run; `None` when `argv[0]` is not one of them.
pub fn dispatch(argv: &[String]) -> Option<Exit> {
    let (command, rest) = argv.split_first()?;
    match command.as_str() {
        "post-cutover" => Some(post_cutover::run(rest)),
        "gate-output" => Some(gate_output::run(rest)),
        "trusted-gate" => Some(trusted_gate::run(rest)),
        "installed-broker" => Some(crate::installed_broker::run(rest)),
        _ => None,
    }
}

/// Appends `text` and a newline (`console.log`).
pub fn line(out: &mut String, text: impl AsRef<str>) {
    out.push_str(text.as_ref());
    out.push('\n');
}

/// A JSON value as a JavaScript template literal prints it: `undefined` for a missing one, `null`, the bare text of a string, JSON for the rest.
pub fn js_text(value: Option<&Value>) -> String {
    match value {
        None => "undefined".to_owned(),
        Some(Value::Null) => "null".to_owned(),
        Some(Value::String(text)) => text.clone(),
        Some(other) => other.to_string(),
    }
}

/// `JSON.stringify(value)` as it prints in a template literal: `undefined` for a missing value.
pub fn js_json(value: Option<&Value>) -> String {
    value.map_or_else(|| "undefined".to_owned(), Value::to_string)
}

/// The first `count` characters (`text.slice(0, count)`).
pub fn head(text: &str, count: usize) -> String {
    text.chars().take(count).collect()
}

/// The element after the first `name` in `argv`, as the scripts' `arg(argv, name)` read it: the next element even when it is another flag, `None` when `name` is
/// absent or last.
pub fn arg_after<'a>(argv: &'a [String], name: &str) -> Option<&'a str> {
    let index = argv.iter().position(|arg| arg == name)?;
    argv.get(index + 1).map(String::as_str)
}

/// `path.resolve(base, path)`: `path` against `base` (when it is not absolute), with `.` and `..` folded out, no filesystem access.
pub fn resolve_in(base: &Path, path: &str) -> PathBuf {
    normalize(&base.join(path))
}

/// `path.resolve(path)` against the current directory.
pub fn resolve(path: &str) -> PathBuf {
    let base = std::env::current_dir().unwrap_or_default();
    resolve_in(&base, path)
}

/// The path with `.` components dropped and each `..` folded into the component before it.
pub fn normalize(path: &Path) -> PathBuf {
    let mut out = PathBuf::new();
    for component in path.components() {
        match component {
            Component::CurDir => {}
            Component::ParentDir => {
                out.pop();
            }
            other => out.push(other.as_os_str()),
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn args(list: &[&str]) -> Vec<String> {
        list.iter().map(|arg| (*arg).to_owned()).collect()
    }

    #[test]
    fn only_the_three_helper_names_are_dispatched() {
        assert!(dispatch(&args(&["approve"])).is_none());
        assert!(dispatch(&[]).is_none());
        let usage = dispatch(&args(&["post-cutover"])).expect("post-cutover is a helper");
        assert_eq!(usage.code, 2, "no sub-command is the usage answer, not a failure");
    }

    #[test]
    fn values_print_as_a_template_literal_prints_them() {
        let record = json!({"text": "abc", "number": 7, "nothing": null});
        assert_eq!(js_text(record.get("text")), "abc");
        assert_eq!(js_text(record.get("number")), "7");
        assert_eq!(js_text(record.get("nothing")), "null");
        assert_eq!(js_text(record.get("missing")), "undefined");
        assert_eq!(js_json(record.get("text")), "\"abc\"");
        assert_eq!(js_json(record.get("missing")), "undefined");
        assert_eq!(head("0123456789abcdef", 12), "0123456789ab");
        assert_eq!(head("short", 12), "short");
    }

    #[test]
    fn a_flag_reads_the_element_after_it_even_when_that_is_another_flag() {
        let argv = args(&["before", "--client", "--allow-owners"]);
        assert_eq!(arg_after(&argv, "--client"), Some("--allow-owners"));
        assert_eq!(arg_after(&argv, "--allow-owners"), None);
        assert_eq!(arg_after(&argv, "--managed-root"), None);
    }

    #[test]
    fn resolving_folds_dots_and_leaves_an_absolute_path_alone() {
        let base = std::env::temp_dir();
        assert_eq!(resolve_in(&base, "a/./b/../c"), normalize(&base.join("a").join("c")));
        let absolute = base.join("elsewhere");
        assert_eq!(resolve_in(&base.join("x"), absolute.to_str().expect("utf-8 temp dir")), absolute);
    }
}
