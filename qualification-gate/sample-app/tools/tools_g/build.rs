//! Watches the repository's HEAD, as a build script that stamps a version
//! from git does. It reads nothing from it: the crate is the same for every
//! commit, but Cargo runs the script again, and rebuilds the crate and those
//! that use it, whenever HEAD changes.
//!
//! It names the path `.git/HEAD` literally, beside the first `.git` it finds,
//! and does not follow a `gitdir:` link: many build scripts assume a folder.
//! Where `.git` is a file that path does not exist, and Cargo runs the script
//! again on every build, not once per commit.
use std::{env, path::PathBuf};

fn main() {
    let mut dir = PathBuf::from(env::var("CARGO_MANIFEST_DIR").expect("manifest dir"));
    loop {
        if dir.join(".git").exists() {
            println!("cargo:rerun-if-changed={}", dir.join(".git/HEAD").display());
            return;
        }
        if !dir.pop() {
            return;
        }
    }
}
