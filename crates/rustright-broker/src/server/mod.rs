//! The server and the broker entry. Generic over [`Dispatch`](crate::Dispatch): the job service and the data-root
//! gate both plug in there.
//!
//! - `connection`: one request per connection, bounded output, disconnect signal.
//! - `framing`: the first-line reader and the `RESULT REJECTED` wire shape.
//! - `listener`: Unix socket accept loop, or the Windows named pipe.
//! - `gate`: the data-root gate (`DataRootService`) as a `Dispatch`.
//! - `broker`: config, identity, roots, `LISTENING`, heartbeat, stop.

mod broker;
mod connection;
mod endpoint;
mod framing;
mod gate;
mod health;
mod identity;
mod listener;
pub mod pause_store;
mod pipe_security;

pub use broker::{run_broker, run_loaded, termination_signal, BrokerOptions, LifecycleSink, CONFIG_ENV, RUNTIME_MANIFEST_FILE};
pub use connection::{serve_connection, DEFAULT_MAX_PENDING_BYTES, DEFAULT_MAX_REQUEST_BYTES, FIRST_LINE_TIMEOUT, MAX_CONNECTIONS};
pub use gate::DataRootGate;
pub use health::{read_health, HealthReadError, HEALTH_FILE, HEALTH_SCHEMA_VERSION};
pub use identity::load_runtime_identity;
