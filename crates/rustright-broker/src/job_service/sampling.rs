//! The cadence of a running job's resource sampler (BROKER-CONTRACT BR19, `resources`).
//!
//! The steady interval is `min(heartbeatIntervalMs, STALL_SAMPLE_MS)` (5 s by default), which gives a job that ends in a second one reading and so no
//! peak worth recording. For the first [`FAST_SAMPLE_WINDOW_MS`] of a job the tree's resources are also read every [`FAST_SAMPLE_MS`]; after that the
//! steady interval alone applies. A fast reading only folds the peak and the count in: the `RUNNING` event, the storage floor, the stall watchdog and
//! the lock-holder refresh stay on the steady interval, so the extra cost is at most `SamplePlan::fast_readings` reads of the tree per job.

/// Interval of the fast readings at the start of a job.
pub const FAST_SAMPLE_MS: u64 = 250;
/// How long after the job's start the fast readings last.
pub const FAST_SAMPLE_WINDOW_MS: u64 = 5_000;

/// Both cadences of one job.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct SamplePlan {
    /// The steady interval, the one `sampledEveryMs` reports.
    pub steady_every_ms: u64,
    /// The fast interval, `0` when there is no fast phase (the steady interval is already as fast).
    pub fast_every_ms: u64,
    pub fast_window_ms: u64,
}

impl SamplePlan {
    pub fn new(steady_every_ms: u64) -> Self {
        if steady_every_ms > FAST_SAMPLE_MS {
            Self { steady_every_ms, fast_every_ms: FAST_SAMPLE_MS, fast_window_ms: FAST_SAMPLE_WINDOW_MS }
        } else {
            Self { steady_every_ms, fast_every_ms: 0, fast_window_ms: 0 }
        }
    }

    pub fn has_fast_phase(&self) -> bool {
        self.fast_every_ms > 0
    }

    /// Whether a job `elapsed_ms` after its start is still in its fast phase.
    pub fn fast_phase_open(&self, elapsed_ms: u64) -> bool {
        self.has_fast_phase() && elapsed_ms < self.fast_window_ms
    }

    /// The most fast readings one job takes: one every `fast_every_ms`, strictly inside the window.
    #[cfg(test)]
    pub fn fast_readings(&self) -> u64 {
        if self.has_fast_phase() {
            (self.fast_window_ms - 1) / self.fast_every_ms
        } else {
            0
        }
    }

    /// Readings of the tree a job that ran `run_ms` takes: the first at its start, the fast ones inside the window, and the steady ones.
    #[cfg(test)]
    pub fn readings_within(&self, run_ms: u64) -> u64 {
        let fast = if self.has_fast_phase() { run_ms.min(self.fast_window_ms - 1) / self.fast_every_ms } else { 0 };
        1 + fast + run_ms / self.steady_every_ms.max(1)
    }
}

/// The largest memory reading in one snapshot of the tree's resources (`peakMemoryBytes`, else `peakCommittedBytes`), when the snapshot is `OK`.
pub fn peak_of(resources: &serde_json::Value) -> Option<u64> {
    if resources["status"] != "OK" {
        return None;
    }
    ["peakMemoryBytes", "peakCommittedBytes"].iter().find_map(|field| resources[*field].as_f64()).filter(|bytes| bytes.is_finite() && *bytes >= 0.0).map(|bytes| bytes as u64)
}

#[cfg(test)]
mod tests {
    use super::super::job::Job;
    use super::*;
    use serde_json::json;

    #[test]
    fn the_default_cadence_reads_every_250_ms_for_the_first_5_seconds_then_every_5_seconds() {
        let plan = SamplePlan::new(5_000);
        assert_eq!((plan.fast_every_ms, plan.fast_window_ms, plan.steady_every_ms), (250, 5_000, 5_000));
        assert!(plan.fast_phase_open(0) && plan.fast_phase_open(4_999));
        assert!(!plan.fast_phase_open(5_000), "from the window's end only the steady interval applies");
    }

    #[test]
    fn a_one_second_job_reports_a_real_series_not_one_reading() {
        let plan = SamplePlan::new(5_000);
        // The first reading at the start and one every 250 ms: five, where the steady interval alone gave one.
        assert_eq!(plan.readings_within(1_000), 5);
        assert_eq!(plan.readings_within(0), 1);
        assert_eq!(plan.readings_within(5_000), 1 + 19 + 1);
        assert_eq!(plan.readings_within(10_000), 1 + 19 + 2);
    }

    #[test]
    fn the_overhead_is_bounded_whatever_the_job_does() {
        let plan = SamplePlan::new(5_000);
        assert_eq!(plan.fast_readings(), 19, "at most 19 extra reads of the tree per job");
        // A long job takes the steady rate after the window: 600 s is 120 steady readings plus the fast ones, never more.
        assert_eq!(plan.readings_within(600_000), 1 + 19 + 120);
    }

    #[test]
    fn an_interval_already_at_the_fast_rate_has_no_fast_phase() {
        for steady in [100, 250] {
            let plan = SamplePlan::new(steady);
            assert!(!plan.has_fast_phase(), "{steady}");
            assert!(!plan.fast_phase_open(0));
            assert_eq!(plan.fast_readings(), 0);
            assert_eq!(plan.readings_within(1_000), 1 + 1_000 / steady);
        }
        assert!(SamplePlan::new(251).has_fast_phase());
    }

    #[test]
    fn the_peak_is_read_from_an_ok_snapshot_only() {
        assert_eq!(peak_of(&json!({ "status": "OK", "peakMemoryBytes": 1024.0 })), Some(1024));
        assert_eq!(peak_of(&json!({ "status": "OK", "peakCommittedBytes": 2048 })), Some(2048));
        assert_eq!(peak_of(&json!({ "status": "UNAVAILABLE", "peakMemoryBytes": 1024 })), None);
        assert_eq!(peak_of(&json!({ "status": "OK", "peakMemoryBytes": -1.0 })), None);
        assert_eq!(peak_of(&json!({ "status": "OK" })), None);
    }

    fn job() -> Job {
        let capability = rustright_policy::ThinCommandPolicy::new(&[]).unwrap().classify("cargo", &["check".to_owned()]).unwrap();
        Job::new("job-1".into(), "cargo".into(), vec!["check".into()], "/work".into(), capability, 0, 1024)
    }

    #[test]
    fn readings_are_counted_with_the_fast_ones_apart_and_the_peak_is_the_largest() {
        let mut job = job();
        job.record_resources(json!({ "status": "OK", "peakMemoryBytes": 100 }), false);
        job.record_resources(json!({ "status": "OK", "peakMemoryBytes": 300 }), true);
        job.record_resources(json!({ "status": "OK", "peakMemoryBytes": 200 }), true);
        job.record_resources(json!({ "status": "UNAVAILABLE", "reason": "x" }), true);
        assert_eq!((job.memory_samples, job.fast_samples), (4, 3));
        assert_eq!(job.peak_memory_bytes, Some(300), "a later, lower reading never lowers the peak; an unavailable one is no reading");
        assert_eq!(job.process_resources["status"], "UNAVAILABLE");
    }
}
