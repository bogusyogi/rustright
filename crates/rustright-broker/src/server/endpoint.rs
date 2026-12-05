//! Tasks serving this broker's endpoint for its lifetime.

use tokio::task::JoinHandle;

/// The listener & health writer. Neither is transferred to another broker.
pub(crate) struct EndpointHandle {
    accept: JoinHandle<()>,
    health: JoinHandle<()>,
}

impl EndpointHandle {
    pub(crate) fn new(accept: JoinHandle<()>, health: JoinHandle<()>) -> Self {
        Self { accept, health }
    }

    pub(crate) fn stop(&self) {
        self.accept.abort();
        self.health.abort();
    }
}
