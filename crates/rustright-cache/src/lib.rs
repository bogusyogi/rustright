//! Sccache gateway lifecycle and cache telemetry.
//!
//! Owns the sccache gateway lifecycle: start, health admission, epochs,
//! recovery and the strict environment given to compile jobs. §13.1.2 change:
//! a failed probe against a live gateway is not proof of death. Only a
//! confirmed exit recovers the gateway; an unresponsive live gateway blocks new
//! admissions (`ErrorCode::CacheAdmissionBlocked`) and preserves running jobs
//! and the current epoch. Strict cache requirements never fall back to an
//! uncached build.
//!
//! Process spawning, probing and time are injected through the traits in
//! [`gateway`] and [`rustright_core::Clock`]. The std-based defaults are
//! provisional until `rustright-process` is wired in.

pub mod attribution;
pub mod gateway;
pub mod telemetry;
pub mod thin_cache;

pub use attribution::stats_delta;
pub use attribution::{Attribution, CacheFinish, Layout, PrepareRequest, Prepared, Snapshot};
pub use gateway::{Endpoint, GatewayLauncher, GatewayProbe, GatewayProcess, PathToolVerifier, ProbeError, Sleeper, StdGatewayProbe, ThreadSleeper, ToolVerifier};
pub use telemetry::{cache_cohort_key, cargo_cohort, classify_cache_reuse, summarize_cache_cohorts, CacheReuse, CargoCohort, CohortInput, CohortReceipt, CohortSummary, ReuseStatus};
pub use thin_cache::{default_thin_cache_timeout_ms, endpoint_for, AdmissionBlocked, BlockedView, CacheConfig, CacheDeps, CacheError, GatewayState, HealthProof, ThinCache, UnavailableEvent};
