//! Raw rustc / rustdoc output rewriting.
//! Every destination is moved below a broker-owned output root; linker and
//! external-tool routing authority is refused.

use crate::error::{PolicyError, PolicyResult};
use crate::paths::{basename, is_absolute, join, normalize};

/// `compiler` must be `rustc` or `rustdoc`; `output_root` must be absolute.
pub fn normalize_compiler_output_argv(argv: &[String], compiler: &str, output_root: &str, target_triple: &str) -> PolicyResult<Vec<String>> {
    if !["rustc", "rustdoc"].contains(&compiler) {
        return Err(PolicyError::plain("compiler must be rustc or rustdoc"));
    }
    if argv.iter().any(|value| value.is_empty()) {
        return Err(PolicyError::plain("compiler argv must contain non-empty strings"));
    }
    if !is_absolute(output_root) {
        return Err(PolicyError::plain("broker compiler output root must be absolute"));
    }
    if target_triple.is_empty() || target_triple.contains('\0') {
        return Err(PolicyError::plain("broker compiler target is required"));
    }
    let root = normalize(output_root);
    let mut values: Vec<String> = Vec::new();
    let mut saw_out_dir = false;
    let mut saw_target = false;
    let mut index = 0;
    while index < argv.len() {
        let value = argv[index].as_str();
        index += 1;
        if value == "--target" {
            let target = argv.get(index).map(String::as_str).filter(|t| !t.is_empty()).ok_or_else(|| PolicyError::plain("--target requires a target triple"))?;
            index += 1;
            if target != target_triple {
                return Err(PolicyError::plain(format!("compiler target must match broker target {target_triple}")));
            }
            values.push("--target".into());
            values.push(target_triple.into());
            saw_target = true;
            continue;
        }
        if let Some(target) = value.strip_prefix("--target=") {
            if target != target_triple {
                return Err(PolicyError::plain(format!("compiler target must match broker target {target_triple}")));
            }
            values.push(format!("--target={target_triple}"));
            saw_target = true;
            continue;
        }
        if value.starts_with("-Z") {
            return Err(PolicyError::plain("raw compiler unstable options require an explicit registered capability"));
        }
        if ["--test-builder", "--runtool", "--runtool-arg"].contains(&value) || ["--test-builder=", "--runtool=", "--runtool-arg="].iter().any(|prefix| value.starts_with(prefix)) {
            return Err(PolicyError::plain("raw compiler external tool routing is forbidden"));
        }
        if value == "-C" || value == "--codegen" {
            let option = argv.get(index).map(String::as_str).filter(|o| !o.is_empty()).ok_or_else(|| PolicyError::plain(format!("{value} requires a codegen option")))?;
            index += 1;
            values.push(value.into());
            values.push(normalize_codegen_option(option, &root)?);
            continue;
        }
        if value.starts_with("-C") && value.len() > 2 {
            values.push(format!("-C{}", normalize_codegen_option(&value[2..], &root)?));
            continue;
        }
        if let Some(option) = value.strip_prefix("--codegen=") {
            values.push(format!("--codegen={}", normalize_codegen_option(option, &root)?));
            continue;
        }
        if value == "-o" || value == "--output" || value == "--out-dir" {
            let output = argv.get(index).map(String::as_str).ok_or_else(|| PolicyError::plain(format!("{value} requires an output path")))?;
            index += 1;
            if value == "--out-dir" {
                values.push("--out-dir".into());
                values.push(root.clone());
                saw_out_dir = true;
            } else {
                values.push(value.into());
                values.push(compiler_output_path(output, &root)?);
            }
            continue;
        }
        if value.len() > 2 && value.starts_with("-o") {
            values.push("-o".into());
            values.push(compiler_output_path(&value[2..], &root)?);
            continue;
        }
        if value.starts_with("--out-dir=") {
            values.push(format!("--out-dir={root}"));
            saw_out_dir = true;
            continue;
        }
        if let Some(output) = value.strip_prefix("--output=") {
            values.push(format!("--output={}", compiler_output_path(output, &root)?));
            continue;
        }
        if value == "--emit" {
            let emit = argv.get(index).map(String::as_str).ok_or_else(|| PolicyError::plain("--emit requires a value"))?;
            index += 1;
            values.push("--emit".into());
            values.push(normalize_emit_argument(emit, &root)?);
            continue;
        }
        if let Some(emit) = value.strip_prefix("--emit=") {
            values.push(format!("--emit={}", normalize_emit_argument(emit, &root)?));
            continue;
        }
        values.push(value.into());
    }
    if !saw_out_dir {
        values.push("--out-dir".into());
        values.push(root.clone());
    }
    if !saw_target {
        values.push("--target".into());
        values.push(target_triple.into());
    }
    Ok(values)
}

fn compiler_output_path(value: &str, output_root: &str) -> PolicyResult<String> {
    if value.is_empty() || value == "-" || value.contains('\0') {
        return Err(PolicyError::plain("compiler output path must name a file"));
    }
    let name = basename(value);
    if name.is_empty() || name == "." || name == ".." {
        return Err(PolicyError::plain("compiler output path must remain below broker output root"));
    }
    Ok(join(&[output_root, name]))
}

fn normalize_emit_argument(value: &str, output_root: &str) -> PolicyResult<String> {
    if value.is_empty() {
        return Err(PolicyError::plain("--emit requires a non-empty value"));
    }
    let mut entries = Vec::new();
    for entry in value.split(',') {
        if entry.is_empty() {
            return Err(PolicyError::plain("--emit cannot contain empty output entries"));
        }
        match entry.find('=') {
            None => entries.push(entry.to_string()),
            Some(separator) => {
                let kind = &entry[..separator];
                let path = &entry[separator + 1..];
                if kind.is_empty() {
                    return Err(PolicyError::plain("--emit output kind is required"));
                }
                entries.push(format!("{kind}={}", compiler_output_path(path, output_root)?));
            }
        }
    }
    Ok(entries.join(","))
}

fn normalize_codegen_option(option: &str, output_root: &str) -> PolicyResult<String> {
    let key = option.split_once('=').map_or(option, |(key, _)| key);
    if key.is_empty() {
        return Err(PolicyError::plain("codegen option name is required"));
    }
    if ["linker", "link-arg", "link-args"].contains(&key) {
        return Err(PolicyError::plain(format!("raw compiler {key} authority is forbidden")));
    }
    if key == "incremental" {
        return Ok(format!("incremental={}", join(&[output_root, "incremental"])));
    }
    if key == "profile-generate" {
        return Ok(format!("profile-generate={}", join(&[output_root, "profile"])));
    }
    Ok(option.to_string())
}
