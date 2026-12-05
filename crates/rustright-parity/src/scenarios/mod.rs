//! Scenario groups from docs/parity-suite.md. Each group file owns its
//! scenarios and exposes `scenarios() -> Vec<Box<dyn Scenario>>`.

use crate::scenario::Scenario;

pub mod build;
pub mod recovery;
mod reset_contract;
pub mod volume;

pub fn all() -> Vec<Box<dyn Scenario>> {
    let mut out = Vec::new();
    out.extend(build::scenarios());
    out.extend(recovery::scenarios());
    out.extend(reset_contract::scenarios());
    out.extend(volume::scenarios());
    out
}
