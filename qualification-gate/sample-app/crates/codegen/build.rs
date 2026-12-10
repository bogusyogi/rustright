//! Turns each file in data/ into a constant. Watches the whole folder.
use std::{env, fs, path::Path};

fn main() {
    println!("cargo:rerun-if-changed=data");
    let mut paths: Vec<_> = fs::read_dir("data")
        .expect("data folder")
        .map(|entry| entry.expect("entry").path())
        .collect();
    paths.sort();
    let mut out = String::new();
    for path in paths {
        let stem = path
            .file_stem()
            .expect("name")
            .to_string_lossy()
            .to_uppercase();
        let text = fs::read_to_string(&path).expect("text");
        out.push_str(&format!(
            "/// From data/.\npub const {stem}: &str = {:?};\n",
            text.trim()
        ));
    }
    let dest = Path::new(&env::var("OUT_DIR").expect("OUT_DIR")).join("data.rs");
    fs::write(dest, out).expect("write");
}
