//! Reads flavour.txt, or SAMPLE_FLAVOUR when it is set.
use std::{env, fs};

fn main() {
    println!("cargo:rerun-if-changed=flavour.txt");
    println!("cargo:rerun-if-env-changed=SAMPLE_FLAVOUR");
    let flavour = env::var("SAMPLE_FLAVOUR")
        .unwrap_or_else(|_| fs::read_to_string("flavour.txt").expect("flavour.txt"));
    println!("cargo:rustc-env=SAMPLE_FLAVOUR_VALUE={}", flavour.trim());
}
