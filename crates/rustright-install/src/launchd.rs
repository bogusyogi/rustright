//! macOS LaunchAgent: the plist, the `launchctl` service control, and the process probe.
//! Port of `renderPlist` (bootstrap-macos-cli.mjs), `createMacOSRuntimeCallbacks`
//! (runtime-cutover-macos.mjs) and `stopManagedLaunchd` / `restartManagedLaunchd`
//! (runtime-cutover-macos-cli.mjs).
//!
//! The plist keeps every Node key. Only `ProgramArguments` changes: the first element is
//! now the `rustright-broker` binary inside the runtime, and the second is the config path.
//! Node's `node <broker.mjs> <config>` form no longer exists.

use crate::health::{handshake, Timing};
use crate::runner::{run_ok, CommandRunner};
use crate::runtime::{broker_executable, read_manifest, BROKER_STEM, LEGACY_LINK, LIVE_DIR};
use crate::service::{ActivationCandidate, ProcessState, RollbackOutcome, Service, ServiceInstance, StopProof};
use crate::transport::{listener_open, BrokerTransport};
use rustright_config::Platform;
use rustright_core::{RkError, RkResult};
use std::fs;
use std::path::{Path, PathBuf};

/// The managed LaunchAgent label. Node `LABEL` in bootstrap-macos-cli.mjs.
pub const LABEL: &str = rustright_config::identity::LAUNCHD_LABEL;

/// Escapes the three XML characters Node escapes in every plist value.
fn escape(value: &str) -> String {
    value.replace('&', "&amp;").replace('<', "&lt;").replace('>', "&gt;")
}

/// Reverses [`escape`] for the three entities.
fn unescape(value: &str) -> String {
    value.replace("&amp;", "&").replace("&lt;", "<").replace("&gt;", ">")
}

/// Soft open-file limit launchd applies to the broker and so to every child. launchd's own default is
/// 256, which starves cargo and sccache hashing. 10240 is `OPEN_MAX` on macOS, always accepted; the
/// broker raises its own limit further at startup (see its `FD_LIMIT` event).
pub const LAUNCHD_SOFT_NOFILE: u32 = 10_240;

/// Seconds launchd waits after SIGTERM before SIGKILL. It must exceed the broker's longest shutdown (`stop_jobs` in the broker's
/// journal_impl.rs: admission wait capped at `ADMISSION_DRAIN_CAP` 120 s, two `JOB_DRAIN_DEADLINE` 10 s drains, the 10 s non-idempotent
/// wait, a further 10 s drain, then the 15 s cache close), 165 s in all, with margin; launchd's default is 20 s.
pub const LAUNCHD_EXIT_TIMEOUT_SECS: u32 = 180;

