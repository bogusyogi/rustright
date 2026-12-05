//! Generation pins (§13.2.4 consumer pins and the P1 unreaped-writer pin).
//! A pinned generation is never a GC or eviction candidate, and no unit inside its target is evicted. A pin is released only
//! by an explicit unpin or by a reap check that returns `Reaped` for its process.

use crate::fsops::{self, read_json};
use crate::lifecycle::{fresh_id, receipt_id};
use crate::model::{Pin, State, STATE_FILE};
use crate::ThinState;
use rustright_core::{ProcessIdentity, ReapState, RkError, RkResult};
use serde_json::Value;
use std::path::Path;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum PinKind {
    UnreapedWriter,
    Consumer,
}

impl PinKind {
    pub fn as_str(self) -> &'static str {
        match self {
            Self::UnreapedWriter => "unreapedWriter",
            Self::Consumer => "consumer",
        }
    }
}

/// Process identity JSON as persisted in `Pin::process`.
pub(crate) fn identity_value(identity: &ProcessIdentity) -> Value {
    serde_json::to_value(identity).unwrap_or(Value::Null)
}

impl ThinState {
    /// Pin `generation` of workspace `key` on behalf of a consumer process. The pin is
    /// persisted before this returns. Pinning a generation that does not exist is an error.
    pub fn pin_generation(&self, key: &str, generation: u32, consumer: ProcessIdentity) -> RkResult<Pin> {
        let directory = self.paths().workspaces.join(key);
        let state_path = directory.join(STATE_FILE);
        self.transition(key, || {
            let mut state = self.read_state(&state_path)?;
            let generation_dir = directory.join("g").join(crate::generation_name(generation));
            if !generation_dir.is_dir() {
                return Err(RkError::new(format!("generation {generation} of workspace {key} does not exist")));
            }
            let pin = Pin {
                id: fresh_id("pin-"),
                kind: PinKind::Consumer.as_str().into(),
                generation,
                process: identity_value(&consumer),
                charged_bytes: fsops::directory_size(&generation_dir)?,
                pinned_at: self.timestamp(),
                job_id: None,
            };
            state.pins.push(pin.clone());
            self.write_state(&state_path, &state)?;
            Ok(pin)
        })
    }

    /// Release a pin by id. Returns whether a pin was removed.
    pub fn unpin(&self, key: &str, pin_id: &str) -> RkResult<bool> {
        let state_path = self.paths().workspaces.join(key).join(STATE_FILE);
        self.transition(key, || {
            let mut state = self.read_state(&state_path)?;
            let before = state.pins.len();
            state.pins.retain(|p| p.id != pin_id);
            if state.pins.len() == before {
                return Ok(false);
            }
            self.write_state(&state_path, &state)?;
            Ok(true)
        })
    }

    /// Re-check every pin's process. A pin is removed only when `reap` reports
    /// `Reaped` for its identity. A pin whose identity cannot be parsed is kept.
    /// Returns the number of pins released. A workspace whose state cannot be read is skipped.
    ///
    /// The probe (`reap` signals a tree and may wait out its grace) never runs under a workspace's transition lock (GB-78); see
    /// `ThinState::release_reaped_pins`.
    pub fn release_verified_pins(&self, reap: &mut dyn FnMut(&ProcessIdentity) -> ReapState) -> RkResult<usize> {
        let mut released = 0;
        for entry in std::fs::read_dir(&self.paths().workspaces).map_err(|e| fsops::io_err(&self.paths().workspaces, e))? {
            let entry = entry.map_err(|e| fsops::io_err(&self.paths().workspaces, e))?;
            if !entry.file_type().is_ok_and(|t| t.is_dir()) {
                continue;
            }
            let key = entry.file_name().to_string_lossy().into_owned();
            released += self.release_reaped_pins(&key, false, reap)?;
        }
        Ok(released)
    }

