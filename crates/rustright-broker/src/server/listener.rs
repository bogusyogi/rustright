//! Endpoint binding and the accept loop: Unix socket on POSIX, named pipe on
//! Windows. Windows code cannot be compiled on the development Mac; it follows
//! the `tokio::net::windows::named_pipe` API checked against tokio 1.53.

use super::connection::{reject_busy, serve_connection, MAX_CONNECTIONS};
use crate::Dispatch;
use rustright_core::{RkError, RkResult};
use std::sync::Arc;
use tokio::sync::{OwnedSemaphorePermit, Semaphore};
use tokio::task::JoinHandle;

/// A bound endpoint that has not yet started accepting.
pub(crate) enum Bound {
    #[cfg(unix)]
    Unix(tokio::net::UnixListener),
    #[cfg(windows)]
    Pipe { first: tokio::net::windows::named_pipe::NamedPipeServer, name: String },
}

/// Binds this broker's exclusive endpoint. Windows demands the first named-pipe instance.
pub(crate) fn bind(endpoint: &str) -> RkResult<Bound> {
    #[cfg(unix)]
    {
        let listener = tokio::net::UnixListener::bind(endpoint).map_err(|error| RkError::new(format!("cannot listen on {endpoint}: {error}")))?;
        Ok(Bound::Unix(listener))
    }
    #[cfg(windows)]
    {
        // Byte mode, PIPE_UNLIMITED_INSTANCES,
        // PIPE_REJECT_REMOTE_CLIENTS and first-instance on the first create. Security: the process default DACL
        // (as before) plus a Low-integrity mandatory label so Low-IL agents can connect (#93); see `pipe_security`.
        let first = super::pipe_security::create_pipe(endpoint, true).map_err(|error| RkError::new(format!("cannot listen on {endpoint}: {error}")))?;
        Ok(Bound::Pipe { first, name: endpoint.to_owned() })
    }
}

/// Serves `stream` while holding `permit`, or, with no permit (the broker is at its connection cap), answers `RK_BROKER_BUSY` and closes it.
/// Spawned, so the accept loop never waits on a client.
fn serve_or_reject<D: Dispatch, S>(dispatch: &Arc<D>, stream: S, permit: Option<OwnedSemaphorePermit>)
where
    S: tokio::io::AsyncRead + tokio::io::AsyncWrite + Send + Unpin + 'static,
{
    let dispatch = Arc::clone(dispatch);
    tokio::spawn(async move {
        match permit {
            Some(_permit) => serve_connection(dispatch, stream).await,
            None => reject_busy(stream).await,
        }
    });
}

/// Starts the accept loop. Each accepted client gets its own connection task.
/// Abort the returned handle to stop accepting. Existing connections keep
/// running until their dispatch finishes, when the listener closes.
pub(crate) fn spawn_accept_loop<D: Dispatch>(bound: Bound, dispatch: Arc<D>) -> JoinHandle<()> {
    let permits = Arc::new(Semaphore::new(MAX_CONNECTIONS));
    match bound {
        #[cfg(unix)]
        Bound::Unix(listener) => tokio::spawn(accept_unix(listener, dispatch, permits)),
        #[cfg(windows)]
        Bound::Pipe { first, name } => tokio::spawn(accept_pipes(name, first, dispatch, permits)),
    }
}

#[cfg(unix)]
async fn accept_unix<D: Dispatch>(listener: tokio::net::UnixListener, dispatch: Arc<D>, permits: Arc<Semaphore>) {
    loop {
        match listener.accept().await {
            Ok((stream, _)) => {
                serve_or_reject(&dispatch, stream, Arc::clone(&permits).try_acquire_owned().ok());
            }
            Err(error) => {
                // Back off so a persistent failure (e.g. EMFILE) does not spin.
                eprintln!("broker accept failed: {error}");
                tokio::time::sleep(std::time::Duration::from_millis(50)).await;
            }
        }
    }
}

/// Pipe instances kept listening at once. One listener leaves a burst of clients to ERROR_PIPE_BUSY
/// whenever the loop is slow to post its next instance; several absorb the burst.
#[cfg(windows)]
pub(crate) const LISTENING_PIPE_INSTANCES: usize = 8;

/// Runs [`LISTENING_PIPE_INSTANCES`] accept loops; aborting the returned task stops them all.
#[cfg(windows)]
async fn accept_pipes<D: Dispatch>(name: String, first: tokio::net::windows::named_pipe::NamedPipeServer, dispatch: Arc<D>, permits: Arc<Semaphore>) {
    let mut loops = tokio::task::JoinSet::new();
    for _ in 1..LISTENING_PIPE_INSTANCES {
        let (name, dispatch, permits) = (name.clone(), Arc::clone(&dispatch), Arc::clone(&permits));
        loops.spawn(async move {
            let instance = create_pipe_instance(&name).await;
            accept_pipe(name, instance, dispatch, permits).await;
        });
    }
    accept_pipe(name, first, dispatch, permits).await;
}

#[cfg(windows)]
async fn accept_pipe<D: Dispatch>(name: String, first: tokio::net::windows::named_pipe::NamedPipeServer, dispatch: Arc<D>, permits: Arc<Semaphore>) {
    // Keep one instance listening at all times: create the next before serving the current.
    let mut current = first;
    loop {
        let next = create_pipe_instance(&name).await;
        match current.connect().await {
            Ok(()) => {
                serve_or_reject(&dispatch, current, Arc::clone(&permits).try_acquire_owned().ok());
            }
            Err(error) => eprintln!("broker pipe connect failed: {error}"),
        }
        current = next;
    }
}

#[cfg(windows)]
async fn create_pipe_instance(name: &str) -> tokio::net::windows::named_pipe::NamedPipeServer {
    loop {
        match super::pipe_security::create_pipe(name, false) {
            Ok(server) => return server,
            Err(error) => {
                eprintln!("broker pipe instance failed: {error}");
                tokio::time::sleep(std::time::Duration::from_millis(100)).await;
            }
        }
    }
}
