//! Platform-independent pieces: argument parsing, env-map merge, command-line quoting, environment block.

use std::collections::BTreeMap;

#[derive(Debug, PartialEq, Eq)]
pub enum Command {
    /// Launch `program args...` at Low integrity.
    Launch {
        env_map: BTreeMap<String, Option<String>>,
        /// `--no-window`: create the child with no console window.
        no_window: bool,
        program: String,
        args: Vec<String>,
    },
    /// Hidden child mode used by the self-probe: try to create `path`, report the outcome by exit code.
    InternalProbe {
        path: String,
    },
    Version,
}

pub const USAGE: &str = "usage: rustright-agent-launch [--env-map <json | @file>] [--no-window] -- <program> [args...]";

/// Parses argv (without `argv[0]`). `read_file` resolves `--env-map @path`.
pub fn parse(argv: &[String], read_file: &dyn Fn(&str) -> Result<String, String>) -> Result<Command, String> {
    let mut env_map = BTreeMap::new();
    let mut no_window = false;
    let mut index = 0;
    while index < argv.len() {
        match argv[index].as_str() {
            "--" => {
                let program = argv.get(index + 1).ok_or_else(|| format!("missing program after `--`\n{USAGE}"))?;
                return Ok(Command::Launch { env_map, no_window, program: program.clone(), args: argv[index + 2..].to_vec() });
            }
            "--no-window" => {
                no_window = true;
                index += 1;
            }
            "--env-map" => {
                let value = argv.get(index + 1).ok_or_else(|| format!("--env-map needs a value\n{USAGE}"))?;
                let text = match value.strip_prefix('@') {
                    Some(path) => read_file(path)?,
                    None => value.clone(),
                };
                for (key, entry) in parse_env_map(&text)? {
                    env_map.insert(key, entry);
                }
                index += 2;
            }
            "--version" if argv.len() == 1 => return Ok(Command::Version),
            "--internal-probe" if argv.len() == 2 => return Ok(Command::InternalProbe { path: argv[1].clone() }),
            other => return Err(format!("unexpected argument `{other}` (the program goes after `--`)\n{USAGE}")),
        }
    }
    Err(format!("missing `-- <program>`\n{USAGE}"))
}

/// A JSON object of string values. A `null` value removes the variable.
pub fn parse_env_map(text: &str) -> Result<BTreeMap<String, Option<String>>, String> {
    let value: serde_json::Value = serde_json::from_str(text).map_err(|error| format!("--env-map is not valid JSON: {error}"))?;
    let object = value.as_object().ok_or("--env-map must be a JSON object of name to string")?;
    let mut map = BTreeMap::new();
    for (key, entry) in object {
        if key.is_empty() || key.contains('=') || key.contains('\0') {
            return Err(format!("--env-map has an invalid variable name `{key}`"));
        }
        match entry {
            serde_json::Value::String(text) if !text.contains('\0') => map.insert(key.clone(), Some(text.clone())),
            serde_json::Value::Null => map.insert(key.clone(), None),
            _ => return Err(format!("--env-map value for `{key}` must be a string or null")),
        };
    }
    Ok(map)
}

/// Merges the map over the base environment. Names compare case-insensitively (Windows); the map's spelling
/// wins. A `None` entry removes the variable. Result is sorted case-insensitively, as `CreateProcess` expects.
pub fn merge_env(base: Vec<(String, String)>, map: &BTreeMap<String, Option<String>>) -> Vec<(String, String)> {
    let mut merged: BTreeMap<String, (String, String)> = BTreeMap::new();
    for (key, value) in base {
        merged.insert(key.to_ascii_uppercase(), (key, value));
    }
    for (key, entry) in map {
        match entry {
            Some(value) => merged.insert(key.to_ascii_uppercase(), (key.clone(), value.clone())),
            None => merged.remove(&key.to_ascii_uppercase()),
        };
    }
    merged.into_values().collect()
}

/// UTF-16 environment block: `NAME=value\0` ... `\0\0`. An empty environment still needs two terminators.
pub fn env_block(entries: &[(String, String)]) -> Vec<u16> {
    let mut block = Vec::new();
    for (key, value) in entries {
        block.extend(format!("{key}={value}").encode_utf16());
        block.push(0);
    }
    if block.is_empty() {
        block.push(0);
    }
    block.push(0);
    block
}

/// Quotes one argument by the `CommandLineToArgvW` / MSVCRT rules.
pub fn quote_arg(arg: &str) -> String {
    if !arg.is_empty() && !arg.contains([' ', '\t', '\n', '\x0b', '"']) {
        return arg.to_owned();
    }
    let mut out = String::from("\"");
    let mut backslashes = 0usize;
    for ch in arg.chars() {
        match ch {
            '\\' => backslashes += 1,
            '"' => {
                out.push_str(&"\\".repeat(backslashes * 2 + 1));
                out.push('"');
                backslashes = 0;
            }
            _ => {
                out.push_str(&"\\".repeat(backslashes));
                out.push(ch);
                backslashes = 0;
            }
        }
    }
    out.push_str(&"\\".repeat(backslashes * 2));
    out.push('"');
    out
}

pub fn command_line(program: &str, args: &[String]) -> String {
    std::iter::once(program).chain(args.iter().map(String::as_str)).map(quote_arg).collect::<Vec<_>>().join(" ")
}
