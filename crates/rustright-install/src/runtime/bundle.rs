//! The macOS broker bundle: its `Info.plist`, its layout check and the unsigned skeleton an operator signs.

use super::*;

/// The bundle's `Info.plist`: a background-only application with the stable identifier.
pub fn render_info_plist(version: &str) -> String {
    format!(
        "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n\
<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n\
<plist version=\"1.0\">\n<dict>\n\
\t<key>CFBundleIdentifier</key>\n\t<string>{BROKER_BUNDLE_ID}</string>\n\
\t<key>CFBundleName</key>\n\t<string>RustRight Broker</string>\n\
\t<key>CFBundleExecutable</key>\n\t<string>{BROKER_STEM}</string>\n\
\t<key>CFBundlePackageType</key>\n\t<string>APPL</string>\n\
\t<key>CFBundleVersion</key>\n\t<string>{v}</string>\n\
\t<key>CFBundleShortVersionString</key>\n\t<string>{v}</string>\n\
\t<key>LSUIElement</key>\n\t<true/>\n\
\t<key>LSBackgroundOnly</key>\n\t<true/>\n\
</dict>\n</plist>\n",
        v = version.replace('&', "&amp;").replace('<', "&lt;").replace('>', "&gt;"),
    )
}

/// The `<string>` value following `<key>key</key>` in a plist, if any.
pub fn plist_string_value(text: &str, key: &str) -> Option<String> {
    let after = &text[text.find(&format!("<key>{key}</key>"))? + key.len() + 11..];
    let start = after.find("<string>")? + 8;
    // The value must be the next element, not a later key's.
    if after[..start - 8].contains("<key>") {
        return None;
    }
    let end = after[start..].find("</string>")?;
    Some(after[start..start + end].to_owned())
}

/// Checks an unpacked `.app` is the broker bundle: identifier, executable name and the executable
/// itself. Signature checks are separate (`require_developer_id_bundle`).
pub fn check_bundle_layout(bundle: &Path) -> RkResult<PathBuf> {
    let metadata = fs::symlink_metadata(bundle).map_err(io_error)?;
    if !metadata.is_dir() {
        return Err(RkError::new(format!("broker bundle must be a real directory: {}", bundle.display())));
    }
    let info = fs::read_to_string(bundle.join("Contents/Info.plist")).map_err(|error| RkError::new(format!("broker bundle Info.plist is unreadable: {error}")))?;
    if plist_string_value(&info, "CFBundleIdentifier").as_deref() != Some(BROKER_BUNDLE_ID) {
        return Err(RkError::new(format!("broker bundle CFBundleIdentifier must be {BROKER_BUNDLE_ID}")));
    }
    if plist_string_value(&info, "CFBundleExecutable").as_deref() != Some(BROKER_STEM) {
        return Err(RkError::new(format!("broker bundle CFBundleExecutable must be {BROKER_STEM}")));
    }
    Ok(bundle.join(BUNDLE_EXECUTABLE_REL))
}

/// Writes an unsigned `RustRight Broker.app` skeleton at `out` (which must not exist) around
/// `broker_binary`, for the operator to sign with the RightKit signing agent.
pub fn write_bundle_skeleton(out: &Path, broker_binary: &Path, version: &str) -> RkResult<()> {
    if !is_safe_identifier(version) {
        return Err(RkError::new("bundle version must be a safe immutable identifier"));
    }
    let executable_dir = out.join("Contents/MacOS");
    fs::create_dir_all(&executable_dir).map_err(io_error)?;
    fs::write(out.join("Contents/Info.plist"), render_info_plist(version)).map_err(io_error)?;
    let target = out.join(BUNDLE_EXECUTABLE_REL);
    fs::copy(broker_binary, &target).map_err(io_error)?;
    set_mode(&target, 0o755).map_err(io_error)
}
