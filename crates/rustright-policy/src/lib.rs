//! Policy for the RustRight broker: request and argv validation, environment
//! sanitisation, Cargo-config screening, command classification, immutable tool
//! registry, toolchain inspection, input-closure snapshots and cargo freshness.

pub mod adapter;
pub mod build_rules;
pub mod cargo_argv;
pub mod cargo_config;
pub mod cargo_freshness;
pub mod cargo_offline;
pub mod command_policy;
pub mod compiler;
pub mod cross_target;
pub mod environment;
pub mod error;
pub mod git_seal;
pub mod gitconfig;
pub mod input_boundary;
pub mod input_closure;
pub mod local_build;
pub mod local_development;
pub mod native_adapters;
pub mod ndk;
pub mod no_follow_walk;
pub mod paths;
pub mod repository;
pub mod request;
pub mod roots;
pub mod test_env;
pub mod tool_registry;
pub mod toolchain;
pub mod workspace_scan;

pub use cargo_argv::{every_failure_cargo_argv, normalize_cargo_target_argv, validate_managed_rustup_invocation};
pub use command_policy::{cargo_allows_index_refresh, compile_class, CommandClassification, ExternalCommand, Lane, ThinCommandPolicy, WorkspaceAccess};
pub use compiler::normalize_compiler_output_argv;
pub use environment::{
    capture_delegated_compiler_environment, capture_managed_request_environment, capture_managed_rust_environment, inject_broker_environment, normalize_delegated_compiler_environment,
    normalize_request_environment, validate_managed_rust_environment, Environment,
};
pub use error::{PolicyError, PolicyResult};
pub use request::{normalize_build_request, normalize_managed_agent_request, BuildRequest, BuildRequestInput, Profile};
pub use roots::{external_roots, ExternalRootInput, ExternalRoots};
pub use tool_registry::{immutable_tool_root, ImmutableToolRegistry, ToolChangedError, ToolInput, ToolRegistryError};
pub use workspace_scan::{scan_workspace_for_unmanaged_output_receipt, scan_workspace_for_unmanaged_outputs, ScanOptions, WorkspaceReceipt};
