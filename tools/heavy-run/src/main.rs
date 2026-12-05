//! Runs one arbitrary command as the child of a broker job, so the job's exclusive class, memory
//! guard, measurement and end-of-job stop cover it. Usage (from this directory):
//!   RUSTRIGHT_EXCLUSIVE=mac-heavy-model rustright cargo run --quiet -- <program> [args...]
//! Optional: HEAVY_RUN_CWD=<dir> sets the child's working directory.
use std::process::{exit, Command};

fn main() {
    let mut args = std::env::args_os().skip(1);
    let Some(program) = args.next() else {
        eprintln!("heavy-run: usage: cargo run -- <program> [args...]");
        exit(2);
    };
    let mut command = Command::new(&program);
    command.args(args);
    if let Some(dir) = std::env::var_os("HEAVY_RUN_CWD") {
        command.current_dir(dir);
    }
    match command.status() {
        Ok(status) => exit(status.code().unwrap_or(1)),
        Err(error) => {
            eprintln!("heavy-run: cannot start {}: {error}", program.to_string_lossy());
            exit(127);
        }
    }
}
