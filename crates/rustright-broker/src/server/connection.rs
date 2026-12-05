//! One client connection: one request in, streamed events out, then close.
//!
//! Writes go through a bounded queue owned by a writer task. The synchronous
//! [`Emitter`] never awaits. When the queue would exceed the pending-output cap
//! the client is detached: later emits return `false` and the writer finishes the line it is writing, takes no more, and closes, so the stream
//! ends on a line boundary. A write failure or peer close marks the connection gone, which fires
//! [`Disconnect`]. Neither case fails the job by itself: a dispatch that wants a job to end with its
//! client reads the `Disconnect` flag (set only for a gone peer, never for an over-cap detach) and cancels.

use super::framing::{read_first_line, rejected, rejected_with_code, FrameError, ONE_REQUEST};
use crate::{lock, Disconnect, Dispatch, Emitter};
use rustright_protocol::{BROKER_BUSY, FRAME_OVER_CAP, MAX_BROKER_LINE_BYTES, REQUEST_TIMEOUT, RESPONSE_OVER_CAP};
use serde_json::Value;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::sync::{mpsc, watch};

/// The default request size cap: 1 MiB, newline included.
pub const DEFAULT_MAX_REQUEST_BYTES: usize = 1024 * 1024;
/// The default output cap: 8 MiB of queued output per client.
pub const DEFAULT_MAX_PENDING_BYTES: usize = 8 * 1024 * 1024;

/// How long a rejected client may keep sending before the socket is closed.
/// Closing with unread input makes the kernel send RST, which can discard the
/// `RESULT REJECTED` line the client has not read yet.
const REJECT_DRAIN: Duration = Duration::from_secs(1);

/// How long a client may take to send its one complete request line. A silent connection is answered with a typed rejection and closed.
pub const FIRST_LINE_TIMEOUT: Duration = Duration::from_secs(10);

/// Concurrent connections served at once. A client past it is answered `RK_BROKER_BUSY` and closed.
pub const MAX_CONNECTIONS: usize = 256;

/// How long a detached client's in-flight line may take to finish before the writer gives up on it.
const DETACH_FLUSH_GRACE: Duration = Duration::from_secs(5);

/// Shared state between the emitter, the writer task and the connection task.
pub(crate) struct Output {
    /// `None` once the connection has stopped accepting lines.
    lines: Mutex<Option<mpsc::UnboundedSender<Vec<u8>>>>,
    /// Bytes queued and not yet written.
    pending: AtomicUsize,
    max_pending: usize,
    /// Set once no further emit may succeed.
    detached: AtomicBool,
    /// Stops the writer after the line it is writing, without draining the queue.
    abort: watch::Sender<bool>,
    /// Peer closed or failed: the dispatch's `Disconnect` fires.
    gone: watch::Sender<bool>,
}

impl Output {
    pub(crate) fn new(max_pending: usize) -> (Arc<Self>, mpsc::UnboundedReceiver<Vec<u8>>) {
        let (sender, receiver) = mpsc::unbounded_channel();
        let (abort, _) = watch::channel(false);
        let (gone, _) = watch::channel(false);
        let output = Self { lines: Mutex::new(Some(sender)), pending: AtomicUsize::new(0), max_pending, detached: AtomicBool::new(false), abort, gone };
        (Arc::new(output), receiver)
    }

    /// Queues one event line. `false` once the client is detached or closed.
    pub(crate) fn emit(&self, event: &Value) -> bool {
        if self.detached.load(Ordering::SeqCst) {
            return false;
        }
        let Some(line) = frame(event) else {
            return false;
        };
        let size = line.len();
        let outcome = {
            let guard = lock(&self.lines);
            match guard.as_ref() {
                None => Enqueue::Closed,
                Some(_) if size > self.max_pending || self.pending.load(Ordering::SeqCst) + size > self.max_pending => Enqueue::OverCap,
                Some(sender) => {
                    self.pending.fetch_add(size, Ordering::SeqCst);
                    if sender.send(line).is_ok() {
                        Enqueue::Queued
                    } else {
                        self.pending.fetch_sub(size, Ordering::SeqCst);
                        Enqueue::Closed
                    }
                }
            }
        };
        match outcome {
            Enqueue::Queued => true,
            Enqueue::Closed => false,
            Enqueue::OverCap => {
                self.detach();
                false
            }
        }
    }

