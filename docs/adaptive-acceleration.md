# Adaptive acceleration: RustRight as a resource-aware Rust build accelerator

Status: design, 25 October 2026. Nothing here is installed or measured on the Mac or the Dell. The only code is the
P0 harness, `scripts/bench_linkers.py` (section 6). Based on `trustedGate` as landed in `22540a9`; the branch name this note once cited is stale.

## 1. Three responsibilities, kept apart

| Responsibility | Owner | What it decides |
|---|---|---|
| **Orchestration** | RustRight (exists) | Command policy, admission, scheduling, workspace identity and generations, cache lifecycle, telemetry, receipts |
| **Compilation acceleration** | External tools, selected by RustRight | Which frontend, codegen backend, linker and incremental mode one admitted job uses |
| **Correctness verification** | RustRight (new, section 5) | Which *result state* a job's outputs carry, and whether a stored state still holds for the current source |

Rules that follow from the split:

- RustRight never writes a compiler, never maintains a rust-analyzer fork, and never distributes builds.
- An accelerator is a *strategy* the broker selects from host config. A request can never select one by RUSTFLAGS,
  `--config` or wrapper variables: the policy already refuses those (`rustright-policy/src/request.rs`
  `is_redirect_argument`, `environment.rs` `MANAGED_RUST_ENVIRONMENT_KEYS`).
- A faster strategy may lower the *state* of a result, never silently. The default required state is
  `RUSTC_VERIFIED`, so default behaviour does not change until a request asks for less.

## 2. Findings (sources fetched 25 October 2026)

### 2.1 rustd and ra-jit (now "blaze")

Both repositories exist and were cloned for this audit (`git clone --depth 50`, plus a blob-less full history of
ra-jit):

- rustd: <https://github.com/DioxusLabs/rustd> (HEAD `ebcd234`, 2026-10-21, 70 commits, first 2026-10-18).
- ra-jit: <https://github.com/indexable-inc/ra-jit> (HEAD `d44ef98`, 2026-10-25, 1,776 commits on `main`). Renamed
  **blaze** on 2026-10-24 (README: "blaze was called ra-jit until 2026-10-24; `cargo ra-jit` still works"); its
  README now links `github.com/indexable-inc/blaze`.

**Claim "ra-jit's README credits rustd as the project it forked": substantively true, wording inexact.**

- The README's Credits section says: "[rustd](https://github.com/DioxusLabs/rustd) (DioxusLabs), whose code blaze
  includes". It does not use the word "fork".
- Git history shows a code import, not a git fork. ra-jit has its own root, `97edc45` "Initial commit"
  (2026-10-19), an independent prototype. On 2026-10-20 `8e36725` "README: unmaintained, point to rustd" and
  `0d97d8b` (README: rustd "was published at almost the same time ... we weren't aware of it ... you should probably
  use that instead"), then `331329d` "Remove the first prototype; it stays at tag `prototype`", `fb51503` "Import
  rustd (DioxusLabs/rustd), MIT OR Apache-2.0", and `10afe0f` "Rename rustd to ra-jit throughout (rustd stays
  credited)". rustd's commits are not ancestors of ra-jit's `main` (`git merge-base --is-ancestor 4304c80 HEAD`
  is false). Today's blaze is rustd's code base imported and developed further.
- GitHub's fork metadata could not be read from this session (API scoped). Not claimed either way.

