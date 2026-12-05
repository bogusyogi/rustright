# Disk usage: what the broker controls

Measured on the Mac on 17 October 2026. The Dell has not been measured with this method.

**Paths.** The locations below are the ones measured on 17 October, before the managed-roots migration (Adrian, 2026-11-04): after `rustright-install cutover --migrate-managed-roots` the data root is
`/Volumes/D/.rustright` (`D:\.rustright`), the build directory is `build-control` (`rightkit-build-control` before), and the control root is `~/Library/Application Support/RustRight/build-control`.
`/Volumes/D/.rightkit-managed` stays as RightKit's gate root (`snapshots`, `trusted-gates`, `pins`, `runs`, `build-ownership`). See `docs/contracts/managed-roots.md`.

## What the broker writes, and where

| Store | Location (Mac) | Size, 17 Oct |
|---|---|---|
| Workspace targets | `/Volumes/D/.rightkit-managed/rightkit-build-control/ws/<key>/g/<generation>/` | 252 GB, 930 entries |
| sccache | `…/rightkit-build-control/global/compiler-cache` | 37.4 GB |
| Cargo home | `…/global/cargo-home` | 5.0 GB |
| Managed toolchains | `…/global/toolchains` | 4.1 GB |
| Broker trash | `…/rightkit-build-control/trash` | 2.2 GB |
| Control root (internal drive) | `~/Library/Application Support/RightKit/build-control`, `~/Library/Application Support/RustRight` | 0.7 GB |

Everything except the control root lives on `/Volumes/D`. Rustup and the user cargo home are under `/Volumes/D/.build-home` (59 GB). The broker does not manage that directory.

## Controls and their state

Config file: `~/Library/Application Support/RustRight/build-control/config.json` (`RightKit/build-control` before the managed-roots migration).

