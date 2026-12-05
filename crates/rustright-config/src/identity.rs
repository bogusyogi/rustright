//! The service identity: launchd label, Windows task and pipe, bundle id, and the names the
//! "rightkit" generation used. Adrian, 2026-10-17: RustRight is the proper name (issue #91).
//!
//! Every installer, CLI and broker default reads these constants, so a name lives in one place. The
//! legacy names exist only so the cutover can find and migrate a host that still runs under them.

use crate::paths::{join, Platform};

/// macOS launchd label of the broker.
pub const LAUNCHD_LABEL: &str = "dev.rustright.broker";
/// Windows scheduled task that starts the broker.
pub const WINDOWS_TASK_NAME: &str = "RustRightBroker";
/// Windows named pipe the broker listens on.
pub const WINDOWS_PIPE: &str = r"\\.\pipe\rustright-broker";
/// Scheduled-task author and the label that macOS notifications and plans use for the product.
pub const PRODUCT_NAME: &str = "RustRight";
/// The signed bundle's identifier. It is NOT renamed with the rest: macOS privacy (TCC) grants,
/// such as Removable Volumes, are keyed to the bundle identifier, and Adrian has already granted
/// this one. Changing it would discard the grant and prompt again.
pub const BUNDLE_ID: &str = "dev.rightkit.rustright-broker";

/// The one canonical code-signing identity every broker form must carry (RA-11). The installer (`rustright-install` `runtime.rs`) compares a candidate's
/// whole designated requirement against these values, and the signing script (`tools/install/mac-local-stage.sh`) reads
/// them from `rustright-install expected-identity`, which prints [`signing::report`]. No other file may carry its own copy of the team, an identifier
/// or a requirement. Enrollment (the certificate and its keys) is NOT changed here: this module only names what the enrolled identity looks like.
pub mod signing {
    /// The Apple Developer Team Identifier of the one enrolled Developer ID identity that signs every broker build.
    pub const TEAM_ID: &str = "6KLGD3LLKF";
    /// Code-signing identifier of the bare `rustright-broker` executable (labs, `--broker-binary`).
    pub const BARE_IDENTIFIER: &str = "rustright-broker";
    /// Code-signing identifier of the `RustRight Broker.app` bundle: the bundle identifier ([`super::BUNDLE_ID`]), never renamed.
    pub const BUNDLE_IDENTIFIER: &str = super::BUNDLE_ID;

    /// The canonical designated requirement of a signed object whose code-signing identifier is `identifier`, in requirement-language source form (what
    /// `codesign -R=<text>` accepts). `codesign -d -r-` prints the same requirement with each `exists` as `/* exists */`.
    pub fn designated_requirement(identifier: &str) -> String {
        format!(
            "identifier \"{identifier}\" and anchor apple generic and certificate 1[field.1.2.840.113635.100.6.2.6] exists and certificate leaf[field.1.2.840.113635.100.6.1.13] exists and certificate leaf[subject.OU] = \"{TEAM_ID}\""
        )
    }

    /// Machine-readable expected identity, one `key=value` per line (a value may itself contain `=`; split at the first one). The keys are `team`,
    /// `broker.identifier`, `broker.requirement`, `bundle.identifier` and `bundle.requirement`.
    pub fn report() -> String {
        format!(
            "team={TEAM_ID}\nbroker.identifier={BARE_IDENTIFIER}\nbroker.requirement={}\nbundle.identifier={BUNDLE_IDENTIFIER}\nbundle.requirement={}\n",
            designated_requirement(BARE_IDENTIFIER),
            designated_requirement(BUNDLE_IDENTIFIER)
        )
    }
}

/// Environment variable that overrides the runtime root.
pub const RUNTIME_ROOT_ENV: &str = "RUSTRIGHT_RUNTIME_ROOT";

/// The runtime root: the directory that holds the live `runtime/` (`RustRight Broker.app` on macOS) and its
/// siblings `runtime.next` and `runtime.previous`. It sits at its FINAL RustRight path and is independent of the
/// control root, so the path macOS keys its Removable Volumes grant to never changes again, whichever way the
/// control and data roots are later renamed. `None` where there is no fixed default (other platforms, or an
/// unknown home): the control root then holds the runtime directories, as it always did.
///
/// - macOS: `~/Library/Application Support/RustRight`
/// - Windows: `%LOCALAPPDATA%\RustRight` (`local_app_data`, else `<home>\AppData\Local`): the installed broker lives on the internal
///   drive like every app, and build data stays on `D:` (Adrian, 2026-11-02, rustright#54)
pub fn default_runtime_root(platform: Platform, home: &str, local_app_data: Option<&str>) -> Option<String> {
    match platform {
        Platform::Darwin if !home.is_empty() => Some(join(platform, home, &["Library", "Application Support", "RustRight"])),
        Platform::Windows => Some(join(platform, &windows_local_app_data(platform, home, local_app_data), &["RustRight"])),
        _ => None,
    }
}

