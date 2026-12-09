//! Watches the repository's HEAD, as a build script that stamps a version
//! from git does. It reads nothing from it: the crate is the same for every
//! commit, but Cargo runs the script again, and rebuilds the crate and those
//! that use it, whenever HEAD changes.
use std::{env, fs, path::PathBuf};

fn main() {
    let mut dir = PathBuf::from(env::var("CARGO_MANIFEST_DIR").expect("manifest dir"));
    loop {
        let git = dir.join(".git");
        if git.is_dir() {
            println!("cargo:rerun-if-changed={}", git.join("HEAD").display());
            return;
        }
        if git.is_file() {
            let text = fs::read_to_string(&git).expect(".git");
            if let Some(found) = text.trim().strip_prefix("gitdir: ") {
                println!(
                    "cargo:rerun-if-changed={}",
                    dir.join(found).join("HEAD").display()
                );
            }
            return;
        }
        if !dir.pop() {
            return;
        }
    }
}
