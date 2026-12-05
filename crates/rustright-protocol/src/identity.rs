//! Runtime identity: the immutable client and broker digests every v2 message
//! carries.

use rustright_core::RkError;
use serde::{Deserialize, Serialize};
use std::sync::LazyLock;

/// Schema string of a v2 runtime identity (`RUNTIME_MANIFEST_SCHEMA`).
pub const RUNTIME_MANIFEST_SCHEMA: &str = "rustright.build-control.runtime.v2";

/// The schema a RightKit client still sends; read and normalised to `RUNTIME_MANIFEST_SCHEMA`.
// legacy RightKit spelling: removed by task L-1
const LEGACY_RUNTIME_MANIFEST_SCHEMA: &str = "rightkit.build-control.runtime.v2";

// These seeds are hashed into the source digests that are pinned, so they are wire identity, not names. Renaming
// them changes every digest and needs the root migration (#91).
const CLIENT_SOURCE_SEED: &str = "rightkit-build-control-clients-source-v2";
const BROKER_SOURCE_SEED: &str = "rightkit-build-control-broker-source-v2";
const IDENTITY_REQUIRED: &str = "immutable RustRight runtime v2 identity is required";
const DIGEST_MISMATCH: &str = "RustRight client/broker runtime digest mismatch";

/// A validated v2 runtime identity. Both construction and deserialisation
/// reject anything `normalizeRuntimeIdentity` rejects.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", try_from = "RawRuntimeIdentity")]
pub struct RuntimeIdentity {
    pub schema: String,
    pub version: String,
    pub client_digest: String,
    pub broker_digest: String,
}

/// Unvalidated wire form; converted with [`RuntimeIdentity::new`].
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct RawRuntimeIdentity {
    schema: Option<String>,
    version: Option<String>,
    client_digest: Option<String>,
    broker_digest: Option<String>,
}

impl RuntimeIdentity {
    /// Validate the four fields. The schema must be the v2 runtime schema (the legacy spelling is read and stored as
    /// `RUNTIME_MANIFEST_SCHEMA`), the version non-empty, and both digests lowercase 64-character hex.
    pub fn new(schema: &str, version: &str, client_digest: &str, broker_digest: &str) -> Result<Self, RkError> {
        let schema_ok = schema == RUNTIME_MANIFEST_SCHEMA || schema == LEGACY_RUNTIME_MANIFEST_SCHEMA;
        if !schema_ok || version.is_empty() || !is_digest(client_digest) || !is_digest(broker_digest) {
            return Err(RkError::new(IDENTITY_REQUIRED));
        }
        Ok(Self { schema: RUNTIME_MANIFEST_SCHEMA.to_owned(), version: version.to_owned(), client_digest: client_digest.to_owned(), broker_digest: broker_digest.to_owned() })
    }

    /// This identity as the installer sends it (`INSTALLED_BROKER_PROTOCOL`): the schema in the spelling every installed
    /// broker reads. A broker from before the rename refuses `RUNTIME_MANIFEST_SCHEMA` as a digest mismatch; a newer one
    /// reads either and stores `RUNTIME_MANIFEST_SCHEMA`.
    // legacy RightKit spelling: removed by task L-1
    pub fn for_installed_broker(&self) -> Self {
        Self { schema: LEGACY_RUNTIME_MANIFEST_SCHEMA.to_owned(), ..self.clone() }
    }

    /// The handshake check: the peer's version and both digests must equal ours.
    pub fn ensure_matches(&self, expected: &Self) -> Result<(), RkError> {
        if self.version == expected.version && self.client_digest == expected.client_digest && self.broker_digest == expected.broker_digest {
            Ok(())
        } else {
            Err(RkError::new(DIGEST_MISMATCH))
        }
    }
}

impl TryFrom<RawRuntimeIdentity> for RuntimeIdentity {
    type Error = RkError;

    fn try_from(raw: RawRuntimeIdentity) -> Result<Self, Self::Error> {
        Self::new(raw.schema.as_deref().unwrap_or(""), raw.version.as_deref().unwrap_or(""), raw.client_digest.as_deref().unwrap_or(""), raw.broker_digest.as_deref().unwrap_or(""))
    }
}

fn is_digest(value: &str) -> bool {
    value.len() == 64 && value.bytes().all(|byte| byte.is_ascii_digit() || (b'a'..=b'f').contains(&byte))
}

/// Identity of an unpackaged source checkout: version `source`, digests are
/// the SHA-256 of the fixed seed strings.
pub static SOURCE_RUNTIME_IDENTITY: LazyLock<RuntimeIdentity> = LazyLock::new(|| RuntimeIdentity {
    schema: RUNTIME_MANIFEST_SCHEMA.to_owned(),
    version: "source".to_owned(),
    client_digest: rustright_core::sha256_hex(CLIENT_SOURCE_SEED.as_bytes()),
    broker_digest: rustright_core::sha256_hex(BROKER_SOURCE_SEED.as_bytes()),
});