    /// Queues the final line, then stops accepting output. Ignores the cap.
    pub(crate) fn terminal(&self, event: &Value) {
        self.detached.store(true, Ordering::SeqCst);
        let sender = lock(&self.lines).take();
        if let (Some(sender), Some(line)) = (sender, frame(event)) {
            let _ = sender.send(line);
        }
    }

    /// Stops accepting output. The writer drains what is queued, then shuts down.
    pub(crate) fn finish(&self) {
        self.detached.store(true, Ordering::SeqCst);
        drop(lock(&self.lines).take());
    }

    /// Peer closed or a write failed. Fires `Disconnect` and stops the writer.
    ///
    /// `gone` is set before `detached`: a dispatch that sees `emit` return `false` and then reads the
    /// `Disconnect` flag (to tell a dead client from a merely slow one) must find it already set.
    pub(crate) fn mark_gone(&self) {
        self.gone.send_replace(true);
        self.detached.store(true, Ordering::SeqCst);
        self.abort.send_replace(true);
    }

    pub(crate) fn subscribe_gone(&self) -> Disconnect {
        self.gone.subscribe()
    }

    /// Slow client over the cap. Stops writes but does not signal disconnect,
    /// because the socket is not closed on this path either.
    fn detach(&self) {
        self.detached.store(true, Ordering::SeqCst);
        self.abort.send_replace(true);
    }
}

/// One wire line for `event`: its JSON and a newline, never longer than the client accepts (`MAX_BROKER_LINE_BYTES`, newline included). A longer
/// event is not sent: a non-terminal one becomes a small typed `FRAME_OVER_CAP` naming its type, size and the limit, and a terminal `RESULT`
/// becomes a typed `FAILED` result with code `RK_RESPONSE_OVER_CAP` (the receipt stays readable through `STATUS`'s evidence files), so the client
/// sees what happened instead of a rejected oversize line or a silently lost middle of the stream (GB-53).
fn frame(event: &Value) -> Option<Vec<u8>> {
    let mut line = serde_json::to_vec(event).ok()?;
    line.push(b'\n');
    if line.len() <= MAX_BROKER_LINE_BYTES {
        return Some(line);
    }
    let bytes = line.len();
    let kind = event.get("type").and_then(Value::as_str).unwrap_or("unknown");
    let replacement = if kind == "RESULT" {
        let exit = event.get("exitCode").and_then(Value::as_u64).filter(|code| (1..=255).contains(code)).unwrap_or(1);
        serde_json::json!({
            "type": "RESULT",
            "id": event.get("id").cloned().unwrap_or(Value::Null),
            "exitCode": exit,
            "status": "FAILED",
            "code": RESPONSE_OVER_CAP,
            "originalStatus": event.get("status").cloned().unwrap_or(Value::Null),
            "bytes": bytes,
            "limit": MAX_BROKER_LINE_BYTES,
            "error": format!("the result is {bytes} bytes with its newline, over the {MAX_BROKER_LINE_BYTES} byte frame limit; read the job's receipt and evidence files instead"),
        })
    } else {
        serde_json::json!({ "type": FRAME_OVER_CAP, "for": kind, "bytes": bytes, "limit": MAX_BROKER_LINE_BYTES })
    };
    let mut small = serde_json::to_vec(&replacement).ok()?;
    small.push(b'\n');
    Some(small)
}

enum Enqueue {
    Queued,
    Closed,
    OverCap,
}

/// Resolves once `flag` is set. The sender lives in `Output`, so the channel
/// cannot close while the writer runs.
async fn wait_set(flag: &mut watch::Receiver<bool>) {
    let _ = flag.wait_for(|set| *set).await;
}

async fn write_loop<W>(mut writer: W, mut lines: mpsc::UnboundedReceiver<Vec<u8>>, output: Arc<Output>)
where
    W: AsyncWrite + Unpin,
{
    let mut abort = output.abort.subscribe();
    loop {
        let line = tokio::select! {
            biased;
            _ = wait_set(&mut abort) => break,
            next = lines.recv() => match next {
                Some(line) => line,
                None => break,
            },
        };
        let size = line.len();
        // An abort never cuts a line: the line in flight finishes (bounded) and no further line is taken.
        let written = {
            let write = writer.write_all(&line);
            tokio::pin!(write);
            tokio::select! {
                biased;
                result = &mut write => Some(result),
                _ = wait_set(&mut abort) => tokio::time::timeout(DETACH_FLUSH_GRACE, &mut write).await.ok(),
            }
        };
        output.pending.fetch_sub(size, Ordering::SeqCst);
        match written {
            Some(Ok(())) => {}
            Some(Err(_)) => {
                output.mark_gone();
                break;
            }
            None => break,
        }
    }
    // Half-close so the client sees end-of-response. Errors mean the peer
    // is already gone.
    let _ = writer.shutdown().await;
}