/// Renders the LaunchAgent plist. `broker` is the `rustright-broker` path inside
/// the fixed `runtime` directory, `config` the config path, and `path_env` the PATH to hand the service.
/// Node `renderPlist`. The sccache log lives beside the config, under `logs/`.
pub fn render_plist(label: &str, broker: &str, config: &str, path_env: &str) -> String {
    let config_dir = Path::new(config).parent().unwrap_or_else(|| Path::new("/"));
    let logs = config_dir.join("logs").to_string_lossy().into_owned();
    let socket = config_dir.join("broker.sock").to_string_lossy().into_owned();
    // Build workers inherit launchd's QoS. User-requested compilation must not inherit
    // Background throttling; broker admission still bounds concurrency.
    format!(
        "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n\
<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n\
<plist version=\"1.0\">\n\
<dict>\n\
\t<key>EnvironmentVariables</key>\n\
\t<dict>\n\
\t\t<key>PATH</key>\n\
\t\t<string>{path}</string>\n\
\t\t<key>RUSTRIGHT_BUILD_BROKER_SOCKET</key>\n\
\t\t<string>{socket}</string>\n\
\t\t<key>SCCACHE_ERROR_LOG</key>\n\
\t\t<string>{sccache_log}</string>\n\
\t</dict>\n\
\t<key>ExitTimeOut</key>\n\
\t<integer>{exit_timeout}</integer>\n\
\t<key>KeepAlive</key>\n\
\t<true/>\n\
\t<key>Label</key>\n\
\t<string>{label}</string>\n\
\t<key>ProcessType</key>\n\
\t<string>Standard</string>\n\
\t<key>ProgramArguments</key>\n\
\t<array>\n\
\t\t<string>{broker}</string>\n\
\t\t<string>{config}</string>\n\
\t</array>\n\
\t<key>RunAtLoad</key>\n\
\t<true/>\n\
\t<key>SoftResourceLimits</key>\n\
\t<dict>\n\
\t\t<key>NumberOfFiles</key>\n\
\t\t<integer>{nofile}</integer>\n\
\t</dict>\n\
\t<key>StandardErrorPath</key>\n\
\t<string>{stderr}</string>\n\
\t<key>StandardOutPath</key>\n\
\t<string>{stdout}</string>\n\
</dict>\n\
</plist>\n",
        nofile = LAUNCHD_SOFT_NOFILE,
        exit_timeout = LAUNCHD_EXIT_TIMEOUT_SECS,
        path = escape(path_env),
        socket = escape(&socket),
        sccache_log = escape(&format!("{logs}/sccache.stderr.log")),
        label = escape(label),
        broker = escape(broker),
        config = escape(config),
        stderr = escape(&format!("{logs}/build-control.stderr.log")),
        stdout = escape(&format!("{logs}/build-control.stdout.log")),
    )
}

/// The label of the watchdog's LaunchAgent: the broker's label plus `.watchdog`.
pub fn watchdog_label(broker_label: &str) -> String {
    format!("{broker_label}.watchdog")
}

/// The watchdog's plist: beside the broker's, named for the watchdog's own label.
pub fn watchdog_plist_path(broker_plist: &Path, label: &str) -> PathBuf {
    broker_plist.with_file_name(format!("{label}.plist"))
}

/// What the watchdog's plist is rendered from. Every path is the one the broker's plist or config already names.
#[derive(Debug, Clone, Copy)]
pub struct WatchdogPlist<'a> {
    /// The watchdog's own label.
    pub label: &'a str,
    /// The broker's label, which the watchdog restarts with `launchctl kickstart -k`.
    pub broker_label: &'a str,
    /// The broker's launchd user: `gui/<uid>`, or the `system` domain when `None`.
    pub uid: Option<u32>,
    pub executable: &'a str,
    pub endpoint: &'a str,
    pub lifecycle: &'a str,
    pub state: &'a str,
    /// The broker's log directory, which the watchdog's stdout and stderr go to.
    pub logs: &'a str,
}

/// The watchdog's `ProgramArguments`: the executable, then the Unix flags of `rustright-watchdog`.
pub fn watchdog_program_arguments(spec: &WatchdogPlist<'_>) -> Vec<String> {
    let mut arguments: Vec<String> =
        [spec.executable, "--endpoint", spec.endpoint, "--lifecycle", spec.lifecycle, "--state", spec.state, "--label", spec.broker_label, "--domain"].iter().map(|part| (*part).to_owned()).collect();
    match spec.uid {
        Some(uid) => arguments.extend(["gui".to_owned(), "--uid".to_owned(), uid.to_string()]),
        None => arguments.push("system".to_owned()),
    }
    arguments
}