| | rustd (DioxusLabs) | blaze / ra-jit (indexable-inc) |
|---|---|---|
| Frontend | rust-analyzer (parser, name resolution, inference, MIR, monomorphisation, const eval) on a vendored, patched submodule; layout from rustc's `rustc_abi` copied from 1.99.0 | same base (imported), vendored rust-analyzer as a git subtree |
| Codegen | Cranelift (released binaries) or LLVM 20 (`--features llvm`); each function compiled alone, no cross-function inlining | Cranelift default, LLVM tiers; adds codegen units (`RA_JIT_UNITS=1`, off by default), PGO |
| Linking | full link, or *splice* changed functions into the existing executable | writes new functions "into the program cargo already built" |
| Daemon protocol | one daemon per user on a Unix socket (dir 0700, socket 0600, other users refused); requests and answers are one JSON object per line; one worker per project (`rustd <project> --socket <path>`); exits after 30 min idle | same architecture (`ra-jit <project> --socket <path>`) |
| Store | compiled functions by content hash in `~/.cache/rustd/store` (8 GiB cap), optional S3 remote; git worktrees of one repository share one database | same lineage |
| Toolchain | exactly Rust **1.99.0** + `rust-src` (must agree with rustc on symbol names, layout, unstable ABI) | builds with 1.99.0 "whatever toolchain the project pins"; nightly features fail |
| Platforms | Linux x86-64/AArch64, macOS arm64; `cargo rustd` "has not been built or run on Windows" | macOS Apple silicon and Linux; "On Windows every build is cargo's" |
| Unsupported | no borrow checker, no rustc diagnostics (rust-analyzer's wording), no release-grade optimisation; refuses `--benches`/`--all-targets`, `lto`, multiple `--target`, JSON `--message-format`, `-Z`, another `RUSTC_WORKSPACE_WRAPPER`, dylib crates, Windows staticlib; `sym` operands in non-naked `asm!`, some variadic definitions, vectors in a C ABI; build scripts and proc macros stay with cargo/rustc | 0.1.0 has no borrow checker; `main` "finds about two thirds of rustc's borrow errors"; unsupported code **falls back to cargo** |
| Fallback | "It never falls back": an uncompilable function fails the build | falls back to cargo; `cargo blaze status` counts fallbacks |
| Maturity | "a prototype, published for the first time. Nobody outside the project has used it"; "written largely with AI assistance"; a fuzzer found 21 problems, mostly miscompiles; 4 known differences open | v0.1.0, "It's young. Keep `cargo check` or your CI as the final word"; "trades memory for speed: a few GB for a small project" |
| Global switch | `rustd enable` writes `build.rustc-workspace-wrapper` into `~/.cargo/config.toml` | `cargo blaze` / `blaze build` |
| Licence | MIT OR Apache-2.0 | MIT OR Apache-2.0 |
| Speed claims (theirs, not reproduced) | 4.2x to 10.6x on a 200-crate generated workspace, 1.3x on a wide signature edit; first builds slower than cargo (nushell 66 to 90 s vs 43 s) | README: edits "10× faster on macOS arm64, 24× faster on Linux aarch64 and 11× faster on Linux x86-64" vs `cargo build` |

Consequences for RustRight:

1. Neither tool produces a rustc-verified result (no or partial borrow checking, rust-analyzer diagnostics). Every
   output is `FAST_UNVERIFIED` (section 5), and a rustc run is still required behind it.
2. Both pin rustc 1.99.0. A workspace pinned elsewhere by `rust-toolchain.toml` cannot use them without breaking the
   repository's toolchain rule. Selection must check the toolchain match first.
3. The Dell (Windows) gets no fast frontend from either today.
4. Both write into or beside cargo's executable (splice). They must get their own generation leaf, never the
   rustc-owned target, or a rustc-verified artifact could be overwritten by an unverified one.
5. `rustd enable` edits the user's Cargo config and sets a workspace wrapper the broker refuses; never enable it on a
   managed host.
6. The daemons hold gigabytes outside any broker job; the scheduler must account for them (section 4, C).

### 2.2 The Rust project's 2026 fast-build roadmap

Source: <https://goals.rust-lang.org/2026/roadmap-fast-builds.html> ("Fast Builds"; contact Rémy Rakic; task owners
bjorn3, Noah Lev, Nicholas Nethercote, Vadim Petrochenkov, wg-parallel-rustc, ywxt).

