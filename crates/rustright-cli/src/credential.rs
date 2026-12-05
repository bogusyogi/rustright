//! `cargo login` credential handling.
//!
//! A registry token travels only as `credentialStdin`. It never appears in argv.
//! On a terminal it is read with echo off; otherwise the first line of stdin is used.

use rustright_core::{RkError, RkResult};
use rustright_protocol::ManagedAgentRequest;
use std::io::{self, IsTerminal, Read, Write};

/// Cargo global flags that take a value as the next argument.
const CARGO_VALUE_FLAGS: [&str; 7] = ["--manifest-path", "--config", "-C", "-Z", "--color", "--target-dir", "--registry"];

/// Shown when a token is passed on the command line.
pub const ARGV_TOKEN_REFUSAL: &str = "pass registry tokens only through `rustright cargo login` (prompted or piped on stdin), never on the command line";

/// Prompt shown before reading a token from a terminal.
pub const CREDENTIAL_PROMPT: &str = "rustright: paste the registry token (input hidden), then Enter: ";

/// `cargoSubcommandIndex`: index of the Cargo subcommand, skipping toolchain selectors and
/// global flags. `None` if there is none or `--` comes first.
pub fn cargo_subcommand_index(argv: &[String]) -> Option<usize> {
    let mut index = 0;
    while index < argv.len() {
        let value = argv[index].as_str();
        if value == "--" {
            return None;
        }
        if CARGO_VALUE_FLAGS.contains(&value) {
            index += 2;
            continue;
        }
        if value.starts_with('-') || (value.starts_with('+') && value.len() > 1) {
            index += 1;
            continue;
        }
        return Some(index);
    }
    None
}

/// `attachCargoLoginCredential`. Other requests pass through unchanged. `read` supplies the token.
pub fn attach_cargo_login_credential(mut message: ManagedAgentRequest, read: &mut dyn FnMut() -> RkResult<String>) -> RkResult<ManagedAgentRequest> {
    if message.shim != "cargo" {
        return Ok(message);
    }
    let argv = message.request.argv.clone();
    let login = cargo_subcommand_index(&argv);
    let subcommand = login.map(|index| argv[index].as_str());
    if subcommand != Some("login") {
        let end = argv.iter().position(|value| value == "--").unwrap_or(argv.len());
        let token_flag = argv[..end].iter().any(|value| value == "--token" || value.starts_with("--token="));
        if matches!(subcommand, Some("publish") | Some("owner") | Some("yank")) && token_flag {
            return Err(RkError::new(ARGV_TOKEN_REFUSAL));
        }
        return Ok(message);
    }
    let login = login.unwrap_or(0);
    let mut index = login + 1;
    while index < argv.len() {
        if CARGO_VALUE_FLAGS.contains(&argv[index].as_str()) {
            index += 2;
            continue;
        }
        if argv[index] == "--" || !argv[index].starts_with('-') || argv[index] == "--token" || argv[index].starts_with("--token=") {
            return Err(RkError::new(ARGV_TOKEN_REFUSAL));
        }
        index += 1;
    }
    let credential = read()?;
    if credential.is_empty() {
        return Err(RkError::new("no registry token entered"));
    }
    message.credential_stdin = Some(credential);
    Ok(message)
}

/// `readCredentialLine` for piped stdin: the first line, trimmed. Reads to end of input.
pub fn credential_from_piped_input(input: &mut dyn Read) -> RkResult<String> {
    let mut data = Vec::new();
    input.read_to_end(&mut data).map_err(|error| RkError::new(error.to_string()))?;
    let text = String::from_utf8_lossy(&data);
    let first = text.split('\n').next().unwrap_or("");
    Ok(first.strip_suffix('\r').unwrap_or(first).trim().to_string())
}

/// Reads the registry token for `cargo login`. Uses a hidden terminal prompt when stdin is a
/// terminal (Unix), otherwise the first line of piped stdin.
pub fn read_credential(stderr: &mut dyn Write) -> RkResult<String> {
    if io::stdin().is_terminal() {
        return read_hidden_terminal_line(stderr);
    }
    credential_from_piped_input(&mut io::stdin().lock())
}

#[cfg(unix)]
struct TermiosGuard {
    original: libc::termios,
}

#[cfg(unix)]
impl Drop for TermiosGuard {
    fn drop(&mut self) {
        // SAFETY: restores the terminal attributes saved before raw mode was entered.
        unsafe {
            libc::tcsetattr(libc::STDIN_FILENO, libc::TCSANOW, &self.original);
        }
    }
}

/// Raw, no-echo line read on a Unix terminal. Ctrl-C and Ctrl-D cancel, and
/// backspace edits. Terminal attributes are restored on every path.
#[cfg(unix)]
fn read_hidden_terminal_line(stderr: &mut dyn Write) -> RkResult<String> {
    // SAFETY: termios is plain old data, and it is fully initialised by tcgetattr below.
    let mut original: libc::termios = unsafe { std::mem::zeroed() };
    // SAFETY: tcgetattr writes into `original` for the stdin descriptor.
    if unsafe { libc::tcgetattr(libc::STDIN_FILENO, &mut original) } != 0 {
        return Err(RkError::new("cannot read registry token: terminal attributes unavailable"));
    }
    let mut raw = original;
    raw.c_lflag &= !(libc::ECHO | libc::ICANON | libc::ISIG);
    raw.c_cc[libc::VMIN] = 1;
    raw.c_cc[libc::VTIME] = 0;
    // SAFETY: applies the modified attributes to the stdin descriptor.
    unsafe {
        libc::tcsetattr(libc::STDIN_FILENO, libc::TCSANOW, &raw);
    }
    let _guard = TermiosGuard { original };
    let _ = stderr.write_all(CREDENTIAL_PROMPT.as_bytes());
    let _ = stderr.flush();
    let mut value: Vec<u8> = Vec::new();
    let outcome = loop {
        let mut byte = [0u8; 1];
        // SAFETY: reads one byte into a valid one-byte buffer from the stdin descriptor.
        let count = unsafe { libc::read(libc::STDIN_FILENO, byte.as_mut_ptr().cast(), 1) };
        if count <= 0 {
            break Ok(());
        }
        match byte[0] {
            b'\r' | b'\n' => break Ok(()),
            0x03 | 0x04 => break Err(RkError::new("cargo login cancelled")),
            0x7f | 0x08 => {
                value.pop();
            }
            other if other >= b' ' => value.push(other),
            _ => {}
        }
    };
    let _ = stderr.write_all(b"\n");
    let _ = stderr.flush();
    outcome?;
    Ok(String::from_utf8_lossy(&value).trim().to_string())
}

#[cfg(not(unix))]
fn read_hidden_terminal_line(_stderr: &mut dyn Write) -> RkResult<String> {
    Err(RkError::new("hidden registry token prompt is not implemented on Windows; pipe the token on stdin"))
}