/// Renders the watchdog's LaunchAgent: one pass every [`crate::watchdog::WATCHDOG_INTERVAL_SECS`] seconds. It has no `RunAtLoad`, so the first pass comes
/// one interval after the load, after the broker's first heartbeat, and no `KeepAlive`: a pass is short and launchd starts the next.
pub fn render_watchdog_plist(spec: &WatchdogPlist<'_>) -> String {
    let arguments: String = watchdog_program_arguments(spec).iter().map(|argument| format!("\t\t<string>{}</string>\n", escape(argument))).collect();
    format!(
        "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n\
<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n\
<plist version=\"1.0\">\n\
<dict>\n\
\t<key>Label</key>\n\
\t<string>{label}</string>\n\
\t<key>ProcessType</key>\n\
\t<string>Standard</string>\n\
\t<key>ProgramArguments</key>\n\
\t<array>\n\
{arguments}\
\t</array>\n\
\t<key>StandardErrorPath</key>\n\
\t<string>{stderr}</string>\n\
\t<key>StandardOutPath</key>\n\
\t<string>{stdout}</string>\n\
\t<key>StartInterval</key>\n\
\t<integer>{interval}</integer>\n\
</dict>\n\
</plist>\n",
        label = escape(spec.label),
        stderr = escape(&format!("{}/watchdog.stderr.log", spec.logs)),
        stdout = escape(&format!("{}/watchdog.stdout.log", spec.logs)),
        interval = crate::watchdog::WATCHDOG_INTERVAL_SECS,
    )
}

/// Whether the plist's `Label` is exactly `label`. Node `exactPlistLabel`.
pub fn plist_has_label(contents: &str, label: &str) -> bool {
    plist_string_after_key(contents, "Label").as_deref() == Some(label)
}

/// The `<string>` immediately following `<key>key</key>`, whitespace-tolerant.
fn plist_string_after_key(contents: &str, key: &str) -> Option<String> {
    let marker = format!("<key>{key}</key>");
    let start = contents.find(&marker)? + marker.len();
    let rest = contents[start..].trim_start();
    let body = rest.strip_prefix("<string>")?;
    let end = body.find("</string>")?;
    Some(body[..end].trim().to_owned())
}

/// The `PATH` the LaunchAgent's environment carries, if the plist names one. Bootstrap keeps an
/// operator's PATH when it regenerates the plist.
pub fn plist_env_path(contents: &str) -> Option<String> {
    plist_string_after_key(contents, "PATH")
}

/// The `ProgramArguments` strings in order, unescaped. Node `plistProgramArguments`.
pub fn plist_program_arguments(contents: &str) -> RkResult<Vec<String>> {
    let after = contents.find("ProgramArguments").ok_or_else(|| RkError::new("plist ProgramArguments are required"))?;
    let tail = &contents[after..];
    let open = tail.find("<array>").ok_or_else(|| RkError::new("plist ProgramArguments are required"))?;
    let block_start = open + "<array>".len();
    let close = tail[block_start..].find("</array>").ok_or_else(|| RkError::new("plist ProgramArguments are required"))?;
    let block = &tail[block_start..block_start + close];
    let mut values = Vec::new();
    let mut rest = block;
    while let Some(start) = rest.find("<string>") {
        let body = &rest[start + "<string>".len()..];
        let end = body.find("</string>").ok_or_else(|| RkError::new("plist string is not closed"))?;
        values.push(unescape(&body[..end]));
        rest = &body[end + "</string>".len()..];
    }
    Ok(values)
}

/// The PID from `launchctl print` output: the first `pid = N` line, case-insensitive.
/// Node `serviceStatus`.
pub fn parse_launchctl_pid(text: &str) -> Option<i64> {
    text.lines().find_map(|line| {
        let trimmed = line.trim_start();
        let rest = trimmed.get(..3).filter(|head| head.eq_ignore_ascii_case("pid")).map(|_| trimmed[3..].trim_start())?;
        let digits = rest.strip_prefix('=')?.trim_start();
        let number: String = digits.chars().take_while(char::is_ascii_digit).collect();
        number.parse::<i64>().ok()
    })
}

/// The launchd names for one managed service.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct LaunchdTarget {
    pub label: String,
    pub uid: Option<u32>,
    pub plist: PathBuf,
}

impl LaunchdTarget {
    /// Validates the label as Node does (`^[A-Za-z0-9][A-Za-z0-9_.-]*$`).
    pub fn new(label: &str, uid: Option<u32>, plist: &Path) -> RkResult<Self> {
        let valid = label.bytes().next().is_some_and(|byte| byte.is_ascii_alphanumeric()) && label.bytes().all(|byte| byte.is_ascii_alphanumeric() || matches!(byte, b'_' | b'.' | b'-'));
        if !valid {
            return Err(RkError::new("launchdLabel must be an exact launchd label"));
        }
        Ok(Self { label: label.to_owned(), uid, plist: plist.to_path_buf() })
    }

