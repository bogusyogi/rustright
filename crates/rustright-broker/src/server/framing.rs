//! Async request framing for one connection: the first request line is read up to the input cap,
//! bytes after its newline must be whitespace, and framing failures become a
//! `RESULT REJECTED` line with exit code 125.
//!
//! Reading stops at the first newline and never waits for end-of-stream, so a
//! client that keeps its write side open still gets its response.

use serde_json::{json, Value};
use tokio::io::{AsyncRead, AsyncReadExt};

/// Wire message for a request over the input cap.
pub(crate) const OVER_CAP: &str = "request exceeds input cap";
/// Wire message for an empty first line or trailing non-whitespace data.
pub(crate) const NON_EMPTY: &str = "one non-empty request per connection is required";
/// Wire message for any byte received after the request was accepted.
pub(crate) const ONE_REQUEST: &str = "one request per connection is required";

const READ_CHUNK_BYTES: usize = 8 * 1024;

/// Why the first request line could not be taken.
#[derive(Debug, PartialEq, Eq)]
pub(crate) enum FrameError {
    /// Answer with `RESULT REJECTED` carrying this message.
    Reject(&'static str),
    /// The peer closed or failed before a newline arrived. Nothing is sent.
    Closed,
}

/// The `RESULT REJECTED` event for a framing or dispatch failure.
pub(crate) fn rejected(message: &str) -> Value {
    json!({"type": "RESULT", "exitCode": 125, "status": "REJECTED", "error": message})
}

/// A `RESULT REJECTED` that also carries a machine-readable `code`.
pub(crate) fn rejected_with_code(code: &str, message: &str) -> Value {
    json!({"type": "RESULT", "exitCode": 125, "status": "REJECTED", "code": code, "error": message})
}

/// Reads exactly one request line and returns its bytes without the newline.
///
/// `max_bytes` caps everything read up to and including the newline, so a
/// request of exactly `max_bytes` bytes is accepted. Never more than one byte
/// past the cap is buffered.
pub(crate) async fn read_first_line<R>(reader: &mut R, max_bytes: usize) -> Result<Vec<u8>, FrameError>
where
    R: AsyncRead + Unpin,
{
    let mut buffer: Vec<u8> = Vec::new();
    let mut chunk = [0u8; READ_CHUNK_BYTES];
    loop {
        let room = (max_bytes + 1).saturating_sub(buffer.len());
        if room == 0 {
            return Err(FrameError::Reject(OVER_CAP));
        }
        let want = room.min(chunk.len());
        let read = match reader.read(&mut chunk[..want]).await {
            Ok(count) => count,
            Err(_) => return Err(FrameError::Closed),
        };
        if read == 0 {
            return Err(FrameError::Closed);
        }
        buffer.extend_from_slice(&chunk[..read]);
        if buffer.len() > max_bytes {
            return Err(FrameError::Reject(OVER_CAP));
        }
        if let Some(newline) = buffer.iter().position(|&byte| byte == b'\n') {
            if newline == 0 {
                return Err(FrameError::Reject(NON_EMPTY));
            }
            if !buffer[newline + 1..].iter().all(|&byte| is_js_whitespace(byte)) {
                return Err(FrameError::Reject(NON_EMPTY));
            }
            buffer.truncate(newline);
            return Ok(buffer);
        }
    }
}

/// The ASCII whitespace that `String.prototype.trim` removes, as bytes.
fn is_js_whitespace(byte: u8) -> bool {
    matches!(byte, b' ' | b'\t' | b'\n' | b'\r' | 0x0B | 0x0C)
}
