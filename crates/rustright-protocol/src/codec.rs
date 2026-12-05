//! Synchronous NDJSON framing for the broker socket: one request line per connection, capped, followed by
//! response lines written one JSON document per line.
//!
//! Reading stops at the first newline. Bytes that
//! arrive after it in the same read are trailing data and are rejected, unless
//! they are whitespace. Reading never waits for end-of-stream, so a client that
//! keeps its write side open still gets its response.

use crate::request::BrokerRequest;
use serde::Serialize;
use std::io::{ErrorKind, Read, Write};

const READ_CHUNK_BYTES: usize = 8 * 1024;

/// Framing failures.
#[derive(Debug, thiserror::Error)]
pub enum CodecError {
    /// The request, including its newline, is larger than the cap.
    #[error("request exceeds input cap")]
    OverCap,
    /// The first line is empty.
    #[error("one non-empty request per connection is required")]
    EmptyRequest,
    /// Non-whitespace bytes follow the first newline.
    #[error("one non-empty request per connection is required")]
    TrailingData,
    /// End of input arrived before any newline.
    #[error("request line is not terminated before end of input")]
    Unterminated,
    #[error("invalid JSON: {0}")]
    Json(#[from] serde_json::Error),
    #[error(transparent)]
    Io(#[from] std::io::Error),
}

/// Read exactly one request line and return its bytes without the newline.
///
/// `max_bytes` caps the bytes read up to and including the newline. A request
/// of exactly `max_bytes` bytes, newline included, is accepted. Input is read
/// in chunks, and never more than one byte past the cap is buffered.
pub fn read_request_line<R: Read>(reader: &mut R, max_bytes: usize) -> Result<Vec<u8>, CodecError> {
    let mut buffer: Vec<u8> = Vec::new();
    let mut chunk = [0u8; READ_CHUNK_BYTES];
    loop {
        let room = (max_bytes + 1).saturating_sub(buffer.len());
        if room == 0 {
            return Err(CodecError::OverCap);
        }
        let want = room.min(chunk.len());
        let read = match reader.read(&mut chunk[..want]) {
            Ok(count) => count,
            Err(error) if error.kind() == ErrorKind::Interrupted => continue,
            Err(error) => return Err(error.into()),
        };
        if read == 0 {
            return Err(CodecError::Unterminated);
        }
        buffer.extend_from_slice(&chunk[..read]);
        if buffer.len() > max_bytes {
            return Err(CodecError::OverCap);
        }
        if let Some(newline) = buffer.iter().position(|&byte| byte == b'\n') {
            if newline == 0 {
                return Err(CodecError::EmptyRequest);
            }
            if !buffer[newline + 1..].iter().all(|&byte| is_js_whitespace_byte(byte)) {
                return Err(CodecError::TrailingData);
            }
            buffer.truncate(newline);
            return Ok(buffer);
        }
    }
}

/// Read one request line and decode it as a [`BrokerRequest`].
pub fn read_request<R: Read>(reader: &mut R, max_bytes: usize) -> Result<BrokerRequest, CodecError> {
    let line = read_request_line(reader, max_bytes)?;
    Ok(serde_json::from_slice(&line)?)
}

/// Write one event as a single JSON line terminated by `\n`, then flush.
pub fn write_event_line<W: Write, T: Serialize + ?Sized>(writer: &mut W, event: &T) -> Result<(), CodecError> {
    let mut line = serde_json::to_vec(event)?;
    line.push(b'\n');
    writer.write_all(&line)?;
    writer.flush()?;
    Ok(())
}

/// The ASCII whitespace bytes: space, tab, line feed, carriage return, vertical tab and form feed.
fn is_js_whitespace_byte(byte: u8) -> bool {
    matches!(byte, b' ' | b'\t' | b'\n' | b'\r' | 0x0B | 0x0C)
}