| Claim | Verdict | What the page says |
|---|---|---|
| Relink-Don't-Rebuild (RDR) | **Verified** | Goal, timespan 2026: "Avoid rebuilding downstream crates when only function bodies change, cutting rebuild times by 5-10x for common changes" |
| Wild incremental linking | **Verified** | Goal "Incremental, efficient linking with Wild", timespan "2026 and beyond"; Wild "can help RDR be more effective" |
| Crate slicing | **Verified, not 2026** | Listed with timespan **Future**: "Don't compile the entire crate, just the parts you need"; "will require rearchitecting the compiler" |
| End-to-end incremental | **Verified as a theme, not a listed goal** | Prose section "End-to-end Incremental Compilation"; the listed goal is "Incremental Systems Rethought" (2026) |
| Shared artifacts across check/build/test | **Verified as a theme, not a listed goal** | Prose section "Shared artifacts across compilation modes" (`cargo check` work redone by `build`/`test`) |
| Also listed (not in the claim) | | TPDE backend option (2026), Cranelift performance (2026, funded), parallel front end (2026), polymorphic codegen experiment (2026), better build parallelisation (Future) |

Delivery dates and stabilisation of any of these are **UNVERIFIED**: the page is a plan, not a release note.

### 2.3 Observed on this audit host (Linux x86-64, rustc 1.98.0)

- The default linker is already LLD: a default `cargo build` binary's `.comment` reads `Linker: LLD 22.1.8`
  (rust-lld). On Linux x86-64 the "lld vs platform linker" question is mostly answered upstream; on macOS (ld64/ld-prime)
  and Windows MSVC (`link.exe`) it is not, and must be measured there.
- `rustup component list` for 1.98.0 stable shows no Cranelift codegen component. Cranelift via rustc on stable is
  **UNVERIFIED**; plan as nightly-only until shown otherwise.
- Wild on Mach-O: **UNVERIFIED** (not audited). Per the brief, measure the platform linker and lld first.

## 3. Where each piece plugs into RustRight

| Concern | Existing code (crate, file, type) | Change |
|---|---|---|
| Request policy | `rustright-policy`: `request.rs` (`is_redirect_argument`, `is_redirect_config`), `environment.rs` (`MANAGED_RUST_ENVIRONMENT_KEYS`, `is_forbidden_request_environment`), `build_rules.rs` | none: strategies come from host config, never from the request |
| Protocol | `rustright-protocol/src/request.rs`, `response.rs` | P4: optional `requiredState` on a root request (default `rustc-verified`); `result` block in the receipt |
| Admission and scheduling | `rustright-scheduler`: `Scheduler`, `Request` (`cost_range`, `observed_peak`, `exclusive`, `unmetered`), `Lane`, `derive_compile_costs`, `memory_need_units` | P3: a resident daemon is a long-lived `Request` holding units sized from its observed RSS |
| Job service | `rustright-broker/src/job_service/service.rs` (`JobService`), `admit.rs`, `admission.rs`, `limits.rs`, `test_run.rs` | P1: resolve a `Strategy` after admission, before environment assembly |
| Environment assembly | `rustright-cache/src/attribution.rs` `ThinCache::prepare` (sets `CARGO_HOME`, `CARGO_BUILD_JOBS`, `CARGO_INCREMENTAL=0` for `release`, `RUSTC_WRAPPER`=sccache, `SCCACHE_BASEDIRS`) | P1: the strategy adds its linker/backend settings here, recorded in the receipt |
| sccache | `rustright-cache`: `thin_cache.rs` (`CacheConfig`, strict no-fallback admission), `gateway.rs`, `telemetry.rs` | none; note sccache skips incremental crates and linker-invoking crates |
| Workspace identity, generations | `rustright-state`: `ThinState`, `Workspace`, `Layout`, `lifecycle.rs` (`mark_running`, `mark_resident`, `rotate`, `record_last_good_build`), `model.rs` (`LastGoodBuild`, `Leaf`, `Adoption`) | P2: a separate leaf for fast-path outputs; P3: worktree sharing stays an RR4 experiment |
| Warmth | `job_service/warmth.rs` (`classify`, `cargo_lock_digest`) | reused for the state binding (lockfile digest, toolchain identity) |
| Check admission | `job_service/check_admission.rs` (`CheckState::evaluate`, `tree_of`, `Gate`, `Outcome::block`) | reused: the result state binds the same `treeId` (section 5) |
| Provenance | `job_service/attestation.rs` (`AttestationKey`), `rustright-protocol/src/attestation.rs`, `docs/contracts/attested-runs.md` | P4: signs `RELEASE_VERIFIED` records |
| Telemetry, forecasts | `rustright-process/src/resource_telemetry.rs` (`summarize_build_resources`), `job_service/observed_peaks.rs` (`peak_key(workspace, class, profile)`), `job_service/forecast.rs` (`DurationForecast`), receipt `resources.peakRssBytes` | P5: add the strategy id to both keys |
| Disk | `rustright-state` `gc.rs`, `storage/`, `rustright storage report` | P3: daemon stores (rustd 8 GiB) counted in the build budget |

