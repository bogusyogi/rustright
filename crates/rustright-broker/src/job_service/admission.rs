//! Scheduler inputs derived from broker configuration: the compile cost of a root, the Cargo `--jobs`
//! it may be granted, and the live host-memory guard.
//!
//! A root's cost follows its capability: build, test and check/clippy roots cost `build`, `test` and
//! `analysis`, and roots that do not compile stay uncosted. A Cargo build root asks
//! for a range of units instead of a fixed `build`, and a warm check/clippy runs in the cheap pool
//! (interface item 15) charged at its warm plan (Step 1B, item 21): its share of the budget is its
//! charge and its job count. One unit is one GiB is one Cargo job
//! (`host_sizing::MEASURED_BUILD_MEMORY_PER_JOB_BYTES`), so the scheduler grant is the job count.
//!
//! Total jobs across running roots are bounded by the compile budget, which is memory, not CPU. A flexible
//! build can therefore run beside another on a host with fewer CPUs than granted jobs. That oversubscription
//! (a 12-job build beside a 6-job test on 12 CPUs) is accepted.

use std::sync::Arc;

use rustright_config::config::Bounds;
use rustright_config::host_sizing::MEASURED_BUILD_MEMORY_PER_JOB_BYTES;
use rustright_policy::{compile_class, CommandClassification};
use rustright_protocol::parse_cargo_jobs_argv;
use rustright_scheduler::{derive_compile_costs, CostRange, HostMemoryFn, SchedulerConfig};

/// Cargo jobs when `defaults.cargoBuildJobs` is unset.
pub(crate) const DEFAULT_CARGO_BUILD_JOBS: u32 = 4;
/// Fewest jobs a flexible root (a build, or a warm check/clippy) is granted, whatever its preferred count.
const MIN_FLEXIBLE_JOBS: u32 = 2;

/// Scheduler settings from `bounds`. The memory guard is always wired: a host without a reading
/// (`probe` returns `None`) is never blocked by it, and it keeps `memory_reserve` bytes free for the rest of the host.
///
/// With a compile-token pool of `tokens` (interface item 21) the build lane admits up to the pool's size, since a root cannot compile
/// without a token, and `bounds.buildConcurrency` no longer applies; without one it keeps `buildConcurrency`.
pub(crate) fn scheduler_config(bounds: &Bounds, probe: HostMemoryFn, tokens: Option<u32>, memory_reserve: Option<u64>) -> SchedulerConfig {
    SchedulerConfig {
        control_concurrency: bounds.control_concurrency.unwrap_or(4).max(1) as u32,
        // The cheap pool (interface item 15): warm check, clippy, doc and rustdoc roots, beside the build slots.
        analysis_concurrency: cheap_pool_concurrency(bounds),
        workspace_write_concurrency: bounds.workspace_write_concurrency.unwrap_or(4).max(1) as u32,
        build_concurrency: tokens.unwrap_or_else(|| bounds.build_concurrency.unwrap_or(3).max(1) as u32).max(1),
        compile_budget: bounds.compile_budget_units.map(units),
        cost_unit_bytes: Some(MEASURED_BUILD_MEMORY_PER_JOB_BYTES),
        host_available_memory: Some(probe),
        memory_reserve_bytes: memory_reserve,
        ..SchedulerConfig::default()
    }
}

/// Free memory the OS can hand out now: reclaimable-aware on macOS, available physical memory on Windows,
/// unknown elsewhere. Unknown never blocks admission.
pub(crate) fn live_memory_probe() -> HostMemoryFn {
    Arc::new(|| rustright_process::host_available_memory_bytes().ok())
}

fn units(value: u64) -> u32 {
    u32::try_from(value).unwrap_or(u32::MAX)
}

/// What a root asks of the scheduler and how its grant maps onto Cargo's job count.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) struct CostPlan {
    /// `None` for roots that do not compile, or when no compile budget is configured.
    pub cost: Option<CostRange>,
    /// The granted units are this root's `--jobs`; otherwise it runs with `configured_jobs`.
    pub grants_jobs: bool,
    pub configured_jobs: u32,
}

impl CostPlan {
    /// Cargo jobs for a root granted `granted` units.
    pub(crate) fn jobs(&self, granted: Option<u32>) -> u32 {
        match (self.grants_jobs, granted) {
            (true, Some(units)) => units,
            _ => self.configured_jobs,
        }
    }
}

/// A plan for a host with a compile-token pool (interface item 21): the root's width comes from the tokens it gets, so the budget charges
/// only its minimum, which the scheduler raises to the root's measured peak. A fixed cost is unchanged.
pub(crate) fn pooled(plan: CostPlan) -> CostPlan {
    CostPlan { cost: plan.cost.map(|cost| CostRange::fixed(cost.min)), ..plan }
}

