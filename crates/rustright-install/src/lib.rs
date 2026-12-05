//! RustRight install and activation tooling. Port of the install half of
//! the retired Node `packages/build-control-broker` (RightKit, formerly at `tools/rightkit`) (bootstrap, runtime cutover, control
//! migration) to Rust, with the Rust broker as the installed program.

pub mod activation;
pub mod approval;
pub mod bootstrap;
pub mod broker_pins;
pub mod config_keys;
pub mod cutover;
pub mod earlier_row;
pub mod entries;
pub mod fsutil;
pub mod gate_output;
pub mod health;
pub mod installed_broker;
pub mod launchd;
pub mod layout;
pub mod managed_move;
pub mod migrate;
pub mod ordered_json;
pub mod post_cutover;
pub mod preflight;
pub mod probe;
pub mod provenance;
pub mod readback;
pub mod restart;
pub mod runner;
pub mod runtime;
pub mod selection;
pub mod service;
pub mod shims;
pub mod split;
pub mod task;
pub mod tooling;
pub mod transport;
pub mod trusted_gate;
pub mod uninstall;
pub mod watchdog;
