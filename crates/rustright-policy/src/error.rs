//! Policy errors. Plain errors (no `code`) report argument validation and coded
//! errors report policy decisions. `node_code` keeps the exact code string so
//! conformance can compare it.

use rustright_core::{ErrorCode, RkError};

pub const RK_UNKNOWN_COMMAND: &str = "RK_UNKNOWN_COMMAND";
pub const RK_COMMAND_DENIED: &str = "RK_COMMAND_DENIED";
pub const RK_GITHUB_ACTIONS_ONLY: &str = "RK_GITHUB_ACTIONS_ONLY";
pub const RK_EXECUTION_POLICY_INVALID: &str = "RK_EXECUTION_POLICY_INVALID";
pub const RK_EXECUTION_POLICY_MISSING: &str = "RK_EXECUTION_POLICY_MISSING";
pub const RK_INPUT_PATH_INVALID: &str = "RK_INPUT_PATH_INVALID";
pub const RK_INPUTS_MUTATED: &str = "RK_INPUTS_MUTATED";
pub const RK_INPUTS_UNVERIFIED: &str = "RK_INPUTS_UNVERIFIED";
pub const RK_CARGO_CONFIG_INVALID: &str = "RK_CARGO_CONFIG_INVALID";
pub const RK_CARGO_CONFIG_UNSUPPORTED: &str = "RK_CARGO_CONFIG_UNSUPPORTED";
/// A managed request tried to redirect a cache, build, toolchain, temp or tool path (by argument or environment).
pub const RK_REDIRECT_REFUSED: &str = "RK_REDIRECT_REFUSED";
pub const RK_TARGET_STD_UNAVAILABLE: &str = "RK_TARGET_STD_UNAVAILABLE";
pub const RK_TOOLCHAIN_IDENTITY_UNAVAILABLE: &str = "RK_TOOLCHAIN_IDENTITY_UNAVAILABLE";
pub const RK_TOOLCHAIN_IDENTITY_MISMATCH: &str = "RK_TOOLCHAIN_IDENTITY_MISMATCH";
pub const RK_TARGET_INVENTORY_UNAVAILABLE: &str = "RK_TARGET_INVENTORY_UNAVAILABLE";
/// `cargo clean` on a managed workspace: every app's warm target is reclaimed by its own per-app eviction instead (BR28).
pub const RR_CLEAN_REFUSED: &str = "RR_CLEAN_REFUSED";
pub const TOOL_CHANGED: &str = "TOOL_CHANGED";

/// A policy-layer error. `node_code == None` marks an error with no `code`.
#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
#[error("{message}")]
pub struct PolicyError {
    pub node_code: Option<&'static str>,
    pub message: String,
}

pub type PolicyResult<T> = Result<T, PolicyError>;

impl PolicyError {
    /// Error without a `code`.
    pub fn plain(message: impl Into<String>) -> Self {
        Self { node_code: None, message: message.into() }
    }

    /// Error carrying a specific `code`.
    pub fn coded(code: &'static str, message: impl Into<String>) -> Self {
        Self { node_code: Some(code), message: message.into() }
    }
}

/// Wire conversion: the exact code travels unchanged.
impl From<PolicyError> for RkError {
    fn from(error: PolicyError) -> RkError {
        RkError { code: error.node_code.map(ErrorCode::new), message: error.message }
    }
}