/// Serves one request on `stream`, then closes it. Never panics on client
/// behaviour; the dispatch is isolated in its own task.
pub async fn serve_connection<D, S>(dispatch: Arc<D>, stream: S)
where
    D: Dispatch,
    S: AsyncRead + AsyncWrite + Send + Unpin + 'static,
{
    let (mut reader, writer) = tokio::io::split(stream);
    let (output, lines) = Output::new(DEFAULT_MAX_PENDING_BYTES);
    let writer_task = tokio::spawn(write_loop(writer, lines, Arc::clone(&output)));

    let first = tokio::time::timeout(FIRST_LINE_TIMEOUT, read_first_line(&mut reader, DEFAULT_MAX_REQUEST_BYTES)).await;
    let request = match first {
        Ok(Ok(line)) => match serde_json::from_slice::<Value>(&line) {
            Ok(value) => Some(value),
            Err(error) => {
                output.terminal(&rejected(&format!("invalid JSON: {error}")));
                None
            }
        },
        Ok(Err(FrameError::Reject(message))) => {
            output.terminal(&rejected(message));
            drain_rejected(&mut reader).await;
            None
        }
        Ok(Err(FrameError::Closed)) => None,
        Err(_elapsed) => {
            output.terminal(&rejected_with_code(REQUEST_TIMEOUT, &format!("no complete request line within {} s", FIRST_LINE_TIMEOUT.as_secs())));
            drain_rejected(&mut reader).await;
            None
        }
    };
    if let Some(request) = request {
        run_request(Arc::clone(&dispatch), request, reader, &output).await;
    }
    output.finish();
    let _ = writer_task.await;
}

/// Answers a client that arrives while the broker serves [`MAX_CONNECTIONS`]: one typed `RK_BROKER_BUSY` rejection, then close. Bounded, so a flood of
/// refused clients cannot hold tasks open.
pub async fn reject_busy<S>(stream: S)
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let (mut reader, mut writer) = tokio::io::split(stream);
    let mut line = serde_json::to_vec(&rejected_with_code(BROKER_BUSY, &format!("the broker is serving its limit of {MAX_CONNECTIONS} connections; retry"))).unwrap_or_default();
    line.push(b'\n');
    let _ = tokio::time::timeout(REJECT_DRAIN, async {
        let _ = writer.write_all(&line).await;
        let _ = writer.shutdown().await;
    })
    .await;
    drain_rejected(&mut reader).await;
}

async fn run_request<D, R>(dispatch: Arc<D>, request: Value, reader: R, output: &Arc<Output>)
where
    D: Dispatch,
    R: AsyncRead + Unpin + Send + 'static,
{
    let emit: Emitter = {
        let output = Arc::clone(output);
        Arc::new(move |event: Value| output.emit(&event))
    };
    let disconnect = output.subscribe_gone();
    let watcher = tokio::spawn(watch_for_extra_input(reader, Arc::clone(output)));
    let running = tokio::spawn(async move { dispatch.dispatch(request, emit, disconnect).await });
    if let Err(error) = running.await {
        if error.is_panic() {
            output.terminal(&rejected("broker request failed"));
        }
    }
    watcher.abort();
}

/// After the request is accepted, any further byte is a protocol violation.
/// EOF or a read error means the client is gone.
async fn watch_for_extra_input<R>(mut reader: R, output: Arc<Output>)
where
    R: AsyncRead + Unpin,
{
    let mut scratch = [0u8; 64];
    let mut rejected_once = false;
    loop {
        match reader.read(&mut scratch).await {
            Ok(0) | Err(_) => {
                output.mark_gone();
                return;
            }
            Ok(_) => {
                if !rejected_once {
                    rejected_once = true;
                    output.terminal(&rejected(ONE_REQUEST));
                }
            }
        }
    }
}

/// Reads and discards input until the client closes, bounded by [`REJECT_DRAIN`].
async fn drain_rejected<R>(reader: &mut R)
where
    R: AsyncRead + Unpin,
{
    let mut scratch = [0u8; 8 * 1024];
    let _ = tokio::time::timeout(REJECT_DRAIN, async {
        loop {
            match reader.read(&mut scratch).await {
                Ok(0) | Err(_) => break,
                Ok(_) => {}
            }
        }
    })
    .await;
}
