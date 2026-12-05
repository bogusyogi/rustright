//! Parity suite: the build-broker parity checks. See docs/parity-suite.md.
//!
//! Scenario authors use these pieces:
//!
//! - [`Host`] and [`Lab`]: an isolated lab (data root, control root, logs, sources).
//! - [`derive_config`] and [`write_lab_config`]: the lab broker config, derived from the live one.
//! - [`BrokerKind`] and [`BrokerUnderTest`]: start, stop and kill a broker in the lab.
//! - [`Client`] and [`JobRun`]: submit a managed build, watch it, cancel, status and list.
//! - [`load_apps`], [`checkout_app`] and [`live_head`]: clean checkouts of each app at its live `HEAD`.
//! - [`artifact_manifest`]: hashes of a build's final artifacts.
//! - [`Scenario`], [`ScenarioResult`], [`Ctx`] and [`registry`]: the scenario trait and registry.
//! - [`Report`] and [`ScenarioReport`]: the `parity-report.json` the run writes.

pub mod apps;
pub mod broker;
pub mod client;
pub mod discover;
mod gate_fixture;
pub mod lab;
pub mod lab_config;
pub mod manifest;
pub mod report;
pub mod scenario;
pub mod scenarios;

pub use apps::{checkout_app, live_head, load_apps, pin_heads, AppSpec};
pub use broker::{BrokerKind, BrokerUnderTest, STARTUP_TIMEOUT, STOP_GRACE};
pub use client::{Client, JobRun, DEFAULT_DEADLINE};
pub use lab::{Host, Lab};
pub use lab_config::{default_live_config, derive_config, write_lab_config, DeriveOptions, VolumeFacts};
pub use manifest::artifact_manifest;
pub use report::{Report, ScenarioReport, REPORT_FILE, REPORT_SCHEMA};
pub use scenario::{registry, run_scenarios, select, Ctx, Scenario, ScenarioResult};
