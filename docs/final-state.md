# RustRight final state: broker, cache, linker

> **Historical proposal, not the current design.** Written on 4 November 2026 against HEAD `bebfe52`. It was superseded by the reset of 7 November (#235) and by `docs/BROKER-CONTRACT.md` as it stands today. It is kept, with the three surveys of the same date under `docs/research/`, as a record of what was proposed. Nothing here is a rule.

Status: design, 4 November 2026, written against HEAD `bebfe52` and the three surveys under `docs/research/` (every upstream fact below names its survey section; the surveys name the URL and the fetch date). Nothing here is built, installed or measured unless a row says so and names the evidence. Where this document and `docs/BROKER-CONTRACT.md` or `decisions.md` disagree, those win and this document is corrected.

## 0. The thesis in one paragraph

Adrian's locked decisions fix the shape of every build: one target per workspace, always warm, never a second target or copy (decisions.md 2026-11-04); release profile only, `CARGO_INCREMENTAL=0` on every compiling job (interface item 17); one build per workspace, workspaces in parallel (item 20); one compile-token pool per host at 80% of its CPUs with memory admission and a throttle (item 21); every build enters through the gate's commit snapshot after Class A (D1, item 24); the request never sets a compiler flag. Under those rules an edit costs exactly four things: **the broker's admission and bind**, **Cargo's freshness scan**, **a non-incremental release compile of the dirty closure**, and **one link**, followed by the post-run checks. The compiler's own work is fixed by the toolchain. So "fastest" means: a control plane that adds nothing measurable, a compiler cache that turns every repeated compile into a hit, links that use the fastest linker each host can verify, and a scheduler that keeps every token and every byte of memory busy without ever exceeding 80%. Everything the surveys found that needs a second target, a dev profile, incremental state, a nightly flag or a daemon that is not rustc is recorded as excluded, with the reason, in section 7.

## 1. Where the time goes today

From `docs/audits/broker-2026-11-04/MEASUREMENTS.md` (baseline 2026-11-04, Dell `46fe400` and Mac `f5901ef`, then the cohorts installed that day):

| Stage | Dell | Mac | Note |
|---|---|---|---|
| Trivial job end to end, p50 | 104 ms (cohort `bceb4b6`) | 176 to 288 ms | the control plane's floor |
| Queue wait, production 24 h, p50 / p95 | 1.5 s / 225 s | 1 ms / 12.5 s | clippy p95 394 s and check p95 418 s on the Dell before the repairs |
| Run, p50 / p95 | 2.2 s / 55.6 s | 1.0 s / 12.9 s | |
| Gate compile of this repository | 330 to 368 s cold, 73 s cached | 117 to 153 s cold, 48 s cached | |
| sccache, 24 h, Rust hits / misses | 73 / 2,634 (2.7%) | 0 / 754 (0%) | "the cause is not established" |
| sccache, 24 h, C and C++ hits / misses | 3 / 51 | 4 / 4,423 | |
| Compile tokens under overlap | peak 12 rustc of a pool of 16, never capped | pool 9 | the cap is unproven under contention |
| Dell file system, read 2,000 fresh files | 1,235 ms before, 72 ms after Defender exclusions | 20 ms | Dev Drive measured slower at reads; not adopted |
| `cargo -V` and probes | 15,728 of 29,844 jobs in 16 h on the Mac (BROKER-CONTRACT §4) | | answered from the pinned digest, no job, no receipt (required by §4) |

Two numbers decide the order of work. The queue wait tails are the largest cost a user sees, and items 15, 20 and 21 already answer them on paper; they need the proof under contention that MEASUREMENTS.md says is missing. The compiler cache is the largest cost nobody sees: at 0 to 2.7% hits it is doing nothing, while the locked rules (release only, incremental off, a stable snapshot path per repository) make this the configuration sccache caches best. Fixing the cache is the single largest payoff this document can name, because under selective eviction and feature flip-flops between `-p` builds the dependency tree is recompiled often and could be a hit every time.

## 2. Target topology

```text
agent / human / gate  --rustright cargo-->  broker (one per host, two alternating service entries, item 22)
                                               |
                       +-----------------------+-------------------------+
                       |                       |                         |
                 admission                scheduler                  maintenance (off the admission path, BR6)
         gate carrier + Class A record    lanes, tiers, aging        selective eviction, trim, census, retention
         snapshot bind (watcher-backed)   compile-token pool          cache budget, idle prework
         warmth verdict (cheap pool)      memory admission+throttle
                       |                       |
                       v                       v
              one managed target per workspace (never rotates)   <----  compiler cache (sccache, one gateway, handed over at cutover)
              <gateRoot>/snapshots/<repo-key>  (the gate's)              keys normalised with SCCACHE_BASEDIRS
                       |
                       v
              cargo --profile release --keep-going  (CARGO_MAKEFLAGS = the host pool; CARGO_INCREMENTAL=0)
                 rustc ... (RUSTC_WRAPPER = sccache)        linker = host strategy (section 5), observed through a broker shim
                       |
                       v
              signed receipt: timings per stage, freshness census, cache attribution, linker identity, postChecks
```

Nothing in the picture is new as a box. What changes is inside the boxes: how much each costs, what each records, and what each refuses.

## 3. Broker: a control plane that adds nothing measurable

Targets are stated per host and are to be measured, not claimed. Each row names the survey evidence and the existing code it changes.

### 3.1 Admission and bind

| Change | Why | Evidence | Code |
|---|---|---|---|
| **Watcher-backed snapshot identity.** The broker keeps one file watcher per bound snapshot (FSEvents on the Mac, `ReadDirectoryChangesW` on the Dell, through `notify`) and a persisted per-snapshot clock. The tree id before spawn and after exit is computed from a git index refreshed only for the paths the watcher reported since the last clock, by the gate contract's method (temporary index, `add -A`, `write-tree`). On `kFSEventStreamEventFlagMustScanSubDirs`, a dropped-events flag, `ERROR_NOTIFY_ENUM_DIR`, a buffer overflow or a broker restart the snapshot is treated as a fresh instance and walked in full, exactly watchman's rule. | The bind is on the critical path twice per job. A full `add -A` walk is O(tree); the refreshed one is O(changed). Buck2's unhandled `Rescan` bug is the failure to avoid. | broker survey §8 (FSEvents flags, `ReadDirectoryChangesW` overflow semantics, watchman `is_fresh_instance`, Buck2 issue #1131); implication 9 | `check_admission.rs` (`snapshot_tree_of`), a new `snapshot_watch` module; receipt `timingsMs.bind` and `timingsMs.afterExitBind` already exist to prove the gain |
| **Idle prework per registered workspace.** When the watcher sees `Cargo.lock` or the toolchain identity change and no job holds the package cache, the broker runs `cargo fetch --locked` for the workspace's registered targets and records the lockfile digest, so the next admitted build runs `--offline`-clean and never waits on the registry. | `cargo fetch` holds Cargo's package-cache lock, so it is scheduled only when no admitted job needs it; otherwise it is a free warm-up. | broker survey §9 (`cargo fetch`, `--offline`), §2 (package-cache lock, cargo#11924) | `periodic.rs`, `warmth.rs` (`cargo_lock_digest`) |
| **Probes stay jobless.** `cargo -V`, `rustc -vV`, `rustup target list` and the other version spellings are answered from the pinned tool digests with no process, no job id and no receipt. | 53% of the Mac's jobs in the §4 readback were `cargo -V`. | BROKER-CONTRACT §4 (required); `version_probe.rs` | already built; keep a test that asserts zero spawns for the list |
| **Class A record check is a hash compare, not a run.** Item 24's completion record is verified by signature and digest equality only; the broker never runs Class A. The trust anchor stays Adrian's decision. | Admission under the old route cost a median 17.8 s per job (§4). | BROKER-CONTRACT item 24 | `admission.rs`; `docs/audits/broker-2026-11-04/item24-class-a-draft.md` |

### 3.2 The compile-token pool, hardened

Item 21 is the right design and already built (`rustright-process/src/token_pool.rs`). The surveys found four properties of the GNU make protocol that the pool must defend against, and one that it does not need to:

1. **Tokens leak on SIGKILL.** The `jobserver` crate documents that a process killed by a signal does not return its tokens; the protocol cannot recover them. The pool already reconciles its count against the roots it knows after each root exits; the final state makes that reconciliation a periodic invariant check too, logged as `COMPILE_TOKENS_RECONCILED {expected, found}`, so a leak is visible within one sample period. (broker survey §1.2, §1.5 Górny's catalogue)
2. **Cargo hoards tokens.** Under an external jobserver Cargo takes every token it can and recycles them internally while it has work (rust-lang/cargo#17391, open; the fairness PR #17514 was closed for process reasons). So a pool alone does not share the host fairly between two running workspaces: the first Cargo keeps the pool until its own queue drains. The remedy the contract already allows (BR14: "cap every parallelism setting inside a granted job at the grant") is a **per-root width cap**: a root admitted while `n` costed roots are running gets `CARGO_BUILD_JOBS = max(2, ceil(pool / (n + 1)))`, recorded in the receipt as `resources.grantedJobs`; a root admitted alone gets the pool. The pool stays the hard ceiling (item 21 unchanged); the cap is the fairness floor. To be measured: two roots on the Dell, compiler count per root sampled at 1 s, before and after. (broker survey §1.3)
3. **The Windows semaphore name.** The `jobserver` crate and the broker both create the semaphore without a `Global\` prefix, so it lives in the creator's session. That is correct here: every compiler is a descendant of the broker and inherits its session. It becomes wrong only if a job ever runs in another session, which the contract forbids. Recorded so nobody "fixes" it. (broker survey §1.2, Windows namespaces)
4. **Linkers ignore the jobserver.** lld, mold and wild run at full thread count whatever `-j` says; the stabilization PR for rust-lld says so. Links are outside the pool by item 21 and bounded by memory admission; when more than one link overlaps the broker caps linker threads where the linker has a flag (`/threads:N` for lld-link, `--threads=N` for lld, mold and wild). Apple's `ld` has no documented thread cap (UNVERIFIED); it is left alone. (linker survey §1, §3, cross-cutting rule 5)
5. **The implicit token.** The broker already takes one token per root before it starts it, so the one job a client may run without a token is paid for. Keep. (broker survey §1.1)

### 3.3 Memory: observe cheaply, throttle, never exceed 80%

No build system in the survey measures RSS and kills; they cap counts (tokens), rely on the kernel (cgroups) or stop themselves (Gradle, Bazel). The locked item 21 throttle (withhold tokens above 80% in use, release below 75%, kill nothing) is therefore already the strongest design available on macOS, where nothing public bounds a process's memory. The final state adds free signals and removes polling cost where the OS offers it:

| Host | Peak | Live signal | Hard bound |
|---|---|---|---|
| Mac | `proc_pid_rusage` `ri_lifetime_max_phys_footprint` read once at exit (today: the sampled maximum of `ri_phys_footprint`); both recorded so the sampler can be proven redundant for peaks | `host_statistics64` (today) plus the dispatch memory-pressure source for WARN and CRITICAL transitions between samples | none exists: `RLIMIT_RSS` is advisory, jetsam priorities are private (broker survey §4) |
| Dell | `PeakJobMemoryUsed` (today) | `JobObjectNotificationLimitInformation` with a `JobMemoryLimit` at the root's charge plus headroom, delivered on the completion port and re-armed after `QueryInformationJobObject`, so a root that exceeds its charge is known in the same millisecond, not at the next sample | `JOB_OBJECT_LIMIT_JOB_MEMORY` as an opt-in per-root commit cap, off by default: it bounds committed virtual memory, so a compile that hits it fails with an allocation error the receipt must classify `failureClass: broker`, never `compile` (broker survey §4) |

The sampler stays as the source of the 1 s throttle reading on both hosts (item 21). The 250 ms fast phase for a job's first 5 s stays.

### 3.4 Scheduling order

The lanes, tiers, aging and the 60 s starvation reservation stay. Two additions, both from the forecaster that already exists (`forecast.rs`, per workspace, command line and warmth):

- **Memory-fit before tier within a tier.** Among tickets of one effective tier, the scheduler prefers the ticket whose measured need fits the live reading now, so a 2 GiB clippy is not held behind a 12 GiB build that cannot start either. The reservation still protects the oldest blocked ticket. This is Bazel's resource-set admission with learned instead of hard-coded estimates, which is the exact gap jmmv documented in Bazel. (broker survey §3)
- **Critical path visible.** `rustright status` and the receipt's `scheduler.blockers` already name holders; add the forecast remaining time of each holder so a waiting agent can decide whether to wait or cancel (item 20 makes that the agent's decision).

### 3.5 Result first, evidence second

The permit, the implicit token and the snapshot lease's exclusive phase are released the moment the job's tree is reaped. The post-run checks (freshness census, input closure, input boundary, projection, toolchain), the diagnostics scan and the signing run afterwards on the blocking pool and never hold a scheduler resource. A client that only needs the exit status and the output gets them at reap; the receipt follows within `bounds.postChecksMs` and its `timingsMs.diagnostics` already records the cost. BR7 state names the phase (`POST_CHECKS`). Nothing about what is signed changes; only what the next job waits for. (BROKER-CONTRACT §14 item 4; `finish_impl.rs`)

### 3.6 Process classes and priority

Builds and gate checks at normal priority; only the cheap pool runs low (BR14). The survey adds two host facts worth recording: on macOS `PRIO_DARWIN_BG` throttles disk and network I/O as well as CPU and can only be set on the process itself, so it must be applied pre-exec (today's `priority.rs`); on Windows EcoQoS (`PROCESS_POWER_THROTTLING_EXECUTION_SPEED`) moves a process to efficiency cores, which is wanted for the cheap pool and never for a build. Both are read back into the receipt as the contract requires. (broker survey §4)

### 3.7 Daemon lifecycle and recovery

Already decided (item 22: two alternating entries, judged handover, gateway handed over, tokens reserved across the overlap). The audit's High findings are prerequisites for everything above and are listed, not re-designed: H1 (a Mac crash pins the generation and the snapshot lease for ever), H2 (free-floor disarmed), H3 (a hard stop abandons jobs), H4 (Dell children without `CREATE_NO_WINDOW`). The survey's precedents agree with the audit's fixes: Bazel and Gradle version-key the daemon and stop themselves under low memory; Buck2 loses all in-memory state on restart, so learned peaks, forecasts and watcher clocks are persisted, as they already are for peaks and forecasts. (broker survey §5, implication 8)

### 3.8 Control-plane budget to prove

| Measure | Dell today | Mac today | Target (to be measured, same script) |
|---|---|---|---|
| Trivial job end to end p50 | 104 ms | 176 to 288 ms | under 100 ms on both |
| Bind before spawn, 10k-file snapshot, p50 | not measured | not measured | under 100 ms warm, recorded as `timingsMs.bind` |
| Queue wait of a warm clippy with one build running, p95 | 394 s (before repairs) | 73 s | under 2 s (cheap pool, item 15) |
| Compiler count on the host, two roots running | peak 12 of 16, never capped | | never above the pool; both roots make progress (fairness cap, 3.2) |
| Broker CPU at idle | 0 to 1% | | unchanged |

## 4. Cache: every repeated compile is a hit

### 4.1 What the locked rules make true

- Every compiling job runs non-incremental (item 17). sccache refuses incremental units; that exclusion is gone.
- Every job builds the release profile into one target. Cargo's fingerprint decides what is recompiled; sccache sees only those rustc invocations.
- The snapshot path per repository is stable (`<gateRoot>/snapshots/<repo-key>`) and the managed target path per workspace is stable, so the working directory, `CARGO_MANIFEST_DIR`, `OUT_DIR` and `-L dependency=` values a workspace's rustc sees never change between its builds. The cross-worktree path problem that defeated sccache in RightKit's day (architecture.md §12.8) does not exist under D1.
- Registry crates live under one managed `CARGO_HOME` for every workspace on the host, so an identical registry unit compiled by two apps has identical sources, identical `CARGO_MANIFEST_DIR` and identical extern rlib bytes.

So a miss can only come from (a) genuinely new inputs, (b) a crate kind sccache cannot cache (`bin`, `dylib`, `cdylib`, `proc-macro`, build-script executables: it does not know the linker's inputs), or (c) a key component that varies when it should not. The 0 to 2.7% hit rate says (c) dominates.

### 4.2 The key, and the defects that can hide in it

sccache's rustc key (`CACHE_VERSION` 7) is: the compiler's shared libraries' digests; the parsed arguments minus `--extern`, `-L`, `--check-cfg`, `--out-dir`, `--diagnostic-width` and `--color`; the digest of every file in the dep-info output plus every extern rlib, static lib and target JSON; the sorted `# env-dep:` values; **every `CARGO_*` variable in rustc's environment** except `CARGO_MAKEFLAGS`, `CARGO_REGISTRIES_*`, `CARGO_BUILD_JOBS` and `CARGO_ENCODED_RUSTFLAGS`; the working directory; the compiler version string. Paths in arguments, env-deps, `CARGO_*` values and the cwd are stripped by `SCCACHE_BASEDIRS`. (cache survey §2.2)

The broker's `ThinCache::prepare` (`rustright-cache/src/attribution.rs`) sets `CARGO_HOME`, `CARGO_BUILD_JOBS`, `CARGO_INCREMENTAL`, the temp variables, `RUSTC_WRAPPER` and `SCCACHE_BASEDIRS` from the repository root, the workspace root, the generation root and the configured basedirs. The job environment, and so every rustc, also inherits whatever else the broker assembles.

The diagnosis the final state runs first, before any cache work (A/B of `defaults.cacheMode` as MEASUREMENTS.md already plans, with the key recorded):

| Hypothesis | Check | If true |
|---|---|---|
| H1. A `CARGO_*` variable varies per job. `CARGO_BUILD_JOBS` varied per root until item 21 and is excluded from the key only since sccache 0.12; `sccache.expectedVersion` on each host decides whether it was in the key. Any other job-varying `CARGO_` name (none found in `attribution.rs`; the full assembled environment is to be diffed) breaks every key. | Diff the `CARGO_*` set of two receipts' `environment` for the same workspace; read the pinned sccache version on each host. | The broker asserts at admission that the `CARGO_*` set it hands a workspace is constant across that workspace's jobs and refuses otherwise, and pins sccache at 0.19.0 or later. |
| H2. Basedirs miss a root. A path outside the stripped set (the gate root's snapshots directory, the data root, the toolchain) in an argument, `OUT_DIR` or the cwd makes the key path-dependent. | `SCCACHE_LOG=sccache::compiler::rust=trace` on two identical builds; compare the hashed components. | Add the gate root and data root to `basedirs` (host config), keeping the per-request roots. |
| H3. The sysroot digest changes. The key hashes every shared library in the toolchain's `lib/` (`bin/` on Windows); a rustup component install, or the "Failed to list rustc sysroot" race (#130), changes or breaks it. | Compare `rustc -vV` and the sysroot listing across the window; correlate misses with toolchain prune or install events. | Toolchain changes are already a toolchain identity change for warmth; record the sysroot digest in the receipt so a mass miss names its cause. |
| H4. Most invocations are not cacheable by kind. "Not cacheable" counts (about 1,830 Dell, about 925 Mac) are expected for bins, proc-macros, cdylibs and build scripts; they must be excluded before judging the rate. | Split the stats by crate type from the receipts' cargo JSON. | Report hit rate over cacheable units only (`cacheCohort`, PENDING A13). |
| H5. Feature unification differs per command. `cargo clippy -p a` then `cargo clippy -p b` under resolver 2 select different feature sets for shared deps; each is a distinct unit and a legitimate miss the first time, and should hit the second time. | Count units that compile twice with identical keys within a day. | None in the broker; `cargo-hakari`-style unification is the app's choice (cache survey §1.9). |

A miss that none of these explains is reported with both keys' components, never as an unexplained rate.

### 4.3 The cache the final state runs

**Tier 1, the compiler cache: sccache, as today, with the key made stable.** The architecture's rule stands: reuse sccache, own the budget, the profile policy and the lifecycle, never a home-grown compiler cache (architecture.md §3, §10). Cargo's own cross-workspace cache is a 2026 project goal with nightly prototypes only (`-Zshared-blob-storage`, draft PR #17512; no `-Zbuild-cache` flag exists); when it reaches stable the architecture's delegation rule applies and sccache's rustc path becomes second tier. (cache survey §1.5)

Changes to how sccache is run:

| Change | Why | Evidence |
|---|---|---|
| Pin sccache at 0.19.0 or later on both hosts. | `CARGO_BUILD_JOBS` and `CARGO_ENCODED_RUSTFLAGS` left the key in 0.12 and 0.15; basedirs cover compiler arguments and drive-letter-glued values since 0.18 and 0.19; dep-info is written locally since 0.19 (fewer restored files). | cache survey §2.1 |
| Basedirs: repository root, workspace root, generation root (today) plus the gate root and the data root (host config). | Every absolute path a rustc can see is then stripped, so a registry unit compiled by two apps keys identically. | cache survey §2.2 |
| Evaluate client-side mode (`sccache.clientSide`, config already exists) with one explicit measurement before adoption: the cost of the local disk cache's startup walk per client on a 40 to 55 GB cache. | Client-side mode (0.17) removes the gateway from the compile path: no Windows loopback TCP endpoint (the single-user trust assumption of architecture.md §15), no gateway handover at cutover, no "frame size too big" client (PENDING B3), no sysroot-listing race under a shared server (#130). But `LruDiskCache` seeds its LRU by walking the whole tree at startup, and "local storage supports only one sccache server at a time"; if the client-side path does the same walk per rustc it is unusable here. UNVERIFIED either way; measure. | cache survey §2.1, §2.3 |
| `SCCACHE_CACHE_ZSTD_LEVEL` stays at 3 unless a measurement on the Dell's D: shows level 1 wins on time. | Level 10 is 0.9x the size at 1.6x the time; the cache is budgeted at 55 GB and the volume is 3.7 TB, so size is not the constraint. | cache survey §2.3 |
| The sccache budget and the targets budget stay inside one `buildBudget`; sccache's own LRU remains uncoordinated with the keep-score eviction and that is accepted: its entries are regenerable and recency-ordered by mtime, which survives restarts. | | cache survey §2.3; `docs/using-the-broker.md` build budget |
| Receipt: `cacheCohort`, per-kind hit and miss counts, the sysroot digest, the basedirs in force (closes PENDING A13). | A hit rate without the cohort is not a measurement. | |

**C and C++ through `cc` and `cmake` (4 hits of 4,427 on the Mac).** sccache's preprocessor cache mode is local-only and the key includes the compiler arguments; `OUT_DIR`-relative include paths and `-ffile-prefix-map` values are stripped by basedirs only since 0.18. The same diagnosis as 4.2 applies; the OpenSSL recipe cache (architecture.md §12.6) stays the answer for the one native build that dominates Windows cold builds.

**Tier 2, disk, not time: unit-directory deduplication across workspaces by reflink, APFS only, later.** Cargo's layout v2 puts every unit under `build/<pkg>/<unit-hash>/`, "so that we can treat this directly like a single unit for locking and caching", and the `-Zshared-blob-storage` prototype dedups those directories across worktrees (Zed: 10.9 to 4.8 GB; tokio across five worktrees: 690 to 360 MiB; about 10% fresh-build overhead). It changes no target's path or identity, so it is compatible with "one target per workspace"; it saves bytes, not seconds. It is deferred until Cargo ships it, because: linkers overwrite outputs in place, so hard links corrupt the store (bjorn3) and only reflinks are safe; NTFS has no reflink and the Dell's Dev Drive measured slower; and the mtime of a linked unit must be managed or Cargo's freshness misjudges it. (cache survey §1.5, §8, implications 2 and 3)

### 4.4 Eviction, unchanged in principle

Selective eviction inside a target (BROKER-CONTRACT §3; `evict.rs`), keep-score order (recency, build frequency, forecast cold-minus-warm time per GiB), trash charged inside the cap, the free floor armed by default (H2 makes it so on both hosts). The surveys confirm the shape: reachability from live roots plus LRU with a reserve, never pure LRU (Nix `min-free`/`max-free`/`gc-reserved-space`, BuildKit tiered policies, Buck2 stale TTLs). One addition: a cold start after an eviction is where Tier 1 pays most, so the eviction log and the next build's `freshness.causeEvidence` must join: a unit evicted and then rebuilt as a cache hit is the cache working; one rebuilt as a miss is a key defect to explain. (cache survey §7, implication 10)

### 4.5 A near-term operational risk: Cargo 1.100 changes the target layout

Cargo 1.100 (stable 2026-11-12) ships build-dir layout v2 by default: units move to `build/<pkg>/<unit-hash>/{out,fingerprint,run}`, the layout "is not a stable interface", and build scripts are no longer renamed. The broker reads the legacy layout in at least three places: selective eviction (`rustright-state/src/evict.rs`), the freshness census (`job_service/cargo_evidence.rs`, fingerprint directories) and the in-target trim (`trim.rs`, which already gates on a rustc range). Upgrading either host's pinned toolchain past 1.99 without versioning those adapters would silently break eviction and the census. Required before the pin moves: a layout adapter keyed by the Cargo version in `.rustc-info.json`, fixtures for both layouts, and the census reading unit locations from Cargo's JSON messages rather than paths, as the call for testing recommends. (cache survey §1.2, §1.4)

## 5. Linker: the fastest each host can verify, for the one output it ships

Because item 17 leaves one profile and one output per workspace, the linker chosen is the linker of the shipping artifact. There is no separate dev lane to speed up at the cost of layout differences; every choice below is a change to what ships and is gated on the app's own validation.

| Host | Final state | Gain | Fallback | Evidence |
|---|---|---|---|---|
| **Mac (aarch64-apple-darwin)** | Apple `ld` (ld-prime, Xcode 15 and later) through `cc`, the toolchain default. No change. `split-debuginfo` stays Cargo's macOS default (`unpacked` when a profile has debuginfo; release has none by default, so `dsymutil` never runs unless an app asks for a `.dSYM`). | Already the fastest measured for Rust on Apple silicon: rust-analyzer debug link 384 ms Apple `ld` against 640 ms `ld64.lld`, release 110 against 159 ms (M4, Xcode 26.6). Chromium keeps `ld64.lld` for uniformity and documents ld-prime as faster for local builds. | `-C link-arg=-Wl,-ld_classic` for an ld-prime defect (the 2023 panic abort, the 2026 proc-macro segfault class); `-Clinker=rust-lld` (`ld64.lld`, needs 1.99.1 for the libLLVM rpath). wild's Mach-O port is "very preliminary" and not enabled by default: evaluation only. | linker survey §3.3, §4, §10 |
| **Dell (x86_64-pc-windows-msvc)** | Today `link.exe`. The candidate is `-Clinker=rust-lld` (bundled, no Visual Studio linker dependency) or `lld-link` from a pinned LLVM, set by the broker from host config, never by the request. Adopted only after an A/B on each app's own build (link time, end-to-end, PDB consumers, the app's test suite) and Adrian's decision, because it changes the shipped PE's layout and PDB. `/INCREMENTAL` is not pursued: rustc passes `/OPT:REF`, which disables it unless `-Clink-dead-code` is set, and that flag is not acceptable for a shipping build. `/DEBUG:FASTLINK` is removed in VS 2026. | Modest and only anecdotally measured (about 15 to 30% on full builds, small on relinks). The larger lever is debuginfo volume: `/DEBUG` is "the most time-consuming part of the link" and rustc always passes it; an app that sets `debug` in its release profile pays it. | `link.exe` stays the reference. | linker survey §3.4, §9, §10 |
| **Linux CI (x86_64-unknown-linux-gnu, gate direct)** | `rust-lld`, rustc's default since 1.90. mold 3.0.0 (MIT, Rust, Linux only) as an optional tier for very large debug links, selected with `-Clinker=clang -Clinker-features=-lld -Clink-arg=-fuse-ld=mold` so rustc's own `-fuse-ld=lld` is explicitly opted out; not for `-Clinker-plugin-lto`. | rust-lld: link time divided by 7 against bfd, end-to-end debug rebuild minus 40% (ripgrep, Rust team). mold over lld: 2 to 10x on GB-scale debug links, about 1x on small ones; wild sits between and is still not incremental. | `-Clinker-features=-lld` to the system linker for a crate that needs `.ctors`/`.dtors`. | linker survey §1, §2, §3.1 |
| **Cross-target checks** (`aarch64-apple-darwin`, `x86_64-unknown-linux-gnu`, `x86_64-pc-windows-gnu` through the zig wrappers) | Check and clippy only; nothing links. No change. | | | docs/cross-targets.md |

Rules that apply to every row:

1. **The linker is part of the job identity.** `-Clinker`, `-Clinker-flavor`, `-Clinker-features`, `-Clink-self-contained`, every `-Clink-arg`, the linker binary's digest and, on the Mac, `DEVELOPER_DIR` and `SDKROOT` (the Xcode 27.0 SDK broke both `rust-lld` and Apple `ld` in September 2026) go into the receipt and into the warmth verdict's toolchain identity. A linker change is a host-wide, logged, one-time cache invalidation, as architecture.md §14 already warns. Whether the pinned Cargo passes `-C linker` to non-linking units, which would put the value into every sccache key once, is to be read from the Cargo source for the pinned version. (linker survey §3.3, cross-cutting rule 1)
2. **Links are observed through a broker-owned linker shim.** `-Zno-link`/`-Zlink-only` is unstable and currently broken (rust-lang/rust#141706) and Cargo has no link unit (cargo#9019 needs design), so a link cannot be detached into its own job. What works today, and what Dioxus `dx` and kache use, is `-Clinker=<shim>`: rustc runs the shim as the linker with the full link line; the shim records wall time, the real linker's identity and its peak footprint (`ri_lifetime_max_phys_footprint`, `PeakProcessMemoryUsed`), forwards unchanged, and returns the linker's exit. That gives per-link telemetry on stable, which architecture.md §5 ("measure compiler and linker peaks separately") requires and nothing provides today, and it is the only hook that could cap linker threads per overlap (3.2). The shim must be byte-transparent: argv and environment forwarded as received, exit code and output passed through, and a `transformations: linker-shim` entry in the receipt. (linker survey §5, §7.4)
3. **Debuginfo volume is the cheapest lever on every host** and is the app's profile to set, not the broker's: `debug = "line-tables-only"` or `0` for `[profile.release.package."*"]`, `strip`, `split-debuginfo`. The gate owner can make it a convention; the broker reports what each app's profile resolves to in the receipt so the cost is visible. (linker survey §5)
4. **Two identities per crate artifact, modelled now.** Relink-Don't-Rebuild (`-Zpublic-api-hash`, draft PR #156940, unmerged, 2026 goal unfunded) will make a crate's rmeta identity (public API hash) and its rlib identity (full hash) diverge; dependents will key on the former and links on the latter. The freshness census records both digests per unit from today so RDR, and Cargo's "early cutoff" (cargo#17439), drop in without re-keying anything. (linker survey §6; cache survey §1.7)

## 6. The edit loop, end to end, under the rules

| Loop | Path | What bounds it | Target (measure, same host, commit, warm state) |
|---|---|---|---|
| Edit to diagnostics | gate commit snapshot, Class A (gate), broker admits a warm `cargo clippy --profile release` into the cheap pool, metadata-only compile of the dirty closure, no link | admission and bind (3.1); rustc front end on the dirty closure; the token pool when builds overlap | run p50 unchanged (about 3 s on both today for a one-crate edit); queue p95 under 2 s |
| Edit to verified build | same admission; `cargo build --profile release --keep-going`; non-incremental release compile of the dirty closure, every unchanged unit fresh by Cargo's fingerprint, every rebuilt dependency a Tier 1 hit; one link; post-run checks after reap | LLVM on the dirty closure (fixed by the toolchain); link (section 5); cache hit rate on rebuilt deps (section 4) | dependency units rebuilt after a flip-flop or an eviction: hit rate over cacheable units above 90% (to be measured; 0 to 2.7% today) |
| Cold start after eviction | as above with the evicted units rebuilt | Tier 1 | every evicted unit of an unchanged commit a hit |

## 7. Excluded by the locked decisions, and what each would have bought

Recorded so no chat reopens them by accident. Each names the rule that excludes it and the survey evidence of its value, so the cost of the rule is a number Adrian can see, not an argument.

| Technique | Excluded by | What the surveys measured |
|---|---|---|
| Incremental compilation for workspace crates | item 17 (`CARGO_INCREMENTAL=0` on every job) | Cargo's dev default; the entire "edit one function" fast path of rustc. Not measured here. |
| Dev profile (`opt-level 0`) for the edit loop | item 17 (release only) | `share-generics` is on by default below `opt-level 2`; Cranelift and TPDE gains are dev-profile gains |
| Per-agent worktrees or build-dirs (`build.build-dir` with `{workspace-path-hash}`, Buck2 content-based paths, rustd's shared per-repository database) | decisions.md 2026-11-04 (one target per workspace, never a second) | practitioner reports of 12 to 21 GB per worktree target and stale binaries from shared ones (broker survey §6, §10) |
| Hot-patching (`dx serve --hotpatch`, rustd splice, blaze) | one target per workspace; item 17; "RustRight never writes a compiler" | 20 to 500 ms edit-to-run, dev only, non-rustc code paths, documented miscompiles; needs its own output leaf (linker survey §7) |
| `-Zthreads`, Cranelift, TPDE, `-Zno-link`, `-Zchecksum-freshness` (`build.fingerprint = "content"`), `-Zfine-grain-locking`, `-Zshared-blob-storage`, `-Zpublic-api-hash` | nightly-only or unmerged as of Cargo 1.99 / Rust 1.99.1; one pinned stable toolchain per broker | parallel front end "20 to 30%" (2025 goal); Cranelift 5 to 12% on Zed incremental; TPDE 3 to 4% on ripgrep; RDR prototype 17 s to 0.5 s on a private edit to a 29-dependent crate (linker survey §5, §6) |
| mold or wild on the Mac or the Dell | neither links Mach-O or COFF in production; `sold` is commercial and its repository returns 404 | (linker survey §1, §2) |
| Remote or distributed compilation, sccache-dist | Adrian 2026-10-29 (no remote execution); sccache-dist servers are Linux only | |
| A home-grown compiler-result cache keyed on Cargo's `unit_id` | architecture.md §3 and §10 (reuse sccache; delegate to Cargo when it lands) | Cargo's own design will key on `unit_id` plus output hashes and land as `-Z` flags first (cache survey, "three things not to build") |

## 8. Order of work and the proof each step owes

Every step ships with the before/after the contract demands (§6: same host, commit, warm state, toolchain, target, arguments; populations reported separately with sample counts and spread). No step claims a saving; the measurement does.

| Seq | Step | Proof |
|---|---|---|
| 1 | Audit H1 to H4 (crash pins, free floor, hard stop, `CREATE_NO_WINDOW`) | the audit's own acceptance rows |
| 2 | Item 21 under contention: the fairness cap (3.2), token reconciliation, two-root compiler-count sampling on the Dell | compiler count never above the pool; both roots progress; `COMPILE_TOKENS_RECONCILED` zero drift over 24 h |
| 3 | Cache diagnosis H1 to H5 (4.2); sccache pinned at 0.19.0 or later; basedirs widened; `cacheCohort` in the receipt | hit rate over cacheable units on both hosts, 24 h, before and after; every remaining miss class named |
| 4 | Result first, evidence second (3.5) | `timingsMs.diagnostics` leaves the client's wait; permit hold time per job before and after |
| 5 | Watcher-backed bind (3.1) | `timingsMs.bind` and `afterExitBind` p50 and p95 on a 10k-file snapshot, before and after; the fresh-instance fallback exercised by a forced overflow |
| 6 | Linker shim and per-link telemetry (5, rule 2); Mac `DEVELOPER_DIR`/`SDKROOT` in the identity | every receipt names its linker, its time and its peak; byte-identical outputs with and without the shim |
| 7 | Windows linker A/B per app (5, Dell row), decision to Adrian | link time and end-to-end per app; app test suites and PDB consumers green |
| 8 | Cargo 1.100 layout adapter (4.5) before either pin moves | eviction, census and trim fixtures pass on both layouts |
| 9 | Memory signals: Windows notification limits, Mac lifetime peak, dispatch pressure source (3.3) | sampled peak against the OS peak on 100 jobs; throttle reaction latency |
| 10 | Client-side sccache evaluation (4.3) | startup-walk cost per client on the real cache size; adopt only if under the trivial-job floor |
| 11 | Idle prework and memory-fit ordering (3.1, 3.4) | registry wait removed from `timingsMs.cargo` on a lockfile change; queue wait p95 by tier |
| 12 | APFS unit-directory dedup, only once Cargo ships its blob storage (4.3 Tier 2) | bytes, never time |

## 9. Decisions this document leaves to Adrian

1. The Dell's linker for the single shipped output (section 5): `link.exe` as today, or `rust-lld`/`lld-link` after the per-app A/B.
2. Whether sccache client-side mode replaces the gateway, if step 10 shows the walk cost is acceptable; it removes the Windows loopback endpoint and the gateway handover.
3. The item 24 trust anchor, as already recorded there; nothing in section 3.1 is built until it is settled.
4. Whether a release-profile debuginfo convention (`line-tables-only`, `strip`, `split-debuginfo`) becomes a gate rule for the apps; the broker only reports it.

## Sources

- `docs/research/2026-11-04-broker-scheduler-survey.md`: GNU make jobserver protocol and the `jobserver` crate; Cargo's locks and token hoarding (cargo#17391, #4282, #16155); memory admission in Bazel, Buck2, Nix, ninja, BuildKit, nextest, distcc, icecream, Gradle; macOS and Windows enforcement primitives; daemon precedents (Bazel, Buck2, Gradle, sccache, rustd, Nix, watchman, Nx, Turborepo); attestation formats; file watching; multi-agent reports.
- `docs/research/2026-11-04-build-cache-survey.md`: Cargo `build-dir`, layout v2 (1.100), fingerprints, `-Zchecksum-freshness`, the cross-workspace cache goal and prototypes (#5931, #17453, #17512, #17439), RDR; sccache 0.11 to 0.19 and its rustc key; ccache; Buck2 DICE, content-based paths, dep files; Bazel, bazel-remote, NativeLink, Buildbarn; BuildKit; Nix; `clonefile`, ReFS block cloning, hard-link pitfalls; cacache, Turborepo; rustd and blaze.
- `docs/research/2026-11-04-linker-survey.md`: mold 3.0.0, wild 0.11.0, rust-lld defaults by target, `ld64.lld` against Apple `ld` (int3/macho-linker-bench), MSVC `link.exe` against `lld-link`, Apple ld-prime issues, rustc knobs and their stability, `-Zno-link`, RDR, hot-patching (subsecond, rustd, blaze, Bevy), measured numbers, Windows specifics, the strategy table.
- Repository: `docs/BROKER-CONTRACT.md` (D1, D3, items 15 to 24), `decisions.md` (2026-11-04 entries), `docs/architecture.md` v0.2, `docs/adaptive-acceleration.md` (the strategy and result-state model this document narrows to the locked rules), `docs/audits/broker-2026-11-04/{REPORT,MEASUREMENTS}.md`, `PENDING.md` (A13, B3), issue #130.
