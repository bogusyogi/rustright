//! Injected system effects. Every `launchctl`, `schtasks`, `powershell`, `icacls`,
//! `diskutil` and `ps` call in this crate goes through [`CommandRunner`], so tests
//! never reach the real system. Only the `--apply` path of the binary constructs
//! [`SystemRunner`]. Node counterpart: the `execFile` seams in the `runtime-cutover-*`
//! and bootstrap modules.

use rustright_core::{RkError, RkResult};
use std::sync::Mutex;

/// Captured result of one child process. A non-zero status is data, not an error,
/// so callers decide what it means (see [`run_ok`]).
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct CommandOutput {
    pub status: i32,
    pub stdout: String,
    pub stderr: String,
}

impl CommandOutput {
    /// A successful, silent result.
    pub fn ok() -> Self {
        Self::default()
    }

    /// A successful result with `stdout`.
    pub fn stdout(text: impl Into<String>) -> Self {
        Self { stdout: text.into(), ..Self::default() }
    }

    /// A failed result with `status` and `stderr`.
    pub fn failed(status: i32, stderr: impl Into<String>) -> Self {
        Self { status, stderr: stderr.into(), ..Self::default() }
    }
}

/// Runs one program without a shell. `Err` means the program could not be started.
pub trait CommandRunner {
    fn run(&self, program: &str, args: &[&str]) -> RkResult<CommandOutput>;

    /// The `core.autocrlf` the checkout's files were written with, read with the system and global config that the sealed `git` calls
    /// cannot see (#213). `None` when it is unset or unreadable. The default reads nothing, so scripted runners stay pure.
    fn checkout_autocrlf(&self, _checkout: &str) -> Option<String> {
        None
    }
}

/// Runs the command and returns stdout, failing on a non-zero status, as Node's `execFile` does.
pub fn run_ok(runner: &dyn CommandRunner, program: &str, args: &[&str]) -> RkResult<String> {
    let output = runner.run(program, args)?;
    if output.status == 0 {
        Ok(output.stdout)
    } else {
        Err(RkError::new(format!("{program} {} exited {}: {}", args.join(" "), output.status, output.stderr.trim())))
    }
}

/// Real process execution. Constructed only by the binary's `--apply` path.
#[derive(Debug, Default, Clone, Copy)]
pub struct SystemRunner;

/// Seals a `git` command against its ambient environment (GB-73): no inherited repository, index, object, namespace or config selection (`GIT_*`),
/// no system or global config, no prompts, no optional locks. What git reads is then only `-C <checkout>` and its own object database.
pub(crate) fn seal_git(command: &mut std::process::Command) {
    seal_git_with(command, std::env::vars_os().filter_map(|(name, _)| name.into_string().ok()));
}

/// [`seal_git`] over an explicit list of the environment's variable names, so a test can seal against a hostile environment without changing this process's.
pub(crate) fn seal_git_with(command: &mut std::process::Command, names: impl Iterator<Item = String>) {
    for name in names.filter(|name| name.starts_with("GIT_")) {
        command.env_remove(name);
    }
    command.env("GIT_CONFIG_NOSYSTEM", "1").env("GIT_CONFIG_GLOBAL", if cfg!(windows) { "NUL" } else { "/dev/null" }).env("GIT_TERMINAL_PROMPT", "0").env("GIT_OPTIONAL_LOCKS", "0");
}

impl CommandRunner for SystemRunner {
    fn run(&self, program: &str, args: &[&str]) -> RkResult<CommandOutput> {
        let mut command = std::process::Command::new(program);
        command.args(args);
        if std::path::Path::new(program).file_stem().is_some_and(|stem| stem == "git") {
            seal_git(&mut command);
        }
        rustright_core::spawn::windowless(&mut command);
        let output = command.output().map_err(|error| RkError::new(format!("cannot start {program}: {error}")))?;
        Ok(CommandOutput { status: output.status.code().unwrap_or(-1), stdout: String::from_utf8_lossy(&output.stdout).into_owned(), stderr: String::from_utf8_lossy(&output.stderr).into_owned() })
    }

    /// The one unsealed `git` read: a single config key, and the caller accepts only `true`, `false` or `input`.
    fn checkout_autocrlf(&self, checkout: &str) -> Option<String> {
        let mut command = std::process::Command::new("git");
        command.args(["-C", checkout, "config", "--get", "core.autocrlf"]).env("GIT_TERMINAL_PROMPT", "0");
        rustright_core::spawn::windowless(&mut command);
        let output = command.output().ok()?;
        output.status.success().then(|| String::from_utf8_lossy(&output.stdout).trim().to_owned())
    }
}

/// A runner that records every call and answers from a handler. Used by tests and
/// by the dry-run plan, which must not touch the system.
/// A scripted answer for one command.
pub type ScriptedHandler = Box<dyn Fn(&str, &[&str]) -> RkResult<CommandOutput> + Send + Sync>;

pub struct ScriptedRunner {
    calls: Mutex<Vec<Vec<String>>>,
    handler: ScriptedHandler,
}

impl ScriptedRunner {
    pub fn new(handler: impl Fn(&str, &[&str]) -> RkResult<CommandOutput> + Send + Sync + 'static) -> Self {
        Self { calls: Mutex::new(Vec::new()), handler: Box::new(handler) }
    }

    /// A runner that succeeds silently for every command.
    pub fn succeeding() -> Self {
        Self::new(|_, _| Ok(CommandOutput::ok()))
    }

    /// Every call so far, as `[program, arg...]`.
    pub fn calls(&self) -> Vec<Vec<String>> {
        self.calls.lock().unwrap_or_else(|poisoned| poisoned.into_inner()).clone()
    }

    /// Calls whose program is `program`, as their argument lists.
    pub fn calls_to(&self, program: &str) -> Vec<Vec<String>> {
        self.calls().into_iter().filter(|call| call.first().map(String::as_str) == Some(program)).map(|call| call[1..].to_vec()).collect()
    }
}

impl CommandRunner for ScriptedRunner {
    fn run(&self, program: &str, args: &[&str]) -> RkResult<CommandOutput> {
        let mut record = vec![program.to_owned()];
        record.extend(args.iter().map(|arg| (*arg).to_owned()));
        self.calls.lock().unwrap_or_else(|poisoned| poisoned.into_inner()).push(record);
        (self.handler)(program, args)
    }
}
