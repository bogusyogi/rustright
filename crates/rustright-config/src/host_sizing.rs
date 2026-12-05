//! Host-derived build sizing.
//!
//! One sizing rule applies to every host. Logical CPUs, physical memory and the
//! managed volume's size determine the job count and the build budget.

use rustright_core::{ErrorCode, RkError, RkResult};
use std::collections::BTreeMap;

pub const GIB: u64 = 1024 * 1024 * 1024;
const MAX_SAFE_INTEGER: u64 = 9_007_199_254_740_991;

/// Measured 2026-10-05 on the Windows host: heavy managed builds peaked at 14.9 GiB
/// job-object commit with 16 Cargo jobs (about 0.93 GiB per job). Rounded up to 1 GiB.
pub const MEASURED_BUILD_MEMORY_PER_JOB_BYTES: u64 = GIB;
/// Builds may be admitted up to this share of physical memory (design section 2).
pub const BUILD_ALLOCATABLE_MEMORY_FRACTION: f64 = 0.8;
/// Target-cache GC keeps at least this share of the managed volume free.
pub const DISK_FREE_FLOOR_FRACTION: f64 = 0.1;
/// sccache may use at most this share of the managed volume.
pub const COMPILER_CACHE_VOLUME_FRACTION: f64 = 0.17;
/// Build outputs may use at most this share of the managed volume.
pub const TARGET_CACHE_VOLUME_FRACTION: f64 = 0.45;

/// Bounds regenerated from the host on every bootstrap, never carried forward as operator tuning.
pub const HOST_DERIVED_BOUNDS: [&str; 4] = ["compileBudgetUnits", "buildCostUnits", "buildConcurrency", "gcFreeFloorBytes"];
/// Bounds bootstrap no longer writes, dropped from a previous config on regeneration rather than carried: the target
/// cap is `buildBudget.targets` now, and an older config's `targetCacheCapBytes` is the host clamp it was written with.
pub const RETIRED_HOST_BOUNDS: [&str; 1] = ["targetCacheCapBytes"];

/// Inputs to [`derive_host_sizing`]. Tests pass these explicitly; production uses
/// [`SizingInput::detect`].
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct SizingInput {
    pub cpus: u64,
    pub total_memory_bytes: u64,
    pub managed_volume_bytes: Option<u64>,
    /// An explicit Cargo job count overrides the derived one.
    pub cargo_build_jobs: Option<u64>,
    pub memory_per_job_bytes: u64,
}

impl SizingInput {
    /// Reads CPUs and physical memory from the host. Returns `None` for memory when
    /// the platform cannot report it, which the caller must treat as a refusal.
    pub fn detect(managed_volume_bytes: u64) -> Option<Self> {
        Some(Self {
            cpus: detect_cpu_count(),
            total_memory_bytes: detect_total_memory_bytes()?,
            managed_volume_bytes: Some(managed_volume_bytes),
            cargo_build_jobs: None,
            memory_per_job_bytes: MEASURED_BUILD_MEMORY_PER_JOB_BYTES,
        })
    }
}

/// Bytes of the volume the GC keeps free.
pub fn gc_free_floor_for(volume_bytes: u64) -> u64 {
    (volume_bytes as f64 * DISK_FREE_FLOOR_FRACTION).floor() as u64
}

/// The most build outputs may take on a volume: a share of it, and never past the capacity left after the free floor.
/// A host clamp on `buildBudget.targets`, not a default.
pub fn target_cache_host_clamp(volume_bytes: u64) -> u64 {
    (volume_bytes - gc_free_floor_for(volume_bytes)).min((volume_bytes as f64 * TARGET_CACHE_VOLUME_FRACTION).floor() as u64)
}

/// The most sccache may take on a volume: a share of it. A host clamp on `buildBudget.sccache`, not a default.
pub fn compiler_cache_host_clamp(volume_bytes: u64) -> u64 {
    (volume_bytes as f64 * COMPILER_CACHE_VOLUME_FRACTION).floor() as u64
}

/// Derived sizing for one host. The two cache sizes are clamps for the volume,
/// not budgets: the budget is `buildBudget`, held to these.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct HostSizing {
    pub cargo_build_jobs: u64,
    pub compile_budget_units: u64,
    pub build_cost_units: u64,
    pub build_concurrency: u64,
    pub capacity_bytes: u64,
    /// The volume's clamp on `buildBudget.targets` ([`target_cache_host_clamp`]).
    pub target_cache_cap_bytes: u64,
    pub gc_free_floor_bytes: u64,
    /// The volume's clamp on `buildBudget.sccache` ([`compiler_cache_host_clamp`]).
    pub compiler_cache_max_bytes: u64,
}

fn err(message: impl Into<String>) -> RkError {
    RkError::coded(ErrorCode::ConfigInvalid, message)
}

/// Build-allocatable memory in whole GiB. Non-positive input falls back to 1 GiB.
fn budget_units(total_memory_bytes: u64) -> u64 {
    let total = if total_memory_bytes > 0 { total_memory_bytes } else { GIB };
    ((total as f64 * BUILD_ALLOCATABLE_MEMORY_FRACTION / GIB as f64).floor() as u64).max(1)
}

