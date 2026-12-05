//! Windows toolchain probe (`probeWindowsToolchain`). Every process call goes through the host.

use super::host::{NativeHost, RunRequest, DEFAULT_OUTPUT_LIMIT};
use super::recipe::{Env, Msvc, Nasm, Perl, Toolchain};
use std::fs;
use std::path::{Path, PathBuf};
use std::time::Duration;

const PROBE_TIMEOUT: Duration = Duration::from_secs(30);

pub(crate) fn probe_windows<H: NativeHost + ?Sized>(host: &H, environment: &Env, program_files_x86: &str) -> Toolchain {
    let run = |file: &Path, args: &[&str]| -> Option<String> {
        let request = RunRequest { file: file.to_path_buf(), args: args.iter().map(|arg| arg.to_string()).collect(), cwd: None, env: None, timeout: PROBE_TIMEOUT, output_limit: DEFAULT_OUTPUT_LIMIT };
        host.run(&request).map(|output| format!("{}{}", output.stdout, output.stderr))
    };
    let mut result = Toolchain { msvc: None, sdk: None, perl: None, nasm: Nasm { present: false, version: None } };

    let vswhere = Path::new(program_files_x86).join("Microsoft Visual Studio").join("Installer").join("vswhere.exe");
    if vswhere.exists() {
        let install = run(&vswhere, &["-latest", "-products", "*", "-requires", "Microsoft.VisualStudio.Component.VC.Tools.x86.x64", "-property", "installationPath"])
            .map(|text| text.trim().to_string())
            .filter(|text| !text.is_empty());
        if let Some(install) = install {
            let install = PathBuf::from(install);
            let version = fs::read_to_string(install.join("VC/Auxiliary/Build/Microsoft.VCToolsVersion.default.txt")).unwrap_or_default().trim().to_string();
            let version = (!version.is_empty()).then_some(version);
            let banner = version.as_ref().map(|version| install.join("VC/Tools/MSVC").join(version).join("bin/Hostx64/x64/cl.exe")).filter(|cl| cl.exists()).and_then(|cl| run(&cl, &[]));
            result.msvc = Some(Msvc { toolset: version, banner: banner.as_deref().and_then(parse_banner) });
        }
    }

    let include = Path::new(program_files_x86).join("Windows Kits").join("10").join("Include");
    let mut sdks: Vec<(Vec<u64>, String)> = fs::read_dir(include)
        .into_iter()
        .flatten()
        .flatten()
        .filter_map(|entry| {
            let name = entry.file_name().to_string_lossy().into_owned();
            parse_sdk_version(&name).map(|parts| (parts, name))
        })
        .collect();
    sdks.sort();
    result.sdk = sdks.pop().map(|(_, name)| name);

    if let Some(perl) = find_on_path(&["perl.exe"], &path_value(environment)) {
        let version = run(&perl, &["--version"]).and_then(|text| parse_paren_version(&text));
        result.perl = Some(Perl { path: perl.to_string_lossy().into_owned(), version });
    }
    if let Some(nasm) = find_on_path(&["nasm.exe"], &path_value(environment)) {
        let version = run(&nasm, &["-v"]).and_then(|text| parse_version_word(&text));
        result.nasm = Nasm { present: true, version };
    }
    result
}

fn path_value(environment: &Env) -> String {
    environment.get("PATH").or_else(|| environment.get("Path")).cloned().unwrap_or_default()
}

fn find_on_path(names: &[&str], path_value: &str) -> Option<PathBuf> {
    for directory in std::env::split_paths(path_value) {
        if directory.as_os_str().is_empty() || is_posix_emulation_directory(&directory) {
            continue;
        }
        for name in names {
            let candidate = directory.join(name);
            if candidate.exists() {
                return Some(candidate);
            }
        }
    }
    None
}

/// The `usr\bin` of Git for Windows or MSYS2: its `perl.exe` is a POSIX-path perl that cannot drive an OpenSSL `Configure` for MSVC,
/// and it sits on the launcher's PATH ahead of the real toolchain (rustright#126). The probe never picks a tool from there.
fn is_posix_emulation_directory(directory: &Path) -> bool {
    let normalized = directory.to_string_lossy().to_ascii_lowercase().replace('\\', "/");
    normalized.trim_end_matches('/').ends_with("/usr/bin")
}

/// Digits and dots, at least one character.
fn is_dotted_number(text: &str) -> bool {
    !text.is_empty() && text.chars().all(|c| c.is_ascii_digit() || c == '.')
}

/// `Version\s+([\d.]+)\s+for\s+(\S+)` on whitespace-separated tokens, joined as "version target".
fn parse_banner(text: &str) -> Option<String> {
    let tokens: Vec<&str> = text.split_whitespace().collect();
    tokens.windows(4).find(|w| w[0] == "Version" && is_dotted_number(w[1]) && w[2] == "for").map(|w| format!("{} {}", w[1], w[3]))
}

/// `\(v([\d.]+)\)`, as perl prints it in `perl --version`.
fn parse_paren_version(text: &str) -> Option<String> {
    text.match_indices("(v").find_map(|(index, _)| {
        let rest = &text[index + 2..];
        let end = rest.find(|c: char| !(c.is_ascii_digit() || c == '.'))?;
        (end > 0 && rest[end..].starts_with(')')).then(|| rest[..end].to_string())
    })
}

/// `/version\s+([\d.]+)/i`, as nasm prints it in `nasm -v`.
fn parse_version_word(text: &str) -> Option<String> {
    let lower = text.to_ascii_lowercase();
    lower.match_indices("version").find_map(|(index, _)| {
        let rest = &text[index + "version".len()..];
        let trimmed = rest.trim_start();
        if trimmed.len() == rest.len() {
            return None;
        }
        let end = trimmed.find(|c: char| !(c.is_ascii_digit() || c == '.')).unwrap_or(trimmed.len());
        (end > 0).then(|| trimmed[..end].to_string())
    })
}

/// `10.x.y.z` as numeric parts, mirroring the `^10\.\d+\.\d+\.\d+$` filter.
fn parse_sdk_version(name: &str) -> Option<Vec<u64>> {
    let parts: Vec<&str> = name.split('.').collect();
    if parts.len() != 4 || parts[0] != "10" {
        return None;
    }
    parts.iter().map(|part| if !part.is_empty() && part.bytes().all(|b| b.is_ascii_digit()) { part.parse::<u64>().ok() } else { None }).collect()
}
