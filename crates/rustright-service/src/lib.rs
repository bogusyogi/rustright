//! Service-level pieces of the RustRight broker: the NDJSON lifecycle log,
//! Unix endpoint hardening, the shared temp sweep, the load-aware data-root
//! gate, the heartbeat and the watchdog.

pub mod cutover;
pub mod data_root;
pub mod handover;
pub mod leftovers;
pub mod logger;
pub mod retention;
#[cfg(unix)]
pub mod socket;
pub mod sweep;
pub mod time;
pub mod watchdog;
#[cfg(any(windows, test))]
pub mod watchdog_pipe;

use rustright_core::{RkError, RkResult};
use serde_json::Value;
use std::sync::Mutex;

pub use logger::ThinLogger;

/// Destination for typed lifecycle events. Each event is a JSON object with a
/// string `type` field, written as one NDJSON line by file-backed sinks.
pub trait EventSink: Send + Sync {
    fn emit(&self, event: Value) -> RkResult<()>;
}

/// In-memory sink for tests and embedding.
#[derive(Debug, Default)]
pub struct MemorySink {
    events: Mutex<Vec<Value>>,
}

impl MemorySink {
    pub fn events(&self) -> Vec<Value> {
        lock(&self.events).clone()
    }

    pub fn count_type(&self, kind: &str) -> usize {
        lock(&self.events).iter().filter(|event| event["type"] == kind).count()
    }
}

impl EventSink for MemorySink {
    fn emit(&self, event: Value) -> RkResult<()> {
        lock(&self.events).push(event);
        Ok(())
    }
}

pub(crate) use rustright_core::lock;

pub(crate) fn io_error(error: std::io::Error) -> RkError {
    RkError::new(error.to_string())
}