/// Every logical CPU, unless build-allocatable memory cannot hold that many jobs at the
/// measured per-job peak.
pub fn derive_cargo_build_jobs(cpus: u64, total_memory_bytes: u64, memory_per_job_bytes: u64) -> u64 {
    let logical = if cpus > 0 { cpus } else { 1 };
    if memory_per_job_bytes == 0 {
        return logical;
    }
    let by_memory = budget_units(total_memory_bytes) * GIB / memory_per_job_bytes;
    logical.min(by_memory).max(1)
}

/// Derives one host's build sizing. Errors use [`ErrorCode::ConfigInvalid`].
pub fn derive_host_sizing(input: &SizingInput) -> RkResult<HostSizing> {
    if input.total_memory_bytes == 0 {
        return Err(err("totalMemoryBytes must be positive"));
    }
    let volume = match input.managed_volume_bytes {
        Some(bytes) if (1..=MAX_SAFE_INTEGER).contains(&bytes) => bytes,
        _ => return Err(err("managedVolumeBytes must be a positive integer")),
    };
    let jobs = match input.cargo_build_jobs {
        Some(jobs) if jobs >= 1 => jobs,
        Some(_) => return Err(err("cargoBuildJobs must be a positive integer")),
        None => derive_cargo_build_jobs(input.cpus, input.total_memory_bytes, input.memory_per_job_bytes),
    };
    let compile_budget_units = budget_units(input.total_memory_bytes);
    let job_memory = jobs.saturating_mul(input.memory_per_job_bytes);
    let build_cost_units = job_memory.div_ceil(GIB).min(compile_budget_units).max(1);
    let gc_free_floor_bytes = gc_free_floor_for(volume);
    let capacity_bytes = volume - gc_free_floor_bytes;
    Ok(HostSizing {
        cargo_build_jobs: jobs,
        compile_budget_units,
        build_cost_units,
        build_concurrency: (compile_budget_units / build_cost_units).max(1),
        capacity_bytes,
        target_cache_cap_bytes: target_cache_host_clamp(volume),
        gc_free_floor_bytes,
        compiler_cache_max_bytes: compiler_cache_host_clamp(volume),
    })
}

/// The host-derived subset of broker bounds, keyed by their `config.json` names.
pub fn host_bounds(sizing: &HostSizing) -> BTreeMap<&'static str, u64> {
    BTreeMap::from([
        ("compileBudgetUnits", sizing.compile_budget_units),
        ("buildCostUnits", sizing.build_cost_units),
        ("buildConcurrency", sizing.build_concurrency),
        ("gcFreeFloorBytes", sizing.gc_free_floor_bytes),
    ])
}

/// Logical CPUs visible to this process, with 1 as the fallback.
pub fn detect_cpu_count() -> u64 {
    std::thread::available_parallelism().map(|n| n.get() as u64).unwrap_or(1)
}

#[cfg(target_os = "macos")]
pub fn detect_total_memory_bytes() -> Option<u64> {
    let mut mib: [libc::c_int; 2] = [libc::CTL_HW, libc::HW_MEMSIZE];
    let mut value: u64 = 0;
    let mut len = std::mem::size_of::<u64>();
    // SAFETY: `mib` names two ints, and `value`/`len` describe a writable u64 buffer.
    let rc = unsafe { libc::sysctl(mib.as_mut_ptr(), 2, (&mut value as *mut u64).cast(), &mut len, std::ptr::null_mut(), 0) };
    (rc == 0 && len == std::mem::size_of::<u64>() && value > 0).then_some(value)
}

#[cfg(all(unix, not(target_os = "macos")))]
pub fn detect_total_memory_bytes() -> Option<u64> {
    // SAFETY: sysconf has no preconditions and only reads system configuration.
    let pages = unsafe { libc::sysconf(libc::_SC_PHYS_PAGES) };
    // SAFETY: as above.
    let page_size = unsafe { libc::sysconf(libc::_SC_PAGESIZE) };
    (pages > 0 && page_size > 0).then(|| pages as u64 * page_size as u64)
}

#[cfg(windows)]
pub fn detect_total_memory_bytes() -> Option<u64> {
    use windows_sys::Win32::System::SystemInformation::{GlobalMemoryStatusEx, MEMORYSTATUSEX};
    // SAFETY: MEMORYSTATUSEX is plain data; zero is a valid starting value before dwLength is set.
    let mut status: MEMORYSTATUSEX = unsafe { std::mem::zeroed() };
    status.dwLength = std::mem::size_of::<MEMORYSTATUSEX>() as u32;
    // SAFETY: `status` is a valid, writable MEMORYSTATUSEX whose dwLength is set as the API requires.
    let ok = unsafe { GlobalMemoryStatusEx(&mut status) };
    (ok != 0 && status.ullTotalPhys > 0).then_some(status.ullTotalPhys)
}