    /// `gui/<uid>/<label>` for a user agent, `system/<label>` otherwise.
    pub fn target(&self) -> String {
        match self.uid {
            Some(uid) => format!("gui/{uid}/{}", self.label),
            None => format!("system/{}", self.label),
        }
    }

    /// `gui/<uid>` or `system`.
    pub fn domain(&self) -> String {
        match self.uid {
            Some(uid) => format!("gui/{uid}"),
            None => "system".to_owned(),
        }
    }
}

/// The macOS service backend. All `launchctl` and `ps` calls go through `runner`, and every
/// socket exchange through `transport`.
pub struct LaunchdService<'a> {
    pub target: LaunchdTarget,
    /// The broker endpoint, `unixSocket` of the candidate config.
    pub endpoint: String,
    /// The config the broker runs with. Rollback reads its `unixSocket`.
    pub config_path: PathBuf,
    /// The control root. A host not yet cut over still has its runtime here (`runtime`, or `runtime-current`).
    pub control_root: PathBuf,
    /// The runtime root, which holds the fixed `runtime`, `runtime.previous` and `runtime.next`.
    pub runtime_root: PathBuf,
    pub runner: &'a dyn CommandRunner,
    pub transport: &'a dyn BrokerTransport,
    pub timing: Timing<'a>,
    /// Open v1 request count. A non-zero count refuses the restart. Node `drainProbe`.
    pub drain_open: &'a dyn Fn() -> RkResult<u64>,
    pub poll_ms: u64,
}

impl LaunchdService<'_> {
    fn now(&self) -> u64 {
        self.timing.clock.now_ms()
    }

    fn remaining(&self, deadline: u64) -> u64 {
        deadline.saturating_sub(self.now()).max(1)
    }

    /// The live PID launchd reports, or an error when the service is not loaded.
    fn status_pid(&self) -> RkResult<Option<i64>> {
        let target = self.target.target();
        let text = run_ok(self.runner, "launchctl", &["print", &target])?;
        Ok(parse_launchctl_pid(&text))
    }

    /// Bootstraps the plist into the domain. Node `bootstrap`.
    fn bootstrap(&self) -> RkResult<()> {
        let domain = self.target.domain();
        let plist = self.target.plist.to_string_lossy().into_owned();
        run_ok(self.runner, "launchctl", &["bootstrap", &domain, &plist]).map(|_| ())
    }

    /// Returns the current PID and whether the plist had to be bootstrapped. Node `ensureLoaded`.
    fn ensure_loaded(&self) -> RkResult<(Option<i64>, bool)> {
        match self.status_pid() {
            Ok(pid) => Ok((pid, false)),
            Err(initial) => {
                self.bootstrap()?;
                match self.status_pid() {
                    Ok(pid) => Ok((pid, true)),
                    Err(error) => Err(RkError::new(format!("launchd service is unavailable after bootstrap: {} (initial: {})", error.message, initial.message))),
                }
            }
        }
    }

    /// Polls until launchd reports a PID other than `previous`. Node `waitForPid`.
    fn wait_for_pid(&self, previous: Option<i64>, deadline: u64, timeout_ms: u64) -> RkResult<i64> {
        let mut last = None;
        while self.now() <= deadline {
            if let Ok(Some(pid)) = self.status_pid() {
                last = Some(pid);
                if pid > 0 && Some(pid) != previous {
                    return Ok(pid);
                }
            }
            (self.timing.sleep_ms)(self.poll_ms.min(self.remaining(deadline)));
        }
        let suffix = last.map(|pid| format!(" (PID {pid})")).unwrap_or_default();
        Err(RkError::new(format!("launchd service did not produce a new live PID within {timeout_ms}ms{suffix}")))
    }

    /// Path of the prior runtime directory: a name under the runtime root, or the absolute path of a legacy
    /// runtime that still sits under the control root (`join` keeps an absolute `name` as it is).
    fn runtime_dir(&self, name: &str) -> PathBuf {
        self.runtime_root.join(name)
    }
}