| Control | Setting | State |
|---|---|---|
| GC pass (`crates/rustright-state/src/gc.rs`, `job_service/service.rs` `maintenance_gc`): retires superseded generations left by earlier rotations, evicts stale units from idle non-primary targets after the 30-minute grace and `retention.idleDays`, ranks primary targets by keep-score and takes stale units from the lowest first, takes dead roots after a 1-day absence, LRU over the cap. It never rotates or replaces a target's generation (BROKER-CONTRACT.md §3): see *Selective eviction* below. A pass runs when `bounds.gcIntervalMs` (15 minutes) has passed since the last one finished, and at start-up, after an artifact job and on request | Cap: `bounds.targetCacheCapBytes`, else `buildBudget.targets` (160 GB, held to `broker.capacityBytes`). `bounds.gcFreeFloorBytes` (bootstrap: 10% of the managed volume). `buildRules.reclaimBuildTargets` (**true** by default), `buildRules.holdDeletions` (**false** by default; its meaning is now per hold class), `buildRules.warmRepositories` (pins) | **On for build targets.** Targets are reclaimed unless `holdDeletions` is true and `reclaimBuildTargets` is false. The cap is enforced, with trash charged inside the cap. The free floor is armed by default: a pass under it evicts past pins and top-K (see *Free-floor eviction*). Under `holdDeletions` the held class (toolchain retention, receipts and runtimes) is planned only (see the hold classes below). A host whose config sets `holdDeletions: true` and leaves `reclaimBuildTargets` out starts reclaiming targets when it runs this code. The defaults come from the rk-storage brief. The 17 Oct host state above is not re-read here. |
| sccache size | Effective ceiling: `sccache.maxSizeBytes` if written, else `retention.sccacheCapBytes` if written, else `buildBudget.sccache` (55 GB) when the config has a budget block, else 40 GB | On. sccache evicts LRU by itself. Bootstrap no longer writes `sccache.maxSizeBytes`. |
| Admission: primary checkouts only | `buildRules.primaryCheckoutRoots: ["/Volumes/D/claude"]` (`RK_NOT_PRIMARY_CHECKOUT`; also refuses linked worktrees and second clones) | On |
| One build per repository, dev profiles only | `oneBuildPerRepository`, `devProfileOnly` | On |
| No job writes to the internal drive | `RK_INTERNAL_DRIVE_REFUSED` (job temp, target and cache variables) | On. This covers broker jobs only, not other writers. |
| One target per checkout | Sub-manifests resolve to their checkout's workspace (7f004b6) | On |
| In-target incremental trim (`rustright-state/src/trim.rs`, run by the GC pass) | `bounds.incrementalTrim`: `on` (default), `dry-run`, `off` | **On** by default, from the rk-storage brief. A host can set `off` or `dry-run`. |
| Low-disk alarm or admission gate | `bounds.freeFloorBytes`, `buildBudget` and `bounds.gcFreeFloorBytes` trigger one bounded pass before admission, then the root is admitted whatever the pass freed: low storage never refuses or cancels a job. One `STORAGE_LOW` event (and the receipt's `storage`) records it (see below). | **Partial** |

## In-target incremental trim (`bounds.incrementalTrim`)

Eviction works inside one target and never retires it, so a primary target the cap protects still grows inside. Per crate directory under `<target>/**/incremental/`, rustc leaves the newest finalized session (`s-<start>-<rand>-<hash>`) and, usually, the one before it. The previous session is a leftover, not something rustc keeps on purpose. At the end of each compile, `garbage_collect_session_directories` locks each finalized session in the crate directory without waiting and deletes all of those it could lock except the one with the greatest timestamp (`all_except_most_recent`), so the newest session it could lock survives. Which sessions it can lock depends on the platform:

- Before rustc 1.92 the compile's garbage collection could consider its own live session a candidate, wherever locking one's own lock file again succeeds. On macOS (`fcntl`, a lock held per process) it did: the own session was typically the newest candidate and so the one kept, and every older session was deleted. On Windows (`LockFileEx`) and Linux (`flock`) the second lock fails, so the own session was never a candidate and the previous session was left behind.
- Since 1.92 the compile skips its own session explicitly (rust-lang/rust#147821; an `fcntl` lock cannot tell a lock held by the same process from a free one). That leaves the previous session behind on macOS as well. Windows and Linux already kept one, so the change mainly altered macOS.

From rustc 1.80.0 to 1.99.0 a compile reads only the finalized session with the greatest start timestamp (`find_source_directory`), never a `-working` one. An older finalized session is read only as a fallback when locking or copying the newest fails (`prepare_session_directory` then tries the next). The previous session is therefore dead weight, and the trim's safety rests on exactly that read rule, not on any intent to keep it. The trim moves every older finalized session, and every `-working` session at least 10 s old, with their `.lock` files, into the GC trash. Nothing else is touched: not the newest finalized session, not a crate directory, nothing outside `incremental/`. It never changes build output, and it forces no cold rebuild.

- `on` (default): moves. `dry-run`: plans and reports, journals and moves nothing. `off`: nothing runs.
- Each session is chosen exactly as rustc parses it (`s-` prefix, three dashes, base-36 start time, lock file present, strictly older than a finalized session that still exists once the locks are held). A name that does not parse is left alone.
- A workspace is trimmed only while the pass holds its scheduler Write permit (taken without queueing, so a busy workspace is skipped, before its target is planned, and retried). The permit and the workspace's transition lock are held for one chunk at a time (256 entries attempted, whether or not they move) and taken again for the next, so a build queued on the workspace waits for at most one chunk; a build that takes the permit between chunks ends the workspace's turn for that pass (not a busy skip) and the rest is planned again on a later pass. Each session moves only after the pass takes that session's own rustc lock. Another process holding it skips the session.
- Only targets whose `.rustc_info.json` names a stable rustc 1.80.0 to 1.99.0 are moved. Any other toolchain is planned and counted as `skippedToolchain`, never trimmed. Such a target keeps growing, so the first time a pass finds sessions waiting behind the gate (per workspace and generation, in `dry-run` and `on` alike) the broker logs `TARGET_TRIM_TOOLCHAIN_UNVERIFIED` with the release (`unknown` when the target names none). Widening the range needs a new read of rustc's `persist/fs.rs`.
- A session directory is renamed with the retry count and pause of rustc's `rename_path_with_retry` (rust-lang/rust#86929): on Windows a refused rename is retried 3 times, 50 ms apart, while the session's lock is still held, because Defender or the search indexer keeps a directory in use for a moment after its handles close. rustc retries only on `PermissionDenied`; the trim also treats a sharing violation (32) and a lock violation (33) as in use, which is an extension of rustc's rule. Once one session of a workspace stays refused through every retry, the other sessions of that workspace in the same chunk get one attempt each and no pause, so a target held whole costs one 150 ms wait per chunk, not one per session, while jobs wait on the Write permit. A session still refused is skipped and counted in `skippedLocked`, not `failures`, and the next pass tries again. Elsewhere there is one attempt and any error is a failure.
- A refusal that never ends (an ACL problem, a handle that never closes) or a rustc lock another process keeps for good would stay `skippedLocked` for ever. A workspace that has had a session held by another process and moved nothing for 24 passes in a row is reported as `TARGET_TRIM_LOCKED_STREAK`, with the last refusal's error text. Any pass that moves a session, or finds nothing to move, ends the streak. It is kept in memory, so a broker restart starts the count over.
- The read rule is proved against a real rustc by `real_rustc_trim_keeps_the_session_a_real_rustc_reads_and_moves_the_one_before_it` (rustright-state). It runs three `cargo build`s, so it is an explicit suite: ignored by a plain `cargo test`, refused inside a broker job, and each child runs as a contained process tree that is killed past its deadline (60 s for a tool probe, 300 s for a build). Run it outside the broker: `cargo test -p rustright-state --lib -- --ignored real_rustc`, with `RUSTRIGHT_REQUIRE_REAL_RUSTC=1` so a missing prerequisite fails instead of skipping.
- A write-ahead journal under `<data root>/rightkit-build-control/trim/` lists every move before the first rename. After a crash, the next pass rolls the remaining moves forward before GC purges the trash. A journal is removed once its trash is gone, so a journal stays on disk only while it is in flight or complete with its trash not yet purged. A session attempted and not moved (held, changed or failed) is not attempted again by a later chunk of the same pass, so `skippedLocked` counts sessions and held sessions cannot starve movable ones.
- A workspace is due when it has never been trimmed, an hour has passed, or the targets are over `bounds.targetCacheCapBytes` (at most every 10 minutes then). The trim runs inside the GC pass, before the budget loop. The GC pass that follows measures the trimmed target fresh and charges the moved bytes through the trash until the purge deletes them.

Events: `TARGET_TRIMMED` per workspace (`workspaceKey`, `sessions`, `logicalBytes`, `physicalBytes`, `dryRun`, `toolchain` when the gate blocked it), `TARGET_TRIM_STARVED` when a workspace was busy for 24 passes in a row (`skippedBusyStreak`), `TARGET_TRIM_LOCKED_STREAK` when a session stayed held by another process for 24 passes in a row with nothing moved in the whole pass, across its chunks (`workspaceKey`, `skippedLockedStreak`, `error`), `TARGET_TRIM_FAILED`, and `TARGET_TRIM_TOOLCHAIN_UNVERIFIED` (`workspaceKey`, `generation`, `release`) once per workspace and generation while its toolchain is outside the verified range. The same workspace is reported again only after a pass found its toolchain verified, or after a broker restart. The `GENERATION_GC` summary carries `trim{workspaces, sessions, logicalBytes, physicalBytes, skippedBusy, skippedLocked, skippedToolchain, skippedChanged, failures}`. Logical bytes are link-unaware, as the cap counts them. Physical bytes are what the disk gets back: unique files whose every link lies in the trimmed sessions, since rustc hard-links unchanged files into the next session.

The GC pass adds to `GENERATION_GC` (logged when a pass changed storage or should have): `classes` (`targets`, `regenerable` and `held`, each `applied`, `planned` or `held`) and `skippedClasses` (the classes that ran as a plan only because `holdDeletions` held them). The pass result carries the same two fields. A dry run logs no `GENERATION_GC`; its plan and ranking come back in the `STORAGE_GC` result. The `summary` gains `skipped.topKKept`, `planned` (the first 50 planned evictions and the counts) and `keepScore` (the ranking, when one ran). A compile root that runs the pre-admission pass records a `storage-budget-pass` step and is admitted afterwards; it is never refused for storage.

## Selective eviction (BROKER-CONTRACT.md §3)

The build folder never changes: no pass, restart or unreaped process tree moves a workspace to a new generation. A disk-budget, stale-idle, ephemeral or free-floor pass removes stale Cargo units from inside the candidate app's own target and nothing else (`crates/rustright-state/src/evict.rs`).

- **Protected.** What the app's last good build needs: every unit (`.fingerprint/<package>-<hash>`, `build/<package>-<hash>`, `deps/*-<hash>.*`) of a package in the `Cargo.lock` that build left, at a locked version, built by the target's current toolchain, whatever its profile or target. Units of the current lockfile and the current toolchain are never evicted. A target is not evicted from at all while that lockfile is unknown: no recorded good build, a good build of another generation, or a lockfile that is missing or changed since that build.
- **Stale.** A unit whose package is not in the lockfile (`package-not-in-lockfile`), or whose dependency info names a registry source `<package>-<version>` the lockfile does not carry (`version-not-in-lockfile`), or whose fingerprint records a compiler other than the current toolchain's (`old-toolchain`), or a locked unit of the current toolchain that a newer unit of the same build replaced (`superseded-fingerprint`: same profile directory, package, kind, target, profile, features and output kind, different hash, strictly older). The current toolchain is the compiler of the most recently used readable unit of a locked package; two toolchains tied for the newest leave it unknown and neither toolchain reason applies. Path and git dependencies and anything unreadable, a unit with no readable fingerprint included, are protected.
- **Order and stop.** Least recently used first (newest modification time in the unit's fingerprint directory), until the byte goal of the pass is met; a stale-idle or ephemeral pass takes every stale unit. The fingerprint is moved first, so Cargo rebuilds an interrupted unit.
- **Exclusion.** Only under the workspace's Write permit (`try_acquire`, never queued), and never from a workspace with an active writer, a resident or a pin; the state is re-read under the transition lock before anything moves.
- **Log.** One `TARGET_UNITS_EVICTED` event per hundred units per workspace (`workspaceKey`, `generation`, `reason`, `sizeBytes`, `protectedUnits`, `failedUnits`, `part` of `parts`, and per unit `profile`, `unit`, `package`, `why`, `bytes`, `lastUsedMs`); `GENERATION_GC` lists each eviction with its unit count. A dry run plans the same units.
- **Unreaped trees.** A job whose process tree is not confirmed dead ends its writer record and pins the same generation for the process (`UNREAPED_WRITER_HELD`); a restart does the same for an active writer or a resident (`reap-pending`). The pin is released when a reap check proves the process gone. The next build runs in the same target.

## Eviction score and pre-admission check (`buildBudget`, `bounds.gcIntervalMs`)

The budget is held by four things: the scheduled pass, the order in which primary targets are evicted, the pins and top-K kept from the budget pass, and a check a compiling root meets before it is admitted. Operators set the values in `config.json`; the Retention section of `using-the-broker.md` lists the keys.

| `buildBudget` part | Default | Enforced |
|---|---|---|
| `targets` | 160 GB | Yes. The cap on build targets when `bounds.targetCacheCapBytes` is absent, held to `broker.capacityBytes`. Trash is charged inside it. |
| `sccache` | 55 GB | Yes. The compiler-cache ceiling, unless `sccache.maxSizeBytes` or `retention.sccacheCapBytes` is written. |
| `cargoHome` | 10 GB | No. `doctor --json` reports it. Nothing caps the Cargo home yet. |
| `toolchains` | 10 GB | No. `doctor --json` reports it. Toolchain removal is `retention.pruneToolchains`, not this budget. |
| `trash` | 5 GB | Inside `targets`, not on top of it. It has no cap of its own. |
| `slack` | 10 GB | Only the pre-admission check, as the margin below the cap at which it starts a pass. It never refuses a root by itself. Validation refuses a `slack` at or above `targets`; bootstrap writes at most a tenth of `targets`. |

- **Scheduled pass.** A background task checks every 30 seconds of real time and runs a pass once `bounds.gcIntervalMs` (default 900000, minimum 60000) has passed since any pass last finished. It has no idle gate: it fires whenever the interval has passed, with builds running or not, and a pass already in flight is not doubled. An eviction still needs the workspace's Write permit, so a workspace a build holds stays warm and is counted as declined. A requested dry run does not restart the clock: it plans only, so the next scheduled pass is still due as if it had not run.
- **Score.** Only a primary checkout's target is ranked; every other target keeps LRU order. Score = recency x frequency x (cold-minus-warm rebuild minutes) / GiB held. Recency halves for every 24 hours idle. Frequency counts the builds of the last 7 days, plus the builds of the last 24 hours again, saturating at five (the last five successful builds are kept per workspace). The rebuild time is the forecast table's cold-minus-warm figure for the checkout; a checkout without one uses 10 minutes. A target under 5 GiB is unscored and goes after every scored one. The lowest score is evicted first.
- **Pins.** `buildRules.warmRepositories` names the `owner/name` repositories whose primary checkout stays warm. Left out, the pins are the scheduler's priority tiers (by default the RustRight and RightKit repositories). `[]` pins nothing. `*` is refused. A pinned target is exempt from the stale pass.
- **Top-K.** The best-scoring targets that fit in 60% of the effective cap are also kept from the budget pass, after the pins. Neither pins nor top-K is kept from the free-space floor, so real disk pressure may take them; in any over-cap pass without the floor, both are protected.
- **Stale windows.** A target is only ever evicted *from* (see *Selective eviction*), never replaced or deleted as a whole. A non-primary target unused for more than `retention.idleDays` (default 1) is stale. A primary checkout's target is stale after `retention.primaryIdleDays` (default 14). The 7-day rule that kept a primary built that week is gone. Without `buildRules.primaryCheckoutRoots` nothing counts as a primary checkout, so the primary window applies to every target and `idleDays` is not used.
- **Hold classes.** `buildRules.holdDeletions` (default false) holds a class of deletion, not all of them. *Targets* (superseded and idle generations, dead roots, in-target trim) are held only when `holdDeletions` is true and `reclaimBuildTargets` is false; `reclaimBuildTargets` is true by default now, so a host that sets `holdDeletions` alone still reclaims its targets. *Regenerable* deletions (job temp and output logs, the native OpenSSL sweep, the compiler cache's own expiry) are rebuilt on demand, so they run; a requested dry run only plans them. *Held* deletions (toolchain retention, receipts and runtimes expiry, anything that cannot be made again) are planned only: receipts are job history, which nothing rebuilds. Each class is reported as `applied`, `planned` or `held`.
- **Pre-admission check.** A compiling root meets this before the storage floor check. The broker sums the bytes last measured for every other workspace (read from their state files, with no tree walk) and adds `buildBudget.slack`. If that is over the target cap, or free space is under `bounds.gcFreeFloorBytes`, one maintenance pass runs, or the root waits for one already in flight (up to 30 seconds). Slack only widens that trigger. Roots that meet at the same time share one pass and its verdict, and a root that arrives within the next minute reuses that verdict. A cached admit is reused only while the other workspaces' measured bytes have not grown past what it was reached on, so growth inside the minute starts another pass; with no target cap configured the admit is always reused. A cached refusal stands only for a root that sees the other workspaces over the cap. Afterwards the root is admitted whatever the pass freed, and one `STORAGE_LOW` event records free space before and after, the floors and cap, the bytes reclaimed and whether `holdDeletions` held deletions back; the same object is the receipt's `storage`. A running job that sees free space under `bounds.freeFloorBytes` starts at most one pass per minute and is never cancelled; that pass logs `STORAGE_LOW` with stage `running`.
- **Not enforced.** `cargoHome` and `toolchains` have no enforcement point. `slack` is used only by the check above (and validation refuses a `slack` at or above `targets`). `retention.wsCapBytes` is deprecated: it is range-checked and ignored. Config validation does not compare `bounds.gcFreeFloorBytes` with `bounds.freeFloorBytes`.
- **Defaults changed.** `bounds.incrementalTrim` and `buildRules.reclaimBuildTargets` are on by default, as the rk-storage brief sets them. `holdDeletions` stays off by default, but it now means the hold classes above.

## Free-floor eviction (`bounds.gcFreeFloorBytes`)

Bootstrap writes `bounds.gcFreeFloorBytes` as 10% of the managed volume. That is a large number on a host whose free space is held by scratch or virtual machines: a pass under the floor shrinks the cap to the targets plus the floor, lifts the pins and the top-K, and evicts every idle target past the 30-minute grace. So read what the floor would take before the first applied pass.

- **Always armed.** The effective cap is the smaller of the configured cap and what keeping the floor allows, pins and top-K no longer protect a target, and `pressureEviction` is `"armed"`. No marker or dry run is needed to arm it. The hard `bounds.freeFloorBytes` floor triggers a pass at admission like the soft floor, and neither refuses.
- **Dry run.** A requested `STORAGE_GC` dry run (`rustright storage prune --dry-run`, without `--broker skip`) is the operator-visible plan. Its `planned` rows carry the floor's reason (`disk-floor-eviction`, against `cache-budget-eviction` for the cap), and it deletes nothing. It still writes `<control root>/state/gc-pressure-armed.json` and logs `STORAGE_PRESSURE_ARMED` as a record that a dry run ran; nothing reads the file to decide whether the floor applies.

Host sequence for a host that predates the budget:

1. Build and install the broker.
2. Add the `buildBudget` block to the host config by hand and remove the explicit `bounds.targetCacheCapBytes` and `sccache.maxSizeBytes`. Do not use `bootstrap --force` unless the host has nothing else: it regenerates tools, shims, defaults, `outputPolicy`, `sccache`, roots and the host-derived bounds, and carries the rest of the live config over (see `using-the-broker.md`).
3. Run `rustright doctor --json` and check the effective caps and `bounds.gcFreeFloorBytes` against the volume's free space.
4. Run a `STORAGE_GC` dry run and read the `keepScore` ranking and the planned reasons: `disk-floor-eviction` is what the floor takes, `cache-budget-eviction` is what the cap takes. The floor is already armed, so the next applied pass takes what the dry run planned.
5. Allow the first applied pass.

## Where the 252 GB of targets goes

About 223 GB is the live warm target of roughly 20 primary app checkouts, all used within two days. The largest are heardright (46 GB, one target adopted from its old `tauri-app-next` workspace on 5 Oct), cutright (44 GB), scraperight (20 GB), postright (19 GB) and rustright (17 GB). Deleting one of these forces a cold rebuild.

Stale and reclaimable is about 32 GB. Both entries were last used before one-target-per-checkout went live:

- cutright `apps/cutright/src-tauri`, workspace `abdd6d3d60e2`, 11 GB
- viewright `src-tauri/qa-e2e`, workspace `cb2bd41b9d01`, 21 GB

These are removed only on Adrian's go, while deletions are held.

The 756 idle non-primary entries hold no bytes; their targets were evicted before the hold.

## Not the broker's

Measured with du on 17 Oct, not counted above. Each needs its owner, not RustRight:

- `/Volumes/D/scratch`: 157 to 205 GB. One HeardRight ASR experiment, `heardright-asr-opt-20261016`, is 117 GB.
- `/Volumes/D/tart-home`: 104 GB of virtual machines.
- `/Volumes/D/rightkit-publish`: 78 GB, about 3 GB per retained release.
- Everything an agent writes outside a broker job, on either drive.
