//! Broker configuration and host layout for RustRight.

pub mod config;
pub mod host_sizing;
pub mod identity;
pub mod managed_roots;
pub mod paths;
pub mod storage_root;
pub mod volume_discovery;

pub use config::{
    assert_no_tool_loss, load_broker_config, preserve_operator_tuned_config, strip_bom, validate_broker_config, Admission, BrokerConfig, BuildBudget, ConsumeEnrollment, ConsumeSection,
    IncrementalTrim, Limits, TrustedEntry, REMOVED_KEYS, RENAMED_KEYS, WORKSPACE_DISCOVERY_TIMEOUT_MS,
};
pub use host_sizing::{derive_host_sizing, HostSizing, SizingInput};
pub use managed_roots::{detect_layout, discover_broker_socket, resolve_managed_roots, ManagedRoots, RootOptions, RootsLayout};
pub use paths::Platform;
pub use storage_root::{managed_storage_root, StorageMode, StorageRootQuery};
pub use volume_discovery::{discover_managed_volume, ManagedVolume, Statfs, VolumeSystem};