impl Service for LaunchdService<'_> {
    fn domain_available(&self) -> RkResult<bool> {
        let domain = self.target.domain();
        Ok(self.runner.run("launchctl", &["print", &domain])?.status == 0)
    }

    fn stop(&self) -> RkResult<StopProof> {
        let target = self.target.target();
        let domain = self.target.domain();
        let plist = self.target.plist.to_string_lossy().into_owned();
        run_ok(self.runner, "launchctl", &["disable", &target])?;
        let _ = self.runner.run("launchctl", &["bootout", &domain, &plist]);
        if self.status_pid().is_ok() {
            return Err(RkError::new("managed launchd service remains loaded after bootout"));
        }
        if listener_open(&self.endpoint) {
            return Err(RkError::new("managed broker listener remains reachable after stop"));
        }
        Ok(StopProof { target, listener_open: false })
    }

    fn start(&self) -> RkResult<()> {
        let target = self.target.target();
        run_ok(self.runner, "launchctl", &["enable", &target])?;
        // Already loaded is fine.
        let _ = self.bootstrap();
        run_ok(self.runner, "launchctl", &["kickstart", &target]).map(|_| ())
    }

    fn install_definition(&self) -> RkResult<()> {
        // The plist is written by bootstrap before cutover; a LaunchAgent needs no per-candidate definition.
        Ok(())
    }

    fn restart_candidate(&self, candidate: &ActivationCandidate, timeout_ms: u64) -> RkResult<ServiceInstance> {
        let open = (self.drain_open)()?;
        if open > 0 {
            return Err(RkError::new(format!("legacy broker has {open} open v1 request(s); cutover refused")));
        }
        let target = self.target.target();
        run_ok(self.runner, "launchctl", &["enable", &target])?;
        // A failed load is treated as "not loaded", so the service is kickstarted.
        let (previous, bootstrapped) = self.ensure_loaded().unwrap_or((None, false));
        let deadline = self.now().saturating_add(timeout_ms);
        // A fresh bootstrap starts a RunAtLoad service already. Kicking it would race the
        // activation against termination of that PID, so only an already-loaded service is kicked.
        if !bootstrapped {
            run_ok(self.runner, "launchctl", &["kickstart", "-k", &target])?;
        }
        let pid = self.wait_for_pid(if bootstrapped { None } else { previous }, deadline, timeout_ms)?;
        let identity = handshake(self.transport, &self.endpoint, &candidate.identity, self.remaining(deadline), true, "launchd runtime", &self.timing)?;
        Ok(ServiceInstance { pid, runtime_identity: Some(identity) })
    }

    fn probe_candidate(&self, candidate: &ActivationCandidate, restart: &ServiceInstance, timeout_ms: u64) -> RkResult<ServiceInstance> {
        let deadline = self.now().saturating_add(timeout_ms);
        let identity = handshake(self.transport, &self.endpoint, &candidate.identity, self.remaining(deadline), true, "launchd runtime", &self.timing)?;
        let pid = self.status_pid()?;
        if pid != Some(restart.pid) {
            return Err(RkError::new("launchd service PID changed during probe"));
        }
        Ok(ServiceInstance { pid: restart.pid, runtime_identity: Some(identity) })
    }

    fn process_state(&self, pid: i64, runtime_dir: &Path) -> RkResult<ProcessState> {
        let not_alive = ProcessState { alive: false, runtime_path: None };
        if self.status_pid()? != Some(pid) || !runtime_dir.is_absolute() {
            return Ok(not_alive);
        }
        let text = run_ok(self.runner, "ps", &["-ww", "-p", &pid.to_string(), "-o", "command="])?;
        let command = text.trim();
        let config = self.config_path.to_string_lossy().into_owned();
        let own = broker_executable(runtime_dir, Platform::host());
        let relative = own.strip_prefix(runtime_dir).map(Path::to_path_buf).unwrap_or_else(|_| PathBuf::from(BROKER_STEM));
        // The fixed path, and a legacy `runtime-current` spelling for a rollback to a not-yet-migrated host.
        let candidates = [own.clone(), self.runtime_root.join(LIVE_DIR).join(&relative), self.control_root.join(LIVE_DIR).join(&relative), self.control_root.join(LEGACY_LINK).join(relative)];
        let Some(matched) = candidates.iter().find(|binary| command == format!("{} {config}", binary.to_string_lossy())) else {
            return Ok(not_alive);
        };
        // The matched path must resolve to the candidate's own broker binary.
        if fs::canonicalize(matched).ok() != fs::canonicalize(&own).ok() {
            return Ok(not_alive);
        }
        Ok(ProcessState { alive: true, runtime_path: Some(runtime_dir.to_path_buf()) })
    }

    fn rollback(&self, prior: Option<&str>, timeout_ms: u64) -> RkResult<RollbackOutcome> {
        let Some(prior) = prior else {
            return Err(RkError::new("cannot rollback launchd runtime without prior selection"));
        };
        let prior_dir = self.runtime_dir(prior);
        let prior_identity = read_manifest(&prior_dir).ok().and_then(|manifest| manifest.identity().ok());
        let Some(prior_identity) = prior_identity else {
            // A runtime that predates the manifest protocol. Leave the service stopped so legacy admission stays closed.
            let target = self.target.target();
            let domain = self.target.domain();
            let plist = self.target.plist.to_string_lossy().into_owned();
            run_ok(self.runner, "launchctl", &["disable", &target])?;
            let _ = self.runner.run("launchctl", &["bootout", &domain, &plist]);
            if self.status_pid().is_ok() {
                return Err(RkError::new("legacy rollback service did not stop"));
            }
            if listener_open(&self.endpoint) {
                return Err(RkError::new("legacy rollback listener remains open"));
            }
            return Ok(RollbackOutcome { pid: None, legacy: true, stopped: true });
        };
        let target = self.target.target();
        run_ok(self.runner, "launchctl", &["enable", &target])?;
        let (previous, bootstrapped) = self.ensure_loaded()?;
        if !bootstrapped {
            run_ok(self.runner, "launchctl", &["kickstart", "-k", &target])?;
        }
        let deadline = self.now().saturating_add(timeout_ms);
        let pid = self.wait_for_pid(if bootstrapped { None } else { previous }, deadline, timeout_ms)?;
        // The restored config decides which socket the prior runtime listens on.
        let endpoint = restored_socket(&self.config_path).unwrap_or_else(|| self.endpoint.clone());
        handshake(self.transport, &endpoint, &prior_identity, self.remaining(deadline), false, "launchd runtime", &self.timing)?;
        let state = self.process_state(pid, &prior_dir)?;
        if !state.alive {
            return Err(RkError::new("rollback launchd process is not live"));
        }
        Ok(RollbackOutcome { pid: Some(pid), legacy: false, stopped: false })
    }

    fn remove_definition(&self) -> RkResult<()> {
        let domain = self.target.domain();
        let plist = self.target.plist.to_string_lossy().into_owned();
        // Unloading an unloaded job fails harmlessly; the file is what must go.
        let _ = self.runner.run("launchctl", &["bootout", &domain, &plist]);
        match fs::remove_file(&self.target.plist) {
            Ok(()) => Ok(()),
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(()),
            Err(error) => Err(RkError::new(format!("cannot remove {}: {error}", self.target.plist.display()))),
        }
    }
}

/// `unixSocket` from the restored config, if the file is readable and names one.
fn restored_socket(config_path: &Path) -> Option<String> {
    let text = fs::read_to_string(config_path).ok()?;
    let value: serde_json::Value = serde_json::from_str(text.trim_start_matches('\u{feff}')).ok()?;
    value.get("unixSocket").and_then(serde_json::Value::as_str).map(str::to_owned)
}
