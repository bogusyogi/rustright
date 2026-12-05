//! The two broker entries of a host (BROKER-CONTRACT interface item 22).
//!
//! A service manager runs one process per entry, and starting a new broker under the running one's entry would stop the old broker with its finishing
//! jobs. Each host therefore has two broker entries that alternate between cutovers: launchd `dev.rustright.broker` and `dev.rustright.broker.b` on
//! the Mac, scheduled tasks `RustRightBroker` and `RustRightBrokerB` on Windows. The runtime manifest (`runtime-manifest.json`, `liveEntry`) records
//! which one the live runtime runs under. A manifest without it (a host that has never handed over) runs under the first.
//!
//! Everything that needs the entry reads it from here: the cutover (which entry the candidate starts under), the readback, the watchdog, and the
//! verify scripts (through `rustright-install live-entry`).

use crate::runtime::{read_manifest, LIVE_DIR};
use rustright_config::Platform;
use std::path::{Path, PathBuf};

/// Appended to the first entry's launchd label.
pub const MAC_SECOND_SUFFIX: &str = ".b";
/// Appended to the first entry's scheduled task name.
pub const WINDOWS_SECOND_SUFFIX: &str = "B";

fn second_suffix(platform: Platform) -> &'static str {
    if platform == Platform::Windows {
        WINDOWS_SECOND_SUFFIX
    } else {
        MAC_SECOND_SUFFIX
    }
}

/// The two entries of one host: the first (`dev.rustright.broker`, `RustRightBroker`) and the second (`.b`, `B`).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct EntryPair {
    first: String,
    second: String,
}

impl EntryPair {
    /// The pair `name` belongs to. `name` is either entry: a request that names the second entry names the same pair as one that names the first.
    pub fn new(platform: Platform, name: &str) -> Self {
        let suffix = second_suffix(platform);
        let base = name.strip_suffix(suffix).filter(|base| !base.is_empty()).unwrap_or(name);
        Self { first: base.to_owned(), second: format!("{base}{suffix}") }
    }

    pub fn first(&self) -> &str {
        &self.first
    }

    pub fn second(&self) -> &str {
        &self.second
    }

    /// Whether `name` is one of the pair.
    pub fn contains(&self, name: &str) -> bool {
        name == self.first || name == self.second
    }

    /// The entry the live runtime runs under: the one its manifest names, when that is one of this pair; otherwise the first.
    pub fn live(&self, manifest_entry: Option<&str>) -> &str {
        match manifest_entry {
            Some(entry) if entry == self.second => &self.second,
            _ => &self.first,
        }
    }

    /// The entry a candidate starts under when `live` is running: the other one.
    pub fn other(&self, live: &str) -> &str {
        if live == self.second {
            &self.first
        } else {
            &self.second
        }
    }
}

/// The LaunchAgent plist of `label`, beside `plist` (`<LaunchAgents>/<label>.plist`).
pub fn plist_for(plist: &Path, label: &str) -> PathBuf {
    plist.with_file_name(format!("{label}.plist"))
}

/// The entry the live runtime under `runtime_root` names in its manifest, or `None` when there is no readable manifest or it names none.
pub fn live_entry_of(runtime_root: &Path) -> Option<String> {
    read_manifest(&runtime_root.join(LIVE_DIR)).ok().and_then(|manifest| manifest.live_entry)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_pair_is_the_same_whichever_entry_names_it() {
        let mac = EntryPair::new(Platform::Darwin, "dev.rustright.broker");
        assert_eq!((mac.first(), mac.second()), ("dev.rustright.broker", "dev.rustright.broker.b"));
        assert_eq!(EntryPair::new(Platform::Darwin, "dev.rustright.broker.b"), mac);
        let windows = EntryPair::new(Platform::Windows, "RustRightBroker");
        assert_eq!((windows.first(), windows.second()), ("RustRightBroker", "RustRightBrokerB"));
        assert_eq!(EntryPair::new(Platform::Windows, "RustRightBrokerB"), windows);
    }

    #[test]
    fn a_manifest_that_names_no_entry_runs_under_the_first_and_the_other_alternates() {
        let pair = EntryPair::new(Platform::Windows, "RustRightBroker");
        assert_eq!(pair.live(None), "RustRightBroker");
        assert_eq!(pair.live(Some("somebody-else")), "RustRightBroker", "an entry that is not of this pair is not read as the live one");
        assert_eq!(pair.live(Some("RustRightBrokerB")), "RustRightBrokerB");
        assert_eq!(pair.other("RustRightBroker"), "RustRightBrokerB");
        assert_eq!(pair.other("RustRightBrokerB"), "RustRightBroker");
        assert!(pair.contains("RustRightBrokerB") && !pair.contains("RustRightBrokerC"));
    }

    #[test]
    fn the_second_plist_sits_beside_the_first() {
        assert_eq!(plist_for(Path::new("/Users/a/Library/LaunchAgents/dev.rustright.broker.plist"), "dev.rustright.broker.b"), Path::new("/Users/a/Library/LaunchAgents/dev.rustright.broker.b.plist"));
    }
}
