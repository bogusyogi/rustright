//! Writes a small source file from `greeting.txt`, so the sample has a build script with an
//! input of its own.

use std::{env, fs, path::Path};

fn main() {
    println!("cargo:rerun-if-changed=build.rs");
    println!("cargo:rerun-if-changed=greeting.txt");
    let greeting = fs::read_to_string("greeting.txt").expect("greeting.txt is beside build.rs");
    let out = Path::new(&env::var("OUT_DIR").expect("cargo sets OUT_DIR")).join("generated.rs");
    let source = format!(
        "/// The text of `greeting.txt` when this crate was built.\npub const GREETING: &str = {:?};\n",
        greeting.trim()
    );
    fs::write(out, source).expect("the output folder is writable");
}