    /// Releases the pins of workspace `key` whose process `reap` proves gone (GB-78: the probe is outside the lock).
    ///
    /// The pins are listed under the workspace's transition lock, probed with the lock released (a probe signals a tree and may wait out its grace,
    /// and a job's admission transition on the same workspace must not wait behind a probe of somebody else's process), and the verdicts applied under
    /// the lock again, re-read: only a pin that is still there and was proven gone is removed, and a pin recorded meanwhile is left for its own probe.
    /// `strict` makes an unreadable state an error; otherwise the workspace is skipped.
    pub(crate) fn release_reaped_pins(&self, key: &str, strict: bool, reap: &mut dyn FnMut(&ProcessIdentity) -> ReapState) -> RkResult<usize> {
        let state_path = self.paths().workspaces.join(key).join(STATE_FILE);
        let listed = self.transition(key, || -> RkResult<Vec<Pin>> {
            let read = if strict { read_json::<State>(&state_path)? } else { read_json::<State>(&state_path).ok().flatten() };
            Ok(read.map(|state| state.pins).unwrap_or_default())
        })?;
        let mut proven_gone: Vec<String> = Vec::new();
        for pin in &listed {
            let identity = serde_json::from_value::<ProcessIdentity>(pin.process.clone()).ok();
            if matches!(identity, Some(id) if reap(&id) == ReapState::Reaped) {
                proven_gone.push(pin.id.clone());
            }
        }
        if proven_gone.is_empty() {
            return Ok(0);
        }
        self.transition(key, || -> RkResult<usize> {
            let read = if strict { read_json::<State>(&state_path)? } else { read_json::<State>(&state_path).ok().flatten() };
            let Some(mut state) = read else { return Ok(0) };
            let before = state.pins.len();
            state.pins.retain(|pin| !proven_gone.contains(&pin.id));
            let removed = before - state.pins.len();
            if removed > 0 {
                self.write_state(&state_path, &state)?;
            }
            Ok(removed)
        })
    }

    /// Ends job `id`'s writer record when its process tree could not be proven dead, and pins the generation for it.
    /// The generation does not change (BROKER-CONTRACT §3: no rotation for unreaped processes): the workspace takes
    /// its next job in the same target, and the pin keeps GC and eviction away from it until a reap check proves
    /// the process gone (`release_verified_pins`). The charge is the last measured size, not a walk, so a job's
    /// terminal path never sizes a target.
    pub fn hold_unreaped_writer(&self, root: &Path, id: &str) -> RkResult<Pin> {
        receipt_id(id)?;
        let ws = self.workspace(root)?;
        self.transition(&ws.key, || {
            let mut state = self.read_state(&ws.state_path)?;
            let writer = state.active.as_ref().filter(|active| active.id == id).or_else(|| state.residents.iter().find(|resident| resident.id == id));
            let (generation, process) = match writer {
                Some(writer) => (writer.generation, writer.ownership.clone().unwrap_or(Value::Null)),
                None => (state.current_generation, Value::Null),
            };
            let pin = Pin {
                id: fresh_id("pin-"),
                kind: PinKind::UnreapedWriter.as_str().into(),
                generation,
                process,
                charged_bytes: state.last_measured_bytes.unwrap_or(0),
                pinned_at: self.timestamp(),
                job_id: Some(id.into()),
            };
            if state.active.as_ref().is_some_and(|active| active.id == id) {
                state.active = None;
            }
            state.residents.retain(|resident| resident.id != id);
            state.pins.push(pin.clone());
            state.size_dirty = Some(true);
            state.updated_at = Some(self.timestamp());
            self.write_state(&ws.state_path, &state)?;
            self.remove_active_record(id)?;
            Ok(pin)
        })
    }

    /// Pin record for an unreaped writer's generation, which stays the workspace's current one.
    pub(crate) fn unreaped_writer_pin(&self, directory: &Path, generation: u32, process: Value, job_id: &str) -> RkResult<Pin> {
        let root = directory.join("g").join(crate::generation_name(generation));
        Ok(Pin {
            id: fresh_id("pin-"),
            kind: PinKind::UnreapedWriter.as_str().into(),
            generation,
            process,
            charged_bytes: fsops::directory_size(&root)?,
            pinned_at: self.timestamp(),
            job_id: Some(job_id.into()),
        })
    }
}
