//! A job's declared git sources are fetched as declared (GB-114).
//!
//! Every job the broker runs gets three broker-owned values, whatever the invoking user's personal git configuration says:
//! cargo fetches git sources through the `git` executable (`CARGO_NET_GIT_FETCH_WITH_CLI`), and that executable reads no
//! global (`GIT_CONFIG_GLOBAL` at a broker-owned empty file) and no system (`GIT_CONFIG_NOSYSTEM`) configuration. So a
//! personal `url.*.insteadOf`, `core.sshCommand`, proxy, CA or credential helper never changes what a job fetches.
//!
//! Why the CLI and not only the two git variables: libgit2, cargo's default fetch backend, honours `GIT_CONFIG_GLOBAL` and
//! `GIT_CONFIG_NOSYSTEM` only for a repository opened with `GIT_REPOSITORY_OPEN_FROM_ENV`, which cargo does not use; the
//! variables alone would look sealed and still let `~/.gitconfig` rewrite the fetch. The git CLI honours both on every host.
//! The same two git variables seal the broker's own snapshot git (`snapshot_tree.rs`, GB-77): one definition, two callers.

use std::path::Path;

/// Cargo's environment spelling of `net.git-fetch-with-cli`.
pub const FETCH_WITH_CLI: &str = "CARGO_NET_GIT_FETCH_WITH_CLI";
/// git reads this file, and neither `$HOME/.gitconfig` nor `$XDG_CONFIG_HOME/git/config`, as its global configuration.
pub const CONFIG_GLOBAL: &str = "GIT_CONFIG_GLOBAL";
/// git reads no system configuration file.
pub const CONFIG_NOSYSTEM: &str = "GIT_CONFIG_NOSYSTEM";

/// The two git variables that make git read no user or system configuration, `GIT_CONFIG_GLOBAL` naming `empty_file`.
pub fn git_config_pairs(empty_file: &Path) -> [(String, String); 2] {
    [(CONFIG_GLOBAL.to_owned(), git_path_text(empty_file)), (CONFIG_NOSYSTEM.to_owned(), "1".to_owned())]
}

/// The three values every job gets: cargo fetches through git, and git reads no user or system configuration.
pub fn config_pairs(empty_file: &Path) -> [(String, String); 3] {
    let [global, nosystem] = git_config_pairs(empty_file);
    [(FETCH_WITH_CLI.to_owned(), "true".to_owned()), global, nosystem]
}

/// A path as git reads it: forward slashes on Windows.
fn git_path_text(path: &Path) -> String {
    let text = path.to_string_lossy().into_owned();
    if cfg!(windows) {
        text.replace('\\', "/")
    } else {
        text
    }
}