## 4. Work items

- **A. Adaptive strategy.** A `Strategy` = {frontend: `rustc` or `daemon:<tool>@<version>`, codegen: `llvm` or
  `cranelift`, linker: `platform`, `lld`, `mold` or `wild`, incremental: on/off}. Each strategy declares the best
  state it can produce. The broker picks only among strategies whose state is at least the request's
  `requiredState`; with none eligible it runs rustc. It never downgrades without the request saying so, and the
  receipt names the strategy and the state.
- **C. Unified resource accounting.** Count daemon RSS and store bytes inside the same scheduler units and build
  budget as Cargo jobs. The broker starts and stops daemons (idle timeout from config), so nothing runs unaccounted.
- **D. Explicit result states.** Section 5.
- **E. Measurement-driven selection.** Section 6 measures; P5 selects from recorded history.

## 5. Result states (D)

### 5.1 The states

| State | Produced by | Meaning |
|---|---|---|
| `FAST_UNVERIFIED` | any strategy whose frontend is not rustc (blaze, rustd), or any run that skipped part of rustc's analysis | runnable output for the edit loop; says nothing about rustc accepting the code |
| `RUSTC_VERIFIED` | rustc of the bound toolchain completed analysis (type check, borrow check, configured lints) for every crate of the bound selection, exit 0 | rustc accepts this source for this key; codegen backend recorded (LLVM or Cranelift) |
| `RELEASE_VERIFIED` | `RUSTC_VERIFIED` with the `release` profile, LLVM codegen, the configured release linker, no fast-path artifact in the graph, a clean tree (`treeId` = `HEAD^{tree}`, commit recorded), and a passed check-admission verdict from a **host-pinned** gate (`trustedGate`) for the same `treeId` | eligible for the release path; signed |

Tests passing is an attribute (`tests: passed | failed | not-run`), not a state.

### 5.2 What binds a state

A record is stored under `keyDigest` = sha256 of the canonical JSON of:

| Input | Source |
|---|---|
| `treeId` | `check_admission.rs` `tree_of`: the working tree as `git add -A` would stage it (uncommitted edits count, ignored files do not) |
| `commit` | `HEAD` when `treeId` is HEAD's tree, else null |
| `selection` | normalised packages, target kinds, `--features`/`--all-features`/`--no-default-features` from the argv |
| `profile` | the resolved Cargo profile name |
| `target` | the explicit `--target`, else the host triple of the bound rustc |
| `toolchain` | the broker's registered toolchain identity (as in `LastGoodBuild.toolchain`) plus `rustc -vV` commit-hash |
| `lockfile` | `warmth.rs` `cargo_lock_digest` |
| `configDigest` | sha256 of every Cargo config file Cargo reads for this workspace that lies outside the tree (managed `CARGO_HOME`), plus the broker-injected compile environment except `RUSTC_WRAPPER` (sccache does not change output) |
| `strategy` | the strategy id (frontend, codegen, linker, incremental) |

The record holds the inputs, the state, the job id, the receipt digest and a time. `RELEASE_VERIFIED` records carry
the attestation envelope.

### 5.3 How stale validation is rejected

- **Source moved during the build.** `treeId` is computed before the compile (check admission already does) and
  again after. If they differ, no record is written and the receipt says `result.state: null, reason:
  source-changed-during-build`.