/// Whether a root is a Cargo `check` or `clippy`: the compile roots that may run as warm analysis.
pub(crate) fn is_analysis_root(shim: &str, capability: &CommandClassification) -> bool {
    shim == "cargo" && compile_class(capability) == Some("ANALYSIS")
}

/// A count the command line names itself (`-j N`, `-jN`, `--jobs N`, `--jobs=N`), usable or not.
fn explicit_jobs_flag(argv: &[String]) -> Option<String> {
    parse_cargo_jobs_argv(argv)
}

/// A usable count the command line names itself, if any.
fn explicit_jobs(argv: &[String]) -> Option<u32> {
    explicit_jobs_flag(argv).and_then(|raw| raw.trim().parse::<u32>().ok()).filter(|&n| n > 0)
}

/// A flexible root's range, clamped to the budget: `min..=preferred` jobs, or exactly the command line's own count.
fn flexible(budget: u32, min: u32, configured_jobs: u32, argv: &[String]) -> CostPlan {
    let (min, preferred) = match explicit_jobs(argv) {
        Some(n) => (n, n),
        None => (min.min(configured_jobs), configured_jobs),
    };
    CostPlan { cost: Some(CostRange { min: min.min(budget), preferred: preferred.min(budget) }), grants_jobs: true, configured_jobs }
}

/// How many roots the cheap pool runs at once: `analysisConcurrency` (default 10), never more than the compile budget's units, so the pool's
/// width times its concurrency never exceeds one budget (audit R01: budget 4 with concurrency 10 let ten one-job roots run).
pub(crate) fn cheap_pool_concurrency(bounds: &Bounds) -> u32 {
    let configured = u32::try_from(bounds.analysis_concurrency.unwrap_or(10).max(1)).unwrap_or(u32::MAX);
    match bounds.compile_budget_units.filter(|&b| b > 0).map(units) {
        Some(budget) => configured.min(budget.max(1)),
        None => configured,
    }
}

/// Plans a warm check/clippy (BROKER-CONTRACT D3): a flexible costed root like a build, asking for 2 to
/// `cargoBuildJobs` units, granted atomically by the scheduler and run as that many Cargo jobs. An explicit
/// `--jobs`/`-j` fixes both ends. `None` without a compile budget: there is no uncosted warm path (E5; a managed broker
/// does not start without a budget), so such a check runs as a cold root.
///
/// A warm root in the cheap pool (interface item 15) is charged its warm plan's units and runs with `configured_jobs`. That width is
/// the pool's share of the budget, `compile budget / cheap_pool_concurrency` (at least 1, and the concurrency never exceeds the budget):
/// the whole cheap pool together never runs more Cargo jobs than one compile budget (audit F02: ten warm roots at `cargoBuildJobs` 20
/// could ask for 200).
///
/// A command line `--jobs`/`-j` beats the broker's `CARGO_BUILD_JOBS` in Cargo, so the cap cannot narrow it. A root whose `-j` is above
/// its share, or is not a positive count Cargo would use as given, therefore gets no warm plan (`None`) and runs as a costed root in the
/// compile budget, charged for its width by [`plan_cost`] (audit R01).
pub(crate) fn plan_warm_analysis(bounds: &Bounds, cargo_build_jobs: Option<u64>, argv: &[String]) -> Option<CostPlan> {
    let budget = bounds.compile_budget_units.filter(|&b| b > 0).map(units)?;
    let pool_width = (budget / cheap_pool_concurrency(bounds)).max(1);
    let configured_jobs = match (explicit_jobs_flag(argv), explicit_jobs(argv)) {
        (None, _) => cargo_build_jobs.map_or(DEFAULT_CARGO_BUILD_JOBS, units).max(1).min(pool_width),
        (Some(_), Some(jobs)) if jobs <= pool_width => jobs,
        (Some(_), _) => return None,
    };
    Some(flexible(budget, MIN_FLEXIBLE_JOBS, configured_jobs, argv))
}

/// Why a warm-eligible root got no warm plan, for its receipt: no compile budget, or a `-j` the cheap pool cannot hold (audit R01).
pub(crate) fn no_warm_plan_reason(bounds: &Bounds) -> &'static str {
    if bounds.compile_budget_units.filter(|&b| b > 0).is_none() {
        "no-compile-budget"
    } else {
        "explicit-jobs-above-cheap-width"
    }
}

