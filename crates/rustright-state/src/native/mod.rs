//! Native build caches and their state pins.
//!
//! The crate spawns no processes. Running tools, probing liveness and reading the Windows
//! toolchain go through [`NativeHost`], which the broker supplies. Producer exclusion is held by
//! the operating system (see `lock.rs`), so no elapsed-time rule can revoke a live producer.

mod host;
mod lock;
mod openssl;
mod recipe;
mod references;
mod toolchain;

pub use host::{NativeHost, Output, RunRequest};
pub use openssl::{NativeGc, NativeOpenSslCache, PrepareRequest, Prepared, Status, DEFAULT_LOCK_WAIT_MS, OPENSSL_OPT_OUT_ENV};
pub use recipe::{
    derive_key, derive_key_for, detect_openssl, detect_sqlcipher_candidate, find_overrides, injection_environment, lock_package_source, metadata_needs_system_sqlcipher, parse_metadata_selection,
    render_helper_crate, sqlcipher_pinned_package, Derived, Detection, Env, Inputs, Msvc, Nasm, Package, Perl, Selection, SourceRef, Toolchain, Trigger, CRATES_IO_REGISTRY_SOURCE,
    OPENSSL_RECIPE_VERSION, REQUIRED_LIBS, SQLCIPHER_OPENSSL_SRC_CHECKSUM, SQLCIPHER_OPENSSL_SRC_VERSION,
};
