//! Native-cache pins in `state.json` (`natives`).
//!
//! `natives` maps a three-digit generation name to `{kind: key}`. A key is pinned while its
//! generation is current, active or resident; retired generations release it.

use crate::fsops::read_json;
use crate::generation_name;
use crate::model::{State, STATE_FILE};
use crate::ThinState;
use rustright_core::RkResult;
use serde_json::{Map, Value};
use std::collections::BTreeSet;
use std::path::Path;

impl ThinState {
    /// Pin native `key` of `kind` to `generation` of the workspace at `root`. Idempotent.
    pub fn record_native_reference(&self, root: &Path, generation: u32, kind: &str, key: &str) -> RkResult<()> {
        let workspace = self.workspace(root)?;
        self.transition(&workspace.key, || {
            let mut state = self.read_state(&workspace.state_path)?;
            let name = generation_name(generation);
            let existing: Map<String, Value> = state.natives.as_ref().and_then(|natives| natives.get(&name)).and_then(Value::as_object).cloned().unwrap_or_default();
            if existing.get(kind).and_then(Value::as_str) == Some(key) {
                return Ok(());
            }
            let mut entry = existing;
            entry.insert(kind.to_string(), Value::String(key.to_string()));
            state.natives.get_or_insert_with(Map::new).insert(name, Value::Object(entry));
            state.updated_at = Some(self.timestamp());
            self.write_state(&workspace.state_path, &state)
        })
    }

    /// Keys of `kind` referenced by any non-retired generation (current, active or resident)
    /// across all workspaces. Unreadable or absent state files contribute nothing.
    pub fn pinned_native_keys(&self, kind: &str) -> BTreeSet<String> {
        let mut pinned = BTreeSet::new();
        let Ok(entries) = std::fs::read_dir(&self.paths().workspaces) else {
            return pinned;
        };
        for entry in entries.flatten() {
            if !entry.file_type().is_ok_and(|t| t.is_dir()) {
                continue;
            }
            let Ok(Some(state)) = read_json::<State>(&entry.path().join(STATE_FILE)) else {
                continue;
            };
            let Some(natives) = state.natives.as_ref() else {
                continue;
            };
            let mut live = vec![state.current_generation];
            live.extend(state.active.as_ref().map(|active| active.generation));
            live.extend(state.residents.iter().map(|resident| resident.generation));
            for generation in live {
                if let Some(key) = natives.get(&generation_name(generation)).and_then(|entry| entry.get(kind)).and_then(Value::as_str) {
                    pinned.insert(key.to_string());
                }
            }
        }
        pinned
    }
}