- **Consumer check.** A consumer (release, `right-release`, an agent's "done" claim) asks the broker to verify a
  required state for a workspace and selection. The broker recomputes every input of 5.2 *now* and looks up that
  `keyDigest`. A miss returns `RK_STATE_STALE` naming the inputs that differ from the newest record for that
  workspace (for example `treeId`, `toolchain`). There is no tolerance window and no "close enough".
- **No promotion.** A state is only ever written by the run that produced it. `FAST_UNVERIFIED` is never upgraded;
  `RUSTC_VERIFIED` becomes `RELEASE_VERIFIED` only through its own release run with a trusted-gate verdict.
- **No shared target.** Fast-path outputs live in their own generation leaf, so a `RUSTC_VERIFIED` record can never
  describe bytes a daemon later spliced.
- **Lifetime.** Records die with their generation (`rotate`, eviction) and on toolchain change; the GC removes them
  with the generation.

### 5.4 Relation to the check-admission receipt

Check admission (`check_admission.rs`) judges a tree *before* a compile: verdict cached per (repository, `treeId`,
gate fingerprint), receipt block `check` {`status`, `treeId`, `commit`, `gate` {`path`, `sha256`, `trusted`}}. The
result state judges the compile *after* it, on the same `treeId`. The receipt gains a `result` block {`state`,
`keyDigest`, `inputs`, `strategy`}. `RELEASE_VERIFIED` requires both on one `treeId`: `check.status == passed` with
`check.gate.trusted == true`, and a release rustc run. A repository-installed (untrusted) gate can never contribute to
`RELEASE_VERIFIED`.

## 6. P0 benchmark protocol

### 6.1 Metrics

| Metric | How |
|---|---|
| Time to first useful result | edit, then `cargo check` (later: the fast frontend's build), wall clock |
| Time to rustc-verified result | edit, then `cargo build` (and `cargo test --no-run` with `--tests`), wall clock |
| Peak combined memory | rustright runner: receipt `resources.peakRssBytes`; cargo runner: sampled sum of the build's process tree RSS (Unix). Daemons, once in use, add their own RSS (P3) |
| Total managed disk | rustright runner: `rustright storage report` before and after; cargo runner: logical and allocated bytes of each variant's target directory |

Also kept: the receipt's `runMs`, `lockWaitMs`, and `check` time and `cached` flag, so queue wait and gate time can be
separated from compile time.

### 6.2 The harness

`scripts/bench_linkers.py` (Python 3 standard library only; tests: `python3 -m unittest discover -s scripts -p
'test_*.py'`). Per variant it runs: (cargo runner only) a cold build (the contract requires the benchmark to use the repository's managed generation target, never a fresh target directory, BROKER-CONTRACT.md §12; the current harness still makes a fresh one); one no-op build;
then `--repeat` times: edit then `check`, edit then `build`, and with `--tests` edit then `test --no-run`. It writes
one JSON document (`schema: rustright.bench-linkers.v2`) with host facts (system, CPUs, git HEAD and dirtiness, and
for the cargo runner `rustc -vV`), every step's argv, exit code and wall time, and medians.

- `--edit-mode touch` (default) rewrites the same bytes with a new mtime: Cargo recompiles the crate, the tree id does
  not change, so the check-admission verdict is cached and gate time stays out of the loop. `append-comment` is a
  real content change; through the broker each one is a new tree and runs the gate (its time is recorded separately).
- The harness refuses a managed workspace (audit GB-87): any git checkout under `--runner rustright` (the broker would
  run on an edited primary checkout, not on a selected commit), and any git checkout on a host with a RustRight broker
  installed (plain cargo there bypasses the commit gate). The refusal comes before anything is written or spawned.
  Elsewhere an edit is applied only over the bytes the harness read and restored only if the file still holds what the
  harness wrote; a concurrent edit is kept byte for byte and stops the run. Every command runs in its own process group
  with `--step-timeout` (default 3600 s; the tree is killed and reaped), keeps only the last 64 KiB of output, and a broker
  receipt that does not parse, names another request or ended unsuccessfully is never a measurement. The report records
  every step's argv and cache state (cold or warm) and each stage's samples with their spread (`spread`).
- A measurement of a managed repository is not run by this script. The Mac and Dell commands in 6.3 are retired until the
  installed gate drives a selected committed revision through persistent output and cache and signed stage timings.
- Under the rustright runner only `default` runs: linker variants need RUSTFLAGS, which the broker refuses. Linker
  comparison is a cargo-runner job on a host where plain cargo is allowed (CI runners, a Linux server), or waits for
  P1 to let the broker select the linker.
- A variant whose linker is not installed (`ld.lld`, `ld64.lld`) is recorded `unavailable`, not failed. A workspace
  whose `.cargo` config sets `rustflags` is refused for flag variants unless `--allow-rustflags-override` (an env
  RUSTFLAGS replaces config rustflags).

### 6.3 Workloads and commands

Workloads: CodeRight, HeardRight, RustRight. Per workload pick, once, the file on the crate that most builds wait
for (`--edit-file`, `--package`) and keep it for every run; it is recorded in the JSON. Checkout paths below follow
the hosts' `D:` convention and are assumptions: use the primary checkout of each.

Mac and Dell (through the broker): retired (audit GB-87). `python3 scripts/bench_linkers.py --runner rustright --workspace <checkout>` now exits 2 with "refusing a managed workspace" and does nothing. The measurement is to be redesigned around an explicitly selected committed revision run through the installed gate, with the broker's own persistent output and cache and the signed stage timings of each run; no new worktree, clone or cold-cache exception is part of it.

Linker comparison (cargo runner, on a host where plain cargo is allowed, for example a CI job on `macos-latest` or
`windows-latest`; never on the Mac or the Dell, where every cargo goes through RustRight):

```sh
python3 scripts/bench_linkers.py --runner cargo --workspace . --scratch "$RUNNER_TEMP/bench" \
  --variants default,lld --repeat 5 --out "$RUNNER_TEMP/bench-linkers.json"
```

Run each workload on an idle host (`rustright quiet` lease for timing-sensitive work, see `using-the-broker.md`),
with a warm target from one prior build, and report medians with min and max.

## 7. Phases

| Phase | Work | Done when |
|---|---|---|
| **P0** benchmark | harness (this change); baseline runs | JSON for CodeRight, HeardRight and RustRight on the Mac and the Dell, rustright runner, `--repeat 5 --tests`; a cargo-runner linker comparison (default vs lld) on macOS and Windows CI; medians tabulated in this doc with the commit and toolchain they came from |
| **P1** broker-controlled backend interface | `Strategy` in host config (`acceleration` section, validated like `buildRules`); resolved in the job service and applied in `ThinCache::prepare`; recorded in the receipt; observed-peak and forecast keys include it | a host can switch the linker for one listed repository; default strategy is byte-for-byte today's environment (a test asserts it); a missing tool refuses the job (`RK_STRATEGY_UNAVAILABLE`), never falls back silently |
| **P2** fast dev | one daemon strategy (blaze or rustd, chosen on P0 data) for macOS arm64 only, opt-in per request (`requiredState: fast-unverified`), own generation leaf, rustc `check` queued behind it at low priority | edit loop on one workload faster than P0's median by a stated margin; every fast receipt says `FAST_UNVERIFIED`; a later rustc run is still required for `RUSTC_VERIFIED`; toolchain mismatch refuses the strategy |
| **P3** shared state | daemon as broker-owned resident (units from observed RSS, idle stop), store bytes in the build budget | peak combined memory and total managed disk reported with daemons included; no admission exceeds the memory budget with a daemon resident |
| **P4** revision-bound verification and provenance | `result` block, records keyed per 5.2, `RK_STATE_STALE`, `RELEASE_VERIFIED` signed and tied to a trusted-gate verdict | tests: a one-byte edit after a verified build makes the state stale; a changed toolchain or lockfile does too; a source change during a build writes no record; an untrusted gate never yields `RELEASE_VERIFIED` |
| **P5** automatic selection | pick the strategy with the lowest forecast time whose state meets `requiredState` and whose memory need fits, from P1 to P4 history | selection explained in the receipt; it never picks a lower state than requested; it beats the fixed default on the P0 workloads |

Not planned: a new compiler or backend, a rust-analyzer fork of our own, distributed or remote-cache compilation
beyond today's sccache and the existing Mac-to-Windows remote jobs.
