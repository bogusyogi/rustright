//! Source provenance: the Git commit a runtime's binaries were built from, and whether that
//! checkout was clean. Read through the injected runner (`git -C <checkout> ...`), never
//! taken on trust from a flag. Staging records it in the manifest; approval binds it to the
//! approval record; cutover refuses unless HEAD matches the approval and the tree is clean.
//! No Node counterpart: Node's `sourceTreeDigest` covered the packages, not a Git checkout.

use crate::approval::validate_commit;
use crate::runner::{run_ok, CommandRunner};
use rustright_core::{RkError, RkResult};
use serde::Deserialize;
use sha2::{Digest, Sha256};
use std::path::Path;

/// What the checkout says about itself.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SourceProvenance {
    /// The full HEAD commit object id.
    pub commit: String,
    /// True when `git status --porcelain` (untracked files included) is empty.
    pub clean: bool,
}

impl SourceProvenance {
    /// Provenance not yet read from a checkout. It is never clean, so every consumer refuses it.
    pub fn unverified(commit: &str) -> Self {
        Self { commit: commit.to_owned(), clean: false }
    }
}

/// Reads HEAD and cleanliness of `checkout`. Both `git` calls go through `runner`.
///
/// The sealed status cannot see the system or global config, so it is told the checkout's `core.autocrlf` explicitly (#213): without it, a
/// Windows checkout written with `autocrlf=true` compares its CRLF files' content against LF blobs whenever their index stat is racy, and a
/// clean checkout reads dirty. Only `true`, `false` and `input` are passed on; any other value is ignored.
pub fn read_provenance(runner: &dyn CommandRunner, checkout: &Path) -> RkResult<SourceProvenance> {
    let dir = checkout.to_string_lossy().into_owned();
    let head = run_ok(runner, "git", &["-C", &dir, "rev-parse", "--verify", "HEAD^{commit}"])?;
    let commit = head.trim().to_owned();
    validate_commit(&commit).map_err(|_| RkError::new(format!("git HEAD of {dir} is not a full commit object id")))?;
    let autocrlf = runner.checkout_autocrlf(&dir).map(|value| value.to_ascii_lowercase()).filter(|value| matches!(value.as_str(), "true" | "false" | "input"));
    let setting = autocrlf.map(|value| format!("core.autocrlf={value}"));
    let mut args = vec!["-C", dir.as_str()];
    if let Some(setting) = setting.as_deref() {
        args.extend(["-c", setting]);
    }
    args.extend(["status", "--porcelain", "--untracked-files=all"]);
    let status = run_ok(runner, "git", &args)?;
    Ok(SourceProvenance { commit, clean: status.trim().is_empty() })
}

/// Refuses unless `provenance` is for exactly `commit` and its checkout was clean.
pub fn require_provenance(provenance: &SourceProvenance, commit: &str) -> RkResult<()> {
    if provenance.commit != commit {
        return Err(RkError::new(format!("source checkout HEAD {} differs from the approved commit {commit}", provenance.commit)));
    }
    if !provenance.clean {
        return Err(RkError::new("source checkout has uncommitted or untracked changes; the runtime cannot be proven to match its commit"));
    }
    Ok(())
}

/// Refuses unless `commit` is an ancestor of the checkout's remote-tracking `origin/main` (GB-73), judged by git itself on the exact commit object, before any
/// effect. The install wrappers check the same thing, but only this entry is enforcement: a direct `rustright-install stage` or `cutover` of a clean, approved
/// commit that never reached origin/main is refused here.
pub fn require_on_origin_main(runner: &dyn CommandRunner, checkout: &Path, commit: &str) -> RkResult<()> {
    validate_commit(commit).map_err(|_| RkError::new("the commit is not a full commit object id"))?;
    let dir = checkout.to_string_lossy().into_owned();
    let resolved = run_ok(runner, "git", &["-C", &dir, "rev-parse", "--verify", "--quiet", &format!("{commit}^{{commit}}")])?;
    if resolved.trim() != commit {
        return Err(RkError::new(format!("commit {commit} does not identify a commit of {dir}")));
    }
    let ancestry = runner.run("git", &["-C", &dir, "merge-base", "--is-ancestor", commit, "refs/remotes/origin/main"])?;
    match ancestry.status {
        0 => Ok(()),
        1 => Err(RkError::new(format!("commit {commit} is not on origin/main of {dir}; only a commit that reached origin/main is installed (fetch it from the owner terminal, then retry)"))),
        status => Err(RkError::new(format!("cannot judge whether {commit} is on origin/main of {dir} (git exited {status}: {}); refusing", ancestry.stderr.trim()))),
    }
}

