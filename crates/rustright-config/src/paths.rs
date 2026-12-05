//! Lexical POSIX and Windows path helpers for the cases the broker needs.
//! Nothing here touches the filesystem, so Windows paths can be validated on any host.

/// The platform a path string is interpreted for.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Platform {
    Darwin,
    Windows,
    Other,
}

impl Platform {
    /// The platform this binary was compiled for.
    pub fn host() -> Self {
        if cfg!(target_os = "macos") {
            Self::Darwin
        } else if cfg!(windows) {
            Self::Windows
        } else {
            Self::Other
        }
    }

    /// Maps a platform name (`darwin`, `win32`). Anything else is treated as POSIX.
    pub fn from_node(name: &str) -> Self {
        match name {
            "darwin" => Self::Darwin,
            "win32" => Self::Windows,
            _ => Self::Other,
        }
    }

    pub fn is_windows(self) -> bool {
        self == Self::Windows
    }

    pub fn separator(self) -> char {
        if self.is_windows() {
            '\\'
        } else {
            '/'
        }
    }
}

/// Whether `value` is a drive-absolute (`C:\` or `C:/`) or UNC (`\\`) path.
pub fn is_windows_path(value: &str) -> bool {
    let bytes = value.as_bytes();
    let drive = bytes.len() >= 3 && bytes[0].is_ascii_alphabetic() && bytes[1] == b':' && (bytes[2] == b'\\' || bytes[2] == b'/');
    drive || value.starts_with(r"\\")
}

/// Whether `value` is absolute for the given platform.
pub fn is_absolute(platform: Platform, value: &str) -> bool {
    if platform.is_windows() {
        value.starts_with('/') || value.starts_with('\\') || is_windows_path(value)
    } else {
        value.starts_with('/')
    }
}

struct Parts {
    prefix: String,
    rooted: bool,
    segments: Vec<String>,
}

fn segments<'a>(parts: impl Iterator<Item = &'a str>, rooted: bool) -> Vec<String> {
    let mut out: Vec<String> = Vec::new();
    for part in parts {
        match part {
            "" | "." => {}
            ".." => match out.last() {
                Some(last) if last != ".." => {
                    out.pop();
                }
                _ if !rooted => out.push("..".to_string()),
                _ => {}
            },
            other => out.push(other.to_string()),
        }
    }
    out
}

fn split(platform: Platform, value: &str) -> Parts {
    if platform.is_windows() {
        let v = value.replace('/', "\\");
        let bytes = v.as_bytes();
        let (prefix, rest) = if let Some(unc) = v.strip_prefix(r"\\") {
            (r"\\".to_string(), unc.to_string())
        } else if bytes.len() >= 2 && bytes[0].is_ascii_alphabetic() && bytes[1] == b':' {
            (v[..2].to_string(), v[2..].to_string())
        } else {
            (String::new(), v.clone())
        };
        let rooted = rest.starts_with('\\');
        let segments = segments(rest.split('\\'), rooted);
        Parts { prefix, rooted, segments }
    } else {
        let rooted = value.starts_with('/');
        Parts { prefix: String::new(), rooted, segments: segments(value.split('/'), rooted) }
    }
}

fn join_parts(platform: Platform, parts: &Parts) -> String {
    let sep = platform.separator();
    let lead = if parts.rooted { sep.to_string() } else { String::new() };
    let body = parts.segments.join(&sep.to_string());
    let joined = format!("{}{lead}{body}", parts.prefix);
    if joined.is_empty() {
        ".".to_string()
    } else {
        joined
    }
}

/// Normalizes `value` for the given platform.
pub fn normalize(platform: Platform, value: &str) -> String {
    join_parts(platform, &split(platform, value))
}

/// For the given platform, joins the parts onto `base`, then normalizes.
pub fn join(platform: Platform, base: &str, parts: &[&str]) -> String {
    let sep = platform.separator();
    let mut full = base.to_string();
    for part in parts {
        if !full.is_empty() && !full.ends_with(sep) {
            full.push(sep);
        }
        full.push_str(part);
    }
    normalize(platform, &full)
}

/// The relative path between two paths for the given platform. Paths on different roots
/// (for example two drives) return the normalized target, which is absolute and
/// therefore rejected by callers that require a path below a root.
pub fn relative(platform: Platform, from: &str, to: &str) -> String {
    let a = split(platform, from);
    let b = split(platform, to);
    let same = |x: &str, y: &str| {
        if platform.is_windows() {
            x.eq_ignore_ascii_case(y)
        } else {
            x == y
        }
    };
    if !same(&a.prefix, &b.prefix) || a.rooted != b.rooted {
        return normalize(platform, to);
    }
    let common = a.segments.iter().zip(b.segments.iter()).take_while(|(x, y)| same(x.as_str(), y.as_str())).count();
    let mut parts: Vec<String> = vec!["..".to_string(); a.segments.len() - common];
    parts.extend(b.segments[common..].iter().cloned());
    parts.join(&platform.separator().to_string())
}