/// Plans the cost of one root. `cargo_build_jobs` is `defaults.cargoBuildJobs`.
///
/// A Cargo build-class root asks for `preferred = cargoBuildJobs` and can start with
/// `max(2, preferred / 4)`. An explicit `--jobs`/`-j` on its command line fixes both ends to that count.
/// Both are clamped to the budget. Test, check/clippy and non-Cargo build roots keep their fixed costs, raised to the width an explicit
/// `-j` asks for (the whole budget when it is not a count).
pub(crate) fn plan_cost(bounds: &Bounds, cargo_build_jobs: Option<u64>, shim: &str, capability: &CommandClassification, argv: &[String]) -> CostPlan {
    let configured_jobs = cargo_build_jobs.map_or(DEFAULT_CARGO_BUILD_JOBS, units).max(1);
    let uncosted = CostPlan { cost: None, grants_jobs: false, configured_jobs };
    let Some(class) = compile_class(capability) else {
        return uncosted;
    };
    let Some(budget) = bounds.compile_budget_units.filter(|&b| b > 0).map(units) else {
        return uncosted;
    };
    let Ok(costs) = derive_compile_costs(budget, Some(bounds.build_cost_units.map_or(budget, units))) else {
        return uncosted;
    };
    let fixed = |units: u32| CostPlan { cost: Some(CostRange::fixed(units)), ..uncosted };
    // A command line `-j` beats the broker's `CARGO_BUILD_JOBS`, so an analysis or test root that names one is charged for that width
    // (never less than its class cost, never more than the whole budget), and one whose `-j` is not a count (Cargo's default: every
    // core) is charged the whole budget (audit R01: a `-j20` clippy was charged the analysis cost, about a third of the budget).
    let width = |class_cost: u32| match (explicit_jobs_flag(argv), explicit_jobs(argv)) {
        (None, _) => class_cost,
        (Some(_), Some(jobs)) => jobs.max(class_cost).min(budget),
        (Some(_), None) => budget,
    };
    match class {
        "ANALYSIS" => fixed(width(costs.analysis)),
        "TEST" => fixed(width(costs.test)),
        // An adapter root (pnpm, Tauri, SwiftPM, ...): no history yet, so a documented fraction of the budget, never the whole build cost (BROKER-CONTRACT item 21).
        _ if shim != "cargo" => fixed(adapter_default_units(budget).min(costs.build)),
        _ => flexible(budget, MIN_FLEXIBLE_JOBS.max(configured_jobs / 4), configured_jobs, argv),
    }
}

/// The budget share an adapter root with no recorded peak is charged: a quarter of the compile budget (the budget is 80% of host memory, so about a fifth of
/// the host: 4 GiB of a 24 GiB host's 19), at least one unit. Two adapter roots, with room left for a Cargo root, fit on a 24 GiB host; a fixed charge of the
/// whole build cost (12 GiB there) let only one run.
const ADAPTER_DEFAULT_BUDGET_DIVISOR: u32 = 4;

/// Units an adapter root is charged when no peak is known for its command and workspace.
pub(crate) fn adapter_default_units(budget: u32) -> u32 {
    (budget / ADAPTER_DEFAULT_BUDGET_DIVISOR).max(1)
}

/// The cost an adapter root asks for once its command and workspace have a recorded peak: that peak plus the scheduler's 25% headroom
/// (`memory_need_units`) in whole units, at least one and at most the budget. Without a peak, or without a budget, `planned` stands.
pub(crate) fn adapter_cost(bounds: &Bounds, planned: CostRange, observed_peak_bytes: Option<u64>) -> CostRange {
    let (Some(budget), Some(peak)) = (bounds.compile_budget_units.filter(|&b| b > 0).map(units), observed_peak_bytes) else {
        return planned;
    };
    let with_headroom = u128::from(peak) * 5 / 4;
    let needed = with_headroom.div_ceil(u128::from(MEASURED_BUILD_MEMORY_PER_JOB_BYTES)).max(1);
    CostRange::fixed(u32::try_from(needed).unwrap_or(u32::MAX).min(budget))
}

/// What makes two Cargo roots of one workspace the same command (interface item 20): the command line as requested, without its
/// `-j`/`--jobs` count. Arguments after `--` belong to the program Cargo runs and are kept whole.
pub(crate) fn command_kind(argv: &[String]) -> Vec<&str> {
    let mut kind = Vec::with_capacity(argv.len());
    let mut items = argv.iter();
    while let Some(item) = items.next() {
        if item == "--" {
            kind.push(item.as_str());
            kind.extend(items.by_ref().map(String::as_str));
            break;
        }
        if item == "-j" || item == "--jobs" {
            items.next();
        } else if !(item.starts_with("--jobs=") || (item.starts_with("-j") && item.len() > 2 && item[2..].bytes().all(|b| b.is_ascii_digit()))) {
            kind.push(item.as_str());
        }
    }
    kind
}

/// A compile-only root may lend its permit during a Cargo lock wait; artifact-running roots never do.
pub(super) fn lend_ineligibility(scheduler: &rustright_config::config::SchedulerSection, command: Option<&str>) -> Option<&'static str> {
    if scheduler.lock_wait_return_after_ms == 0 || scheduler.lock_wait_lend_max_units == 0 {
        return Some("lending-off");
    }
    matches!(command, Some("run" | "r" | "nextest")).then_some("runtime-start-undetectable")
}

