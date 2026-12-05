//! Watchdog CLI. Prints one JSON event per
//! line on stdout. Exit codes: 0 ok or suppressed, 1 restart attempted and failed,
//! 2 usage or internal error.
//!
//! One pass per run. On Unix the probe is a Unix socket probe and launchd restarts the
//! broker; on Windows the probe is a named-pipe probe and the restart is the broker's
//! scheduled task (graceful `SHUTDOWN`, `schtasks /End`, `schtasks /Run`). On other hosts
//! the binary builds and exits 2 with a "not supported" message.

use std::process::ExitCode;

fn main() -> ExitCode {
    match run(std::env::args().skip(1).collect()) {
        Ok(code) => ExitCode::from(code),
        Err(message) => {
            eprintln!("{message}");
            ExitCode::from(2)
        }
    }
}

#[cfg(any(unix, windows))]
mod pass {
    use rustright_core::{RkResult, SystemClock};
    use rustright_protocol::RuntimeIdentity;
    use rustright_service::watchdog::{FileCooldownStore, SystemCommandRunner, Watchdog, WatchdogAction, WatchdogOptions};
    use rustright_service::EventSink;
    use serde_json::Value;
    use std::collections::HashMap;
    use std::path::PathBuf;
    use std::sync::Arc;
    use std::{fs, io};

    struct StdoutSink;

    impl EventSink for StdoutSink {
        fn emit(&self, event: Value) -> RkResult<()> {
            println!("{event}");
            Ok(())
        }
    }

    pub fn parse_flags(args: Vec<String>, usage: &str) -> Result<HashMap<String, String>, String> {
        let mut flags = HashMap::new();
        let mut iter = args.into_iter();
        while let Some(flag) = iter.next() {
            if !flag.starts_with("--") {
                return Err(format!("unexpected argument {flag}\n{usage}"));
            }
            let value = iter.next().ok_or_else(|| format!("{flag} needs a value\n{usage}"))?;
            flags.insert(flag, value);
        }
        Ok(flags)
    }

    pub fn required(flags: &HashMap<String, String>, name: &str, usage: &str) -> Result<PathBuf, String> {
        flags.get(name).map(PathBuf::from).ok_or_else(|| format!("{name} is required\n{usage}"))
    }

    pub fn runtime_flag(flags: &HashMap<String, String>) -> Result<Value, String> {
        if let Some(text) = flags.get("--runtime") {
            return serde_json::from_str(text).map_err(|error| format!("--runtime must be JSON: {error}"));
        }
        let explicit = flags.get("--runtime-manifest");
        let manifest = match explicit {
            Some(path) => PathBuf::from(path),
            // The installed watchdog and its runtime manifest live in the same directory.
            None => std::env::current_exe().map_err(|error| format!("cannot locate watchdog executable: {error}"))?.with_file_name("runtime-manifest.json"),
        };
        let text = match fs::read_to_string(&manifest) {
            Ok(text) => text,
            Err(error) if explicit.is_none() && error.kind() == io::ErrorKind::NotFound => return Ok(Value::Null),
            Err(error) => return Err(format!("cannot read runtime manifest {}: {error}", manifest.display())),
        };
        let identity: RuntimeIdentity = serde_json::from_str(&text).map_err(|error| format!("invalid runtime manifest {}: {error}", manifest.display()))?;
        serde_json::to_value(identity).map_err(|error| error.to_string())
    }

    #[cfg(test)]
    #[test]
    fn runtime_manifest_supplies_the_probe_identity() {
        let manifest = tempfile::NamedTempFile::new().unwrap();
        let identity = serde_json::to_value(&*rustright_protocol::SOURCE_RUNTIME_IDENTITY).unwrap();
        let flags = HashMap::from([("--runtime-manifest".to_owned(), manifest.path().to_string_lossy().into_owned())]);
        assert!(runtime_flag(&flags).is_err());
        fs::write(manifest.path(), identity.to_string()).unwrap();
        assert_eq!(runtime_flag(&flags).unwrap(), identity);
    }

    pub fn system_runner() -> Arc<SystemCommandRunner> {
        Arc::new(SystemCommandRunner)
    }

