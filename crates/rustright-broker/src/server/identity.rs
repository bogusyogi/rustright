//! Runtime identity read by the broker entry: the `runtime-manifest.json` read and its normalisation.

use rustright_core::{RkError, RkResult};
use rustright_protocol::{RuntimeIdentity, SOURCE_RUNTIME_IDENTITY};
use serde_json::Value;
use std::path::Path;

/// Validates a JSON runtime identity. Every invalid shape yields its own message.
pub(crate) fn identity_from_value(value: &Value) -> RkResult<RuntimeIdentity> {
    let field = |key: &str| value.get(key).and_then(Value::as_str).unwrap_or("");
    RuntimeIdentity::new(field("schema"), field("version"), field("clientDigest"), field("brokerDigest"))
}

/// Reads the manifest at `path`. A missing file means an unpackaged source
/// checkout and yields [`SOURCE_RUNTIME_IDENTITY`]. Any other failure is an error.
pub fn load_runtime_identity(path: &Path) -> RkResult<RuntimeIdentity> {
    match std::fs::read_to_string(path) {
        Ok(text) => {
            let value: Value = serde_json::from_str(&text).map_err(|error| RkError::new(format!("invalid runtime manifest {}: {error}", path.display())))?;
            identity_from_value(&value)
        }
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok((*SOURCE_RUNTIME_IDENTITY).clone()),
        Err(error) => Err(RkError::new(format!("cannot read runtime manifest {}: {error}", path.display()))),
    }
}
