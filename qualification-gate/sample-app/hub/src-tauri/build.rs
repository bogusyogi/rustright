//! The hub's build script, as a Tauri app's is: tauri-build reads
//! tauri.conf.json and the frontend in ../dist, which the workspace's setup
//! step built. It also runs a native build tool, cmake, that turns native.txt
//! into code. The gate lets cmake run here because a build step may compile.
use std::{env, process::Command};

fn main() {
    println!("cargo:rerun-if-changed=../dist");
    println!("cargo:rerun-if-changed=native.cmake");
    println!("cargo:rerun-if-changed=native.txt");
    let out = env::var("OUT_DIR").expect("OUT_DIR");
    let status = Command::new("cmake")
        .arg(format!("-DOUT={}", out))
        .args(["-P", "native.cmake"])
        .status()
        .expect("run cmake");
    assert!(status.success(), "cmake: {}", status);
    tauri_build::build();
}