    /// Runs one watchdog pass and maps it to the exit code: 1 only when a restart was attempted and failed.
    pub fn run_pass(
        probe: Arc<dyn rustright_service::watchdog::SocketProbe>,
        restarter: Arc<dyn rustright_service::watchdog::Restarter>,
        flags: &HashMap<String, String>,
        usage: &str,
    ) -> Result<u8, String> {
        let endpoint = required(flags, "--endpoint", usage)?;
        let lifecycle = required(flags, "--lifecycle", usage)?;
        let state = required(flags, "--state", usage)?;
        let watchdog = Watchdog { options: WatchdogOptions::default(), probe, restarter, cooldown: Arc::new(FileCooldownStore::new(state)), sink: Arc::new(StdoutSink), clock: Arc::new(SystemClock) };
        let outcome = watchdog.run_once(&endpoint, &lifecycle).map_err(|error| error.message)?;
        let failed_restart = outcome.action == WatchdogAction::Restarted && outcome.event["exitCode"] != 0;
        Ok(u8::from(failed_restart))
    }
}

#[cfg(unix)]
mod unix {
    use super::pass::{parse_flags, run_pass, runtime_flag, system_runner};
    use rustright_service::watchdog::{LaunchctlRestarter, ServiceDomain, UnixSocketProbe, DEFAULT_LABEL};
    use std::sync::Arc;

    const USAGE: &str = "usage: rustright-watchdog --endpoint <socket> --lifecycle <lifecycle.ndjson> \
--state <cooldown.json> [--label <launchd label>] [--domain system|gui] [--uid <uid>] [--runtime <json>] [--runtime-manifest <runtime-manifest.json>]";

    pub fn run(args: Vec<String>) -> Result<u8, String> {
        let flags = parse_flags(args, USAGE)?;
        let domain = match flags.get("--domain").map(String::as_str).unwrap_or("system") {
            "system" => ServiceDomain::System,
            "gui" => {
                let uid = match flags.get("--uid") {
                    Some(text) => text.parse::<u32>().map_err(|_| format!("--uid must be a number\n{USAGE}"))?,
                    None => rustright_service::socket::current_uid(),
                };
                ServiceDomain::Gui { uid }
            }
            other => return Err(format!("unknown --domain {other}\n{USAGE}")),
        };
        let runtime = runtime_flag(&flags)?;
        let restarter = LaunchctlRestarter { runner: system_runner(), label: flags.get("--label").cloned().unwrap_or_else(|| DEFAULT_LABEL.to_owned()), domain };
        run_pass(Arc::new(UnixSocketProbe { runtime }), Arc::new(restarter), &flags, USAGE)
    }
}

#[cfg(windows)]
mod windows {
    use super::pass::{parse_flags, run_pass, runtime_flag, system_runner};
    use rustright_service::watchdog_pipe::{NamedPipeProbe, RestartTiming, WindowsPipe, WindowsTaskRestarter};
    use std::path::PathBuf;
    use std::sync::Arc;

    const USAGE: &str = "usage: rustright-watchdog --endpoint <named pipe> --lifecycle <lifecycle.ndjson> \
--state <cooldown.json> --task <scheduled task name> [--runtime <json>] [--runtime-manifest <runtime-manifest.json>]";

    pub fn run(args: Vec<String>) -> Result<u8, String> {
        let flags = parse_flags(args, USAGE)?;
        let task_name = flags.get("--task").cloned().ok_or_else(|| format!("--task is required\n{USAGE}"))?;
        let runtime = runtime_flag(&flags)?;
        let restarter =
            WindowsTaskRestarter { task_name, manifest: flags.get("--runtime-manifest").map(PathBuf::from), runner: system_runner(), pipe: Arc::new(WindowsPipe), timing: RestartTiming::default() };
        run_pass(Arc::new(NamedPipeProbe { runtime }), Arc::new(restarter), &flags, USAGE)
    }
}

#[cfg(unix)]
fn run(args: Vec<String>) -> Result<u8, String> {
    unix::run(args)
}

#[cfg(windows)]
fn run(args: Vec<String>) -> Result<u8, String> {
    windows::run(args)
}

#[cfg(not(any(unix, windows)))]
fn run(_args: Vec<String>) -> Result<u8, String> {
    Err("rustright-watchdog is not supported on this platform".to_owned())
}
