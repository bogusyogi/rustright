//! Small, dependency-free matchers for the regular expressions used on
//! `.git/config` lines and Cargo-style text. Each function documents the
//! regular expression it replaces.

use crate::paths::join;

pub(crate) fn is_ws(c: char) -> bool {
    c.is_whitespace()
}

pub(crate) fn strip_prefix_ci<'a>(text: &'a str, prefix: &str) -> Option<&'a str> {
    let head = text.get(..prefix.len())?;
    if head.eq_ignore_ascii_case(prefix) {
        Some(&text[prefix.len()..])
    } else {
        None
    }
}

/// `/^\[remote\s+"origin"\]$/i` on an already-trimmed line.
pub(crate) fn is_origin_section(line: &str) -> bool {
    let Some(inner) = line.strip_prefix('[').and_then(|s| s.strip_suffix(']')) else {
        return false;
    };
    let Some(rest) = strip_prefix_ci(inner, "remote") else {
        return false;
    };
    let after_ws = rest.trim_start_matches(is_ws);
    after_ws.len() < rest.len() && after_ws.eq_ignore_ascii_case("\"origin\"")
}

/// `/^url\s*=\s*(?:https:\/\/github\.com\/|git@github\.com:)([^\s]+?)?(?:\.git)?\/?$/i`:
/// returns the owner/repository capture (without `.git` or a trailing `/`).
pub(crate) fn github_url_capture(line: &str) -> Option<&str> {
    let rest = strip_prefix_ci(line, "url")?;
    let rest = rest.trim_start_matches(is_ws).strip_prefix('=')?.trim_start_matches(is_ws);
    let target = strip_prefix_ci(rest, "https://github.com/").or_else(|| strip_prefix_ci(rest, "git@github.com:"))?;
    if target.contains(is_ws) {
        return None;
    }
    let target = target.strip_suffix('/').unwrap_or(target);
    let target = target.strip_suffix(".git").unwrap_or(target);
    if target.is_empty() {
        None
    } else {
        Some(target)
    }
}

/// Resolve `relative` against an absolute `base`.
pub(crate) fn resolve_in(base: &str, relative: &str) -> String {
    if crate::paths::is_absolute(relative) {
        crate::paths::normalize(relative)
    } else {
        join(&[base, relative])
    }
}
