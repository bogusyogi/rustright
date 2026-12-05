//! Wire protocol for the RustRight build-control broker.
//!
//! Holds the protocol constant, runtime identity, cargo `-j` argv parsing, request shapes
//! and NDJSON framing. The JSON field names here are the wire field names.

pub mod argv;
pub mod attestation;
pub mod codec;
pub mod contract_jobs;
pub mod identity;
pub mod request;
pub mod response;

pub use argv::{parse_cargo_jobs_argv, redact_credential_argv, resolve_effective_jobs, EffectiveJobs, JobsValue};
pub use codec::{read_request, read_request_line, write_event_line, CodecError};
pub use identity::{RuntimeIdentity, RUNTIME_MANIFEST_SCHEMA, SOURCE_RUNTIME_IDENTITY};
pub use request::*;
pub use response::*;

use rustright_core::RkError;

/// Protocol identifier carried in every request envelope (`BUILD_CONTROL_PROTOCOL`).
pub const BUILD_CONTROL_PROTOCOL: &str = "rustright.build-control.client.v2";

/// The protocol identifier a RightKit client still sends; read so that its requests keep working.
// legacy RightKit spelling: removed by task L-1
const LEGACY_BUILD_CONTROL_PROTOCOL: &str = "rightkit.build-control.client.v2";

/// The spelling every installed broker reads, before the rename and after it. The installer sends it, because the broker
/// it drains, probes or rolls back to may predate the rename and refuses `BUILD_CONTROL_PROTOCOL`.
// legacy RightKit spelling: removed by task L-1
pub const INSTALLED_BROKER_PROTOCOL: &str = LEGACY_BUILD_CONTROL_PROTOCOL;

/// Largest request line the broker accepts (`maxRequestBytes`, 1 MiB), the terminating newline included: a body of `MAX_REQUEST_BYTES - 1` bytes
/// is the longest accepted. A client refuses to write a longer line (GB-53).
pub const MAX_REQUEST_BYTES: usize = 1024 * 1024;

/// Largest response line a client accepts (`MAX_BROKER_LINE_BYTES`, 1 MiB), the terminating newline included, the same unit as
/// [`MAX_REQUEST_BYTES`]. The broker never sends a longer line: it sends a typed over-cap event or result in its place (GB-53).
pub const MAX_BROKER_LINE_BYTES: usize = 1024 * 1024;

/// Event `type` the broker sends in place of a non-terminal event whose line would exceed [`MAX_BROKER_LINE_BYTES`]: `{type, for, bytes, limit}`.
pub const FRAME_OVER_CAP: &str = "FRAME_OVER_CAP";

/// Code of the `FAILED` result the broker sends in place of a terminal `RESULT` whose line would exceed [`MAX_BROKER_LINE_BYTES`].
pub const RESPONSE_OVER_CAP: &str = "RK_RESPONSE_OVER_CAP";

/// Code of the `RESULT REJECTED` the broker sends and then closes when it already serves its connection cap; the client may retry.
pub const BROKER_BUSY: &str = "RK_BROKER_BUSY";

/// Code of the `RESULT REJECTED` the broker sends when a connection sent no complete request line in time.
pub const REQUEST_TIMEOUT: &str = "RK_REQUEST_TIMEOUT";

/// The request types addressed by a job id (or a one-time record ticket), which outlive a runtime change and so are served to a client that holds the
/// previous runtime's digest (it is reattaching after a cutover): their envelope keeps protocol and identity-shape validation, the service authorizes the
/// recorded job, and the digest is not compared. Everything else (new work, pause, privileged control) needs the exact runtime. One list, used by the
/// service and by the front gate, so the two layers cannot disagree (GB-75).
pub const BY_ID_REQUEST_TYPES: &[&str] = &["WATCH", "STATUS", "CANCEL"];

/// Whether a request of this wire `type` is addressed by job id.
pub fn is_by_id_request(kind: Option<&str>) -> bool {
    kind.is_some_and(|kind| BY_ID_REQUEST_TYPES.contains(&kind))
}

/// Reject an envelope whose `protocol` is not the v2 constant (the legacy spelling is accepted too).
pub fn check_protocol(protocol: &str) -> Result<(), RkError> {
    if protocol == BUILD_CONTROL_PROTOCOL || protocol == LEGACY_BUILD_CONTROL_PROTOCOL {
        Ok(())
    } else {
        Err(RkError::new("RustRight build-control v2 protocol is required"))
    }
}
