//! Append-only NDJSON logger.
//!
//! Line format: `{"at":"<ISO-8601 UTC ms>", ...event}`. An event's
//! own `at` field overrides the clock. Nested
//! keys are emitted in serde_json's sorted order, not insertion order.

use crate::time::iso8601_utc_millis;
use crate::{io_error, lock, EventSink};
use rustright_core::{Clock, RkError, RkResult};
use serde_json::{Map, Value};
use std::fs::{self, File, OpenOptions};
use std::io::Write;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};

pub struct ThinLogger {
    path: PathBuf,
    clock: Arc<dyn Clock>,
    file: Mutex<Option<File>>,
    rotation: Option<Rotation>,
    /// Bytes in the live file; only tracked when rotation is configured.
    size: Mutex<u64>,
}

/// Size-based rotation: when the live file reaches `max_bytes`, `<name>` becomes `<name>.1`,
/// `.1` becomes `.2` and so on, and the generation past `keep` is deleted. Rotation happens
/// only between whole lines, so no event is split across files.
#[derive(Debug, Clone, Copy)]
pub struct Rotation {
    pub max_bytes: u64,
    pub keep: u32,
}

impl ThinLogger {
    /// Opens (creating parents and the file with mode 0600) for append.
    pub fn open(path: impl AsRef<Path>, clock: Arc<dyn Clock>) -> RkResult<Self> {
        let path = path.as_ref();
        if path.as_os_str().is_empty() {
            return Err(RkError::new("log path is required"));
        }
        if let Some(parent) = path.parent().filter(|parent| !parent.as_os_str().is_empty()) {
            fs::create_dir_all(parent).map_err(io_error)?;
        }
        let mut options = OpenOptions::new();
        options.create(true).append(true);
        #[cfg(unix)]
        {
            use std::os::unix::fs::OpenOptionsExt;
            options.mode(0o600);
        }
        let file = options.open(path).map_err(io_error)?;
        let size = file.metadata().map(|meta| meta.len()).unwrap_or(0);
        Ok(Self { path: path.to_path_buf(), clock, file: Mutex::new(Some(file)), rotation: None, size: Mutex::new(size) })
    }

    /// Enables size-based rotation (issue #63). Diagnostic evidence is kept: the newest
    /// `keep` rotated files survive. A `max_bytes` of 0 or a `keep` of 0 is ignored.
    pub fn with_rotation(mut self, rotation: Rotation) -> Self {
        self.rotation = (rotation.max_bytes > 0 && rotation.keep > 0).then_some(rotation);
        self
    }

    fn rotated_path(&self, index: u32) -> PathBuf {
        let mut name = self.path.clone().into_os_string();
        name.push(format!(".{index}"));
        PathBuf::from(name)
    }

    /// Called with the file lock held, before a line is written.
    fn rotate_if_needed(&self, guard: &mut Option<File>, incoming: u64) -> RkResult<()> {
        let Some(rotation) = self.rotation else { return Ok(()) };
        let mut size = lock(&self.size);
        if *size == 0 || *size + incoming <= rotation.max_bytes {
            return Ok(());
        }
        if let Some(file) = guard.as_ref() {
            let _ = rustright_core::fs::durable_sync(file);
        }
        // Close before renaming: Windows refuses to rename an open file.
        guard.take();
        let _ = fs::remove_file(self.rotated_path(rotation.keep));
        for index in (1..rotation.keep).rev() {
            let from = self.rotated_path(index);
            if from.exists() {
                let _ = fs::rename(&from, self.rotated_path(index + 1));
            }
        }
        let renamed = fs::rename(&self.path, self.rotated_path(1)).is_ok();
        let mut options = OpenOptions::new();
        options.create(true).append(true);
        #[cfg(unix)]
        {
            use std::os::unix::fs::OpenOptionsExt;
            options.mode(0o600);
        }
        // Reopen whatever the rename did: a failed rotation must not lose the live log.
        let file = options.open(&self.path).map_err(io_error)?;
        *size = if renamed { 0 } else { file.metadata().map(|meta| meta.len()).unwrap_or(0) };
        *guard = Some(file);
        Ok(())
    }

    pub fn path(&self) -> &Path {
        &self.path
    }

    /// Appends one typed event as a single line and returns the object written.
    pub fn append(&self, event: Value) -> RkResult<Value> {
        let Value::Object(fields) = event else {
            return Err(RkError::new("typed log event is required"));
        };
        if !matches!(fields.get("type"), Some(Value::String(kind)) if !kind.is_empty()) {
            return Err(RkError::new("typed log event is required"));
        }
        let at = iso8601_utc_millis(self.clock.now_ms());
        let line = render_line(&at, &fields);
        {
            let mut guard = lock(&self.file);
            if guard.is_none() {
                return Err(closed());
            }
            self.rotate_if_needed(&mut guard, line.len() as u64)?;
            let file = guard.as_mut().ok_or_else(closed)?;
            file.write_all(line.as_bytes()).map_err(io_error)?;
            if self.rotation.is_some() {
                *lock(&self.size) += line.len() as u64;
            }
        }
        let mut written = fields;
        written.entry("at").or_insert(Value::String(at));
        Ok(Value::Object(written))
    }

    /// Durable flush (`fsync`) of everything appended so far.
    pub fn flush(&self) -> RkResult<()> {
        let guard = lock(&self.file);
        let file = guard.as_ref().ok_or_else(closed)?;
        rustright_core::fs::durable_sync(file).map_err(io_error)
    }

    /// Closes the handle. Idempotent; later appends fail.
    pub fn close(&self) {
        lock(&self.file).take();
    }
}

impl EventSink for ThinLogger {
    fn emit(&self, event: Value) -> RkResult<()> {
        self.append(event).map(|_| ())
    }
}

fn closed() -> RkError {
    RkError::new("thin logger is closed")
}

fn render_line(default_at: &str, fields: &Map<String, Value>) -> String {
    let at = match fields.get("at") {
        Some(value) => value.to_string(),
        None => Value::String(default_at.to_owned()).to_string(),
    };
    let mut line = format!("{{\"at\":{at}");
    for (key, value) in fields {
        if key == "at" {
            continue;
        }
        line.push(',');
        line.push_str(&Value::String(key.clone()).to_string());
        line.push(':');
        line.push_str(&value.to_string());
    }
    line.push_str("}\n");
    line
}