#[cfg(test)]
mod tests {
    use super::{adapter_cost, adapter_default_units, command_kind, plan_cost};
    use rustright_config::config::Bounds;
    use rustright_config::host_sizing::GIB;
    use rustright_policy::ThinCommandPolicy;
    use rustright_scheduler::CostRange;

    fn argv(items: &[&str]) -> Vec<String> {
        items.iter().map(|item| (*item).to_owned()).collect()
    }

    #[test]
    fn a_command_kind_ignores_only_the_job_count() {
        let plain_argv = argv(&["clippy", "-p", "a", "--features", "x"]);
        let plain = command_kind(&plain_argv);
        for jobs in [vec!["-j", "8"], vec!["-j8"], vec!["--jobs", "8"], vec!["--jobs=8"]] {
            let mut with = argv(&["clippy", "-p", "a"]);
            with.extend(argv(&jobs));
            with.extend(argv(&["--features", "x"]));
            assert_eq!(command_kind(&with), plain, "{jobs:?}");
        }
        assert_ne!(command_kind(&argv(&["clippy", "-p", "a", "--features", "y"])), plain);
        assert_ne!(command_kind(&argv(&["clippy", "-p", "a", "--features", "x", "--target", "x86_64-pc-windows-msvc"])), plain);
        assert_ne!(command_kind(&argv(&["check", "-p", "a", "--features", "x"])), plain);
    }

    fn bounds(budget: u64, build_cost: u64) -> Bounds {
        Bounds { compile_budget_units: Some(budget), build_cost_units: Some(build_cost), ..Bounds::default() }
    }

    fn adapter_plan(bounds: &Bounds) -> super::CostPlan {
        let capability = ThinCommandPolicy::new(&[]).unwrap().classify("cargo", &argv(&["build"])).unwrap();
        plan_cost(bounds, Some(12), "adapter", &capability, &argv(&["build"]))
    }

    #[test]
    fn an_adapter_root_with_no_history_is_charged_a_quarter_of_the_budget_not_the_build_cost() {
        // The 24 GiB Mac: 19 budget units, a build cost of 12 (twelve cores). The adapter was charged 12; two could not run together.
        let mac = bounds(19, 12);
        assert_eq!(adapter_plan(&mac).cost, Some(CostRange::fixed(4)));
        assert!(2 * adapter_default_units(19) <= 19, "two adapter roots fit with room to spare");
        // A Cargo build root keeps its range.
        let capability = ThinCommandPolicy::new(&[]).unwrap().classify("cargo", &argv(&["build"])).unwrap();
        let cargo = plan_cost(&mac, Some(12), "cargo", &capability, &argv(&["build"]));
        assert_eq!(cargo.cost.map(|cost| cost.preferred), Some(12));
    }

    #[test]
    fn the_default_never_exceeds_the_configured_build_cost_and_is_at_least_one_unit() {
        assert_eq!(adapter_plan(&bounds(19, 2)).cost, Some(CostRange::fixed(2)));
        assert_eq!(adapter_plan(&bounds(3, 3)).cost, Some(CostRange::fixed(1)));
        assert_eq!(adapter_default_units(1), 1);
        assert_eq!(adapter_default_units(64), 16);
    }

    #[test]
    fn a_recorded_peak_replaces_the_default() {
        let mac = bounds(19, 12);
        let planned = adapter_plan(&mac).cost.unwrap();
        // 1.6 GiB measured: 2.0 GiB with the 25% headroom, so two units, not four.
        assert_eq!(adapter_cost(&mac, planned, Some(GIB * 8 / 5)), CostRange::fixed(2));
        // A tiny peak still holds one unit; a peak above the budget is held to the budget.
        assert_eq!(adapter_cost(&mac, planned, Some(1)), CostRange::fixed(1));
        assert_eq!(adapter_cost(&mac, planned, Some(40 * GIB)), CostRange::fixed(19));
        // A peak above the default raises the charge: the measurement wins both ways.
        assert_eq!(adapter_cost(&mac, planned, Some(8 * GIB)), CostRange::fixed(10));
        // No peak, or no budget: the plan stands.
        assert_eq!(adapter_cost(&mac, planned, None), planned);
        assert_eq!(adapter_cost(&Bounds::default(), planned, Some(8 * GIB)), planned);
    }

    #[test]
    fn arguments_after_the_separator_are_kept_whole() {
        assert_ne!(command_kind(&argv(&["test", "--", "-j", "2"])), command_kind(&argv(&["test", "--"])));
        assert_eq!(command_kind(&argv(&["test", "--", "-j", "2"])), ["test", "--", "-j", "2"]);
    }
}
