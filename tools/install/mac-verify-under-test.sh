#!/bin/zsh
# Read-back of RUSTRIGHT_UNDER_TEST on the installed Mac broker. A throwaway crate in a private scratch
# directory has one test and a build script, each writing the value it sees to a file. `rustright cargo test`
# must show 1 in the test and `rustright cargo build` must show unset in the build script.
# The crate is private scratch (not a public repository), so the client admits it.
set -u
# The account's home from the user database, never from the environment (mac-local-stage.sh says why).
HOME=$(python3 -c 'import os,pwd;print(pwd.getpwuid(os.getuid()).pw_dir)') && export HOME || { echo "cannot read the account's home directory from the user database" >&2; exit 2; }
C="$HOME/Library/Application Support/RustRight/build-control"   # the control root; RightKit/build-control on a host that has not run the managed-roots migration
[ -d "$C" ] || C="$HOME/Library/Application Support/RightKit/build-control"
RT="$HOME/Library/Application Support/RustRight"   # the runtime root: final path, apart from the control root
R="$RT/runtime/rustright"
W="/Volumes/D/claude/tmp/rustright-under-test-$$"
mkdir -p "$W/src" && cd "$W" || exit 2
cat > Cargo.toml <<'EOF'
[package]
name = "under-test-probe"
version = "0.0.0"
edition = "2021"
build = "build.rs"
[workspace]
EOF
cat > build.rs <<'EOF'
fn main() {
    let seen = std::env::var("RUSTRIGHT_UNDER_TEST").unwrap_or_else(|_| "unset".into());
    let job = std::env::var("RUSTRIGHT_JOB_ID").map(|_| "set").unwrap_or("unset");
    std::fs::write(std::path::Path::new(&std::env::var("CARGO_MANIFEST_DIR").unwrap()).join("build-saw.txt"), format!("{seen} job={job}")).unwrap();
    println!("cargo:rerun-if-env-changed=RUSTRIGHT_UNDER_TEST");
}
EOF
cat > src/lib.rs <<'EOF'
#[test]
fn records_what_a_test_sees() {
    let seen = std::env::var("RUSTRIGHT_UNDER_TEST").unwrap_or_else(|_| "unset".into());
    // A child of the test, as an engine or sidecar would be.
    let child = std::process::Command::new("/bin/sh").args(["-c", "printf %s \"${RUSTRIGHT_UNDER_TEST:-unset}\""]).output().unwrap();
    std::fs::write(concat!(env!("CARGO_MANIFEST_DIR"), "/test-saw.txt"), format!("{seen} child={}", String::from_utf8_lossy(&child.stdout))).unwrap();
}
EOF
"$R" cargo build > build.log 2>&1; echo "build exit=$?  build script saw: $(cat build-saw.txt 2>/dev/null)"
"$R" cargo test > test.log 2>&1; echo "test exit=$?   test saw: $(cat test-saw.txt 2>/dev/null)   build script during test saw: $(cat build-saw.txt 2>/dev/null)"
tail -3 test.log | cut -c1-160
echo "scratch: $W"
