//! `rustright-agent-launch [--env-map <json|@file>] -- <program> [args...]`
//!
//! Harness-level C: block (#93): starts the program with a Low-integrity restricted token so the kernel
//! refuses its writes (and its children's) to Medium objects such as the user profile, after applying the
//! agent-env map. Before handing over it proves the block with a Low child that must be denied.
//! Windows-only logic; other platforms get a stub that says so.

// The Windows launcher uses the env and command-line helpers; other platforms only parse.
#[cfg_attr(not(windows), allow(dead_code))]
mod args;
#[cfg(windows)]
mod win;

fn main() {
    let argv: Vec<String> = std::env::args_os().skip(1).map(|a| a.to_string_lossy().into_owned()).collect();
    let read_file = |path: &str| std::fs::read_to_string(path).map_err(|e| format!("cannot read {path}: {e}"));
    let command = match args::parse(&argv, &read_file) {
        Ok(command) => command,
        Err(message) => {
            eprintln!("rustright-agent-launch: {message}");
            std::process::exit(64);
        }
    };
    std::process::exit(dispatch(command));
}

#[cfg(not(windows))]
fn dispatch(command: args::Command) -> i32 {
    match command {
        args::Command::Version => {
            println!("rustright-agent-launch {}", env!("CARGO_PKG_VERSION"));
            0
        }
        _ => {
            eprintln!("rustright-agent-launch: Low-integrity launch is Windows-only; nothing was started.");
            78
        }
    }
}

#[cfg(windows)]
fn dispatch(command: args::Command) -> i32 {
    match command {
        args::Command::Version => {
            println!("rustright-agent-launch {}", env!("CARGO_PKG_VERSION"));
            0
        }
        args::Command::InternalProbe { path } => win::probe_child(&path),
        args::Command::Launch { env_map, no_window, program, args: program_args } => match launch(env_map, no_window, &program, &program_args) {
            Ok(code) => code as i32,
            Err(message) => {
                eprintln!("rustright-agent-launch: {message}");
                70
            }
        },
    }
}

#[cfg(windows)]
fn launch(env_map: std::collections::BTreeMap<String, Option<String>>, no_window: bool, program: &str, program_args: &[String]) -> Result<u32, String> {
    let base: Vec<(String, String)> = std::env::vars_os().map(|(k, v)| (k.to_string_lossy().into_owned(), v.to_string_lossy().into_owned())).collect();
    let token = win::low_integrity_token()?;
    let merged = args::merge_env(base.clone(), &env_map);
    let block = args::env_block(&merged);

    prove_block(&token, &base, &merged, &block)?;

    win::run_no_window(&token, &args::command_line(program, program_args), &block, no_window)
}

/// Proves the block before handing over: a Low child (this same exe, `--internal-probe`) must be DENIED when it
/// tries to create a file in the user profile, the caller's original TEMP and %ProgramData%. Any other outcome,
/// including "could not run the probe", refuses the launch. A leftover probe file is removed.
#[cfg(windows)]
fn prove_block(token: &win::Owned, base: &[(String, String)], merged: &[(String, String)], block: &[u16]) -> Result<(), String> {
    use std::collections::BTreeSet;
    use std::path::PathBuf;
    let lookup = |set: &[(String, String)], name: &str| set.iter().find(|(k, _)| k.eq_ignore_ascii_case(name)).map(|(_, v)| v.clone());
    let profile = lookup(base, "USERPROFILE").ok_or("USERPROFILE is not set; cannot prove the C: block")?;
    let mut dirs: Vec<String> = vec![profile];
    dirs.extend(lookup(base, "TEMP"));
    dirs.extend(lookup(base, "ProgramData"));
    let new_temp = lookup(merged, "TEMP");
    // Only system-drive targets are probed: a TEMP already redirected to a Low-labelled D: root must stay writable.
    let system_drive = lookup(base, "SystemDrive").unwrap_or_else(|| "C:".to_owned()).to_ascii_lowercase();
    let mut seen = BTreeSet::new();
    dirs.retain(|d| d.to_ascii_lowercase().starts_with(&system_drive) && std::path::Path::new(d).is_dir() && seen.insert(d.to_ascii_lowercase()));

    let exe = std::env::current_exe().map_err(|e| format!("cannot find own executable for the self-probe: {e}"))?;
    for dir in &dirs {
        let file: PathBuf = std::path::Path::new(dir).join(format!("rr-lowil-probe-{}.tmp", std::process::id()));
        let line = args::command_line(&exe.to_string_lossy(), &["--internal-probe".to_owned(), file.to_string_lossy().into_owned()]);
        let code = win::run(token, &line, block)?;
        let existed = file.exists();
        if existed {
            let _ = std::fs::remove_file(&file);
        }
        if code == win::PROBE_CREATED || existed {
            return Err(format!(
                "refusing to launch: a Low-integrity child could write to {dir}. The block is not in effect (is the token label applied? is {dir} on a volume that ignores integrity labels?)"
            ));
        }
        if code != win::PROBE_DENIED {
            return Err(format!("refusing to launch: the self-probe for {dir} ended with code {code}, so the block could not be proven"));
        }
    }
    // Positive check, warning only: the agent's own temp must stay writable or it will fail later in confusing ways.
    if let Some(temp) = new_temp {
        if std::path::Path::new(&temp).is_dir() {
            let file = std::path::Path::new(&temp).join(format!("rr-lowil-probe-{}.tmp", std::process::id()));
            let line = args::command_line(&exe.to_string_lossy(), &["--internal-probe".to_owned(), file.to_string_lossy().into_owned()]);
            let code = win::run(token, &line, block)?;
            let _ = std::fs::remove_file(&file);
            if code != win::PROBE_CREATED {
                eprintln!("rustright-agent-launch: warning: a Low child cannot write to its TEMP {temp} (code {code}); label it Low with apply-harness-block.ps1");
            }
        }
    }
    Ok(())
}