/// `%LOCALAPPDATA%` as the process names it (`local_app_data`, ignored when empty), else `<home>\AppData\Local`. The base of the Windows
/// control root (`<base>\RightKit\build-control`) and of the Windows runtime root (`<base>\RustRight`).
pub fn windows_local_app_data(platform: Platform, home: &str, local_app_data: Option<&str>) -> String {
    local_app_data.filter(|value| !value.is_empty()).map(str::to_string).unwrap_or_else(|| join(platform, home, &["AppData", "Local"]))
}

/// The Windows control root of a host that names none: `<%LOCALAPPDATA%>\RustRight\build-control` (managed-roots contract; Adrian, 2026-11-04: the
/// broker's data is RustRight's, not RightKit's). A host that has not migrated keeps `<%LOCALAPPDATA%>\RightKit\build-control`
/// ([`legacy::windows_default_control_root`]).
pub fn windows_default_control_root(platform: Platform, home: &str, local_app_data: Option<&str>) -> String {
    join(platform, &windows_local_app_data(platform, home, local_app_data), &["RustRight", "build-control"])
}

/// `%LOCALAPPDATA%` from the process environment, `None` when unset or empty.
pub fn process_local_app_data() -> Option<String> {
    std::env::var("LOCALAPPDATA").ok().filter(|value| !value.is_empty())
}

/// The roots of the RustRight layout (managed-roots contract; Adrian, 2026-11-04): the broker's and the installer's data leave
/// `.rightkit-managed`. A host moves to them with `rustright-install cutover --migrate-managed-roots`, which renames the entries the broker and the
/// installer own (never RightKit's gate data) and leaves a forwarding link at `<legacy root>/agent-bin`. Root resolution defaults to them
/// (`managed_roots::RootsLayout::RustRight`) and falls back to the `legacy` ones on a host that has not migrated. Client root discovery tries both
/// (`managed_roots::managed_control_candidates`).
pub mod renamed {
    use super::*;

    /// `/Volumes/D/.rustright`, or `D:\.rustright` on Windows.
    pub fn data_root(platform: Platform) -> String {
        if platform.is_windows() {
            r"D:\.rustright".to_owned()
        } else {
            "/Volumes/D/.rustright".to_owned()
        }
    }

    /// `~/Library/Application Support/RustRight/build-control`, or the data root on Windows (the one-root layout; a host on the internal-drive
    /// layout of rustright#54 has [`super::windows_default_control_root`]).
    pub fn control_root(platform: Platform, home: &str) -> String {
        match platform {
            Platform::Darwin => join(platform, home, &["Library", "Application Support", "RustRight", "build-control"]),
            _ => data_root(platform),
        }
    }
}

/// The names the broker ran under before the rename.
pub mod legacy {
    use super::*;

    pub const LAUNCHD_LABEL: &str = "dev.rightkit.build-control-managed";
    pub const WINDOWS_TASK_NAME: &str = "RightKitManagedAgentBroker";
    pub const WINDOWS_PIPE: &str = r"\\.\pipe\rightkit-build-control";
    /// Where a Windows host not yet migrated to the internal-drive layout (rustright#54) keeps its runtime root.
    pub const WINDOWS_RUNTIME_ROOT: &str = r"D:\.rustright";

    /// The old data root: `/Volumes/D/.rightkit-managed`, or `D:\.rightkit-managed` on Windows.
    pub fn data_root(platform: Platform) -> String {
        if platform.is_windows() {
            r"D:\.rightkit-managed".to_owned()
        } else {
            "/Volumes/D/.rightkit-managed".to_owned()
        }
    }

    /// The old control root: the Mac internal-disk directory, or the data root on Windows.
    pub fn control_root(platform: Platform, home: &str) -> String {
        match platform {
            Platform::Darwin => join(platform, home, &["Library", "Application Support", "RightKit", "build-control"]),
            _ => data_root(platform),
        }
    }

    /// The old Windows control root of a host on the internal-drive layout (rustright#54, before the managed-roots migration):
    /// `<%LOCALAPPDATA%>\RightKit\build-control`.
    pub fn windows_default_control_root(platform: Platform, home: &str, local_app_data: Option<&str>) -> String {
        join(platform, &windows_local_app_data(platform, home, local_app_data), &["RightKit", "build-control"])
    }
}