/// The schema of the build receipt of a candidate built from a gate snapshot (GB-73).
pub const CANDIDATE_RECEIPT_SCHEMA: &str = "rustright.candidate-build-receipt.v1";

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct CandidateReceipt {
    schema: String,
    commit: String,
    tree: String,
    /// `snapshot`: the candidate was built from the gate's managed snapshot of exactly this commit and tree.
    source: String,
    artifacts: CandidateArtifacts,
}

#[derive(Debug, Deserialize)]
#[serde(deny_unknown_fields)]
struct CandidateArtifacts {
    broker: String,
    client: String,
    /// Absent: the build shipped no watchdog.
    #[serde(default)]
    watchdog: Option<String>,
}

/// Verifies a candidate build receipt and, only then, replaces the live-HEAD cleanliness requirement with it (GB-73). The receipt bytes must hash to
/// `expected_sha256` (the immutable binding: the digest comes from the gate's record, not from the file), name the schema, the commit asked for and a
/// build from a snapshot; its tree must be the commit's own tree in the checkout's object database; its artifact digests must equal the ones being
/// installed (`broker_sha256`, `client_sha256`, and `watchdog_sha256` when one is installed, absent on both sides otherwise); and the commit must be on origin/main. Any mismatch, a tampered file or missing ancestry evidence refuses.
/// The result is provenance for exactly that commit, clean because the receipt proves the bytes came from its committed tree, whatever the primary checkout is.
#[allow(clippy::too_many_arguments)]
pub fn verify_candidate_receipt(
    runner: &dyn CommandRunner,
    checkout: &Path,
    receipt: &[u8],
    expected_sha256: &str,
    commit: &str,
    broker_sha256: &str,
    client_sha256: &str,
    watchdog_sha256: Option<&str>,
) -> RkResult<SourceProvenance> {
    let actual = hex::encode(Sha256::digest(receipt));
    if !actual.eq_ignore_ascii_case(expected_sha256.trim()) {
        return Err(RkError::new(format!("candidate build receipt digest {actual} is not the recorded {expected_sha256}")));
    }
    let parsed: CandidateReceipt = serde_json::from_slice(receipt).map_err(|error| RkError::new(format!("candidate build receipt is invalid: {error}")))?;
    if parsed.schema != CANDIDATE_RECEIPT_SCHEMA || parsed.source != "snapshot" {
        return Err(RkError::new(format!("candidate build receipt is not a {CANDIDATE_RECEIPT_SCHEMA} of a snapshot build")));
    }
    if parsed.commit != commit {
        return Err(RkError::new(format!("candidate build receipt is for commit {}, not {commit}", parsed.commit)));
    }
    let dir = checkout.to_string_lossy().into_owned();
    let tree = run_ok(runner, "git", &["-C", &dir, "rev-parse", "--verify", "--quiet", &format!("{commit}^{{tree}}")])?;
    if tree.trim() != parsed.tree {
        return Err(RkError::new(format!("candidate build receipt names tree {}, but commit {commit} has tree {}", parsed.tree, tree.trim())));
    }
    if !parsed.artifacts.broker.eq_ignore_ascii_case(broker_sha256) || !parsed.artifacts.client.eq_ignore_ascii_case(client_sha256) {
        return Err(RkError::new("candidate build receipt does not name the broker and client digests being installed"));
    }
    let watchdog_named = match (parsed.artifacts.watchdog.as_deref(), watchdog_sha256) {
        (None, None) => true,
        (Some(named), Some(given)) => named.eq_ignore_ascii_case(given),
        _ => false,
    };
    if !watchdog_named {
        return Err(RkError::new("candidate build receipt does not name the watchdog digest being installed (or names one that is not being installed)"));
    }
    require_on_origin_main(runner, checkout, commit)?;
    Ok(SourceProvenance { commit: commit.to_owned(), clean: true })
}
