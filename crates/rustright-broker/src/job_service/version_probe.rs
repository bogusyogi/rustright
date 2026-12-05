//! Broker-local `cargo -V` and `rustc -vV` (docs/BROKER-CONTRACT.md §4 "Gate sub-job load").
//!
//! On the Mac on 2026-10-28 15,728 of 29,844 queued jobs were `cargo -V` with no workspace, in bursts of 240 a minute, all
//! sharing the analysis lane with real Clippy and each writing a receipt. The answer is a function of the registered tool, so the
//! broker gives it from the pinned tool digest: the verified `cargo` or `rustc` runs once per (toolchain identity, arguments) and
//! every later probe is answered from memory with no job, no queue wait and no receipt. A tool that is not registered, whose
//! digest cannot be verified, or whose first run fails is not answered here: the request takes the ordinary job path.

use std::collections::HashMap;
use std::sync::{Mutex, PoisonError};

/// Most answers kept (one per toolchain identity and argument form).
const MAX_ANSWERS: usize = 64;

/// The version flags a probe may carry. Anything else, a subcommand or a `+toolchain` included, is a real job.
const VERSION_ARGUMENTS: &[&[&str]] = &[&["-V"], &["--version"], &["-vV"], &["-Vv"], &["--version", "--verbose"], &["-V", "--verbose"], &["-v", "-V"]];

/// Whether `argv` asks `shim` (`cargo` or `rustc`) only for its version.
pub(super) fn is_version_probe(shim: &str, argv: &[String]) -> bool {
    matches!(shim, "cargo" | "rustc") && VERSION_ARGUMENTS.iter().any(|accepted| accepted.len() == argv.len() && accepted.iter().zip(argv).all(|(a, b)| a == b))
}

/// The answers given so far.
#[derive(Default)]
pub(super) struct Answers {
    kept: Mutex<HashMap<String, String>>,
}

/// An answer, and whether it was already known.
#[derive(Debug, PartialEq, Eq)]
pub(super) struct Answer {
    pub stdout: String,
    pub from_memory: bool,
}

impl Answers {
    /// The answer for `shim` and `argv` under `identity` (the broker's toolchain identity: name and the registered cargo and
    /// rustc digests). `learn` runs the verified tool once when the answer is not known; its failure is no answer.
    pub(super) fn answer(&self, identity: &str, shim: &str, argv: &[String], learn: impl FnOnce() -> Result<String, String>) -> Result<Answer, String> {
        if identity.contains("cargo:|") || identity.ends_with("rustc:") {
            return Err("the registered cargo and rustc are not both digested, so there is no pinned identity to answer from".to_owned());
        }
        let key = format!("{identity}\u{1f}{shim}\u{1f}{}", argv.join(" "));
        if let Some(stdout) = self.kept.lock().unwrap_or_else(PoisonError::into_inner).get(&key) {
            return Ok(Answer { stdout: stdout.clone(), from_memory: true });
        }
        let stdout = learn()?;
        let mut kept = self.kept.lock().unwrap_or_else(PoisonError::into_inner);
        if kept.len() >= MAX_ANSWERS {
            kept.clear();
        }
        kept.insert(key, stdout.clone());
        Ok(Answer { stdout, from_memory: false })
    }
}
