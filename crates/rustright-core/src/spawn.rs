//! Rules every child RustRight starts follows, whichever crate starts it.

use std::process::Command;

/// Starts `command` without a console window on Windows (BR11: no job or broker child shows one). A no-op elsewhere.
pub fn windowless(command: &mut Command) -> &mut Command {
    #[cfg(windows)]
    {
        use std::os::windows::process::CommandExt;
        const CREATE_NO_WINDOW: u32 = 0x0800_0000;
        command.creation_flags(CREATE_NO_WINDOW);
    }
    command
}

#[cfg(test)]
mod tests {
    use std::path::Path;

    fn visit_rs(dir: &Path, out: &mut Vec<std::path::PathBuf>) {
        if let Ok(entries) = std::fs::read_dir(dir) {
            for entry in entries.flatten() {
                let path = entry.path();
                if path.is_dir() {
                    visit_rs(&path, out);
                } else if path.extension().and_then(|e| e.to_str()) == Some("rs") {
                    out.push(path);
                }
            }
        }
    }

    #[test]
    fn no_windows_reachable_command_without_windowless_guard() {
        let crates_dir = Path::new(env!("CARGO_MANIFEST_DIR")).parent().expect("crates dir");
        let mut files = Vec::new();
        for crate_entry in std::fs::read_dir(crates_dir).into_iter().flatten().flatten() {
            let src = crate_entry.path().join("src");
            if src.is_dir() {
                visit_rs(&src, &mut files);
            }
        }
        let mut unguarded = Vec::new();
        for file in files {
            if file.ends_with("spawn.rs") {
                continue;
            }
            let text = std::fs::read_to_string(&file).expect("read rust source");
            let lines: Vec<&str> = text.lines().collect();
            for (idx, line) in lines.iter().enumerate() {
                if !line.contains("Command::new(") || line.contains("OwnedCommand::new(") {
                    continue;
                }
                if ["/bin/sh", "/bin/ps", "/bin/sleep", "/bin/hostname", "\"ps\"", "\"kill\"", "\"pgrep\"", "\"xcrun\""].iter().any(|p| line.contains(p)) {
                    continue;
                }
                let lo = idx.saturating_sub(3);
                let hi = (idx + 12).min(lines.len());
                let window = lines[lo..hi].join("\n");
                if !(window.contains("windowless") || window.contains("CREATE_NO_WINDOW") || window.contains("creation_flags")) {
                    unguarded.push(format!("{}:{}: {}", file.display(), idx + 1, line.trim()));
                }
            }
        }
        assert!(unguarded.is_empty(), "unguarded Command::new sites found:\n{}", unguarded.join("\n"));
    }
}
