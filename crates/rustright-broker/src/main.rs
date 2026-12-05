//! `rustright-broker` binary: `argv[1]` (or
//! `RUSTRIGHT_BUILD_BROKER_CONFIG`) is the broker config path.

use rustright_broker::server::{termination_signal, BrokerOptions};
use std::path::PathBuf;
use std::process::ExitCode;

/// `--probe-data-root <path> --probe-result <file>`: the installer's preflight. Runs the service's
/// data-root round trip under this binary's code identity and writes one JSON line to the result
/// file. Opens no sockets, reads no config, touches no state.
fn probe_data_root_mode(args: &[std::ffi::OsString]) -> Option<ExitCode> {
    let value_of = |flag: &str| args.iter().position(|arg| arg == flag).and_then(|index| args.get(index + 1)).map(PathBuf::from);
    if !args.iter().any(|arg| arg == "--probe-data-root") {
        return None;
    }
    let (Some(root), Some(result)) = (value_of("--probe-data-root"), value_of("--probe-result")) else {
        eprintln!("usage: rustright-broker --probe-data-root <path> --probe-result <file>");
        return Some(ExitCode::FAILURE);
    };
    let (ok, line) = rustright_service::data_root::probe_report(&root);
    if let Err(error) = std::fs::write(&result, format!("{line}\n")) {
        eprintln!("cannot write probe result {}: {error}", result.display());
        return Some(ExitCode::FAILURE);
    }
    Some(if ok { ExitCode::SUCCESS } else { ExitCode::FAILURE })
}

/// `--generate-attestation-key <control root>`: creates the host's attestation key (never overwriting one)
/// and prints the enrollment record (key id and public key; never the secret) as one JSON line.
fn generate_attestation_key_mode(args: &[std::ffi::OsString]) -> Option<ExitCode> {
    let index = args.iter().position(|arg| arg == "--generate-attestation-key")?;
    let Some(root) = args.get(index + 1).map(PathBuf::from) else {
        eprintln!("usage: rustright-broker --generate-attestation-key <control root>");
        return Some(ExitCode::FAILURE);
    };
    let created_at = rustright_service::time::iso8601_utc_millis(std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map(|d| d.as_millis() as u64).unwrap_or(0));
    match rustright_broker::job_service::attestation::AttestationKey::generate(&root, &created_at) {
        Ok(record) => {
            println!("{record}");
            Some(ExitCode::SUCCESS)
        }
        Err(error) => {
            eprintln!("rustright-broker: {}", error.message);
            Some(ExitCode::FAILURE)
        }
    }
}

#[tokio::main]
async fn main() -> ExitCode {
    let args: Vec<std::ffi::OsString> = std::env::args_os().skip(1).collect();
    // Trampoline for job spawns: replace this image with the job, disclaiming macOS responsibility.
    #[cfg(target_os = "macos")]
    if args.first().is_some_and(|arg| arg == rustright_process::DISCLAIM_EXEC_FLAG) {
        let Some(program) = args.get(1) else {
            eprintln!("rustright-broker: {} needs a program", rustright_process::DISCLAIM_EXEC_FLAG);
            return ExitCode::from(127);
        };
        let error = rustright_process::exec_disclaimed(program, &args[2..]);
        eprintln!("rustright-broker: {}: cannot run {}: {error}", rustright_process::DISCLAIM_EXEC_FLAG, program.to_string_lossy());
        return ExitCode::from(127);
    }
    // No disclaim trampoline: a disclaimed job is its own TCC identity, and one on /Volumes/D (rustc) blocks
    // forever in dyld waiting for a Removable Volumes consent nobody can give. Jobs inherit the broker's grants.
    if let Some(code) = probe_data_root_mode(&args) {
        return code;
    }
    if let Some(code) = generate_attestation_key_mode(&args) {
        return code;
    }
    // Whatever started the broker (Task Scheduler at priority 7 on Windows), what it spawns runs at normal priority.
    // Not fail-closed: a failure is on stderr here, then in health's `priority` and the lifecycle log's
    // `BROKER_PRIORITY_NOT_NORMAL` once they exist.
    let priority = rustright_broker::host_priority::normalize_and_record();
    if !priority.normalized {
        eprintln!("rustright-broker: could not set normal process priority: {}", priority.describe());
    }
    let config_path = std::env::args_os().nth(1).map(PathBuf::from);
    let options = BrokerOptions { config_path: config_path.as_deref() };
    // The startup the test broker host runs too (`rustright_broker::serve`): config, identity, job service, singleton, endpoint, shutdown.
    match rustright_broker::serve(options, None, termination_signal).await {
        Ok(()) => ExitCode::SUCCESS,
        Err(error) => {
            eprintln!("{}", error.message);
            ExitCode::FAILURE
        }
    }
}
