# RustRight: a resource-aware layer over Cargo

Architecture v0.2 — 8 October 2026  
Status: proposed architecture; no implementation or measured savings claimed. v0.2 adds sections 11–16 from a review of the existing RightKit build-control implementation and an adversarial review of this document on 8 October 2026.

## 1. Product contract

Keep Rust, Cargo, Cargo.lock, and the existing compiler semantics. Add a local-first control plane for storage accounting, build admission, cache policy, diagnostics, and safe maintenance across projects and AI agents.

The user-facing promise is: **make build resource consumption explicit, bounded where technically enforceable, and explainable without sacrificing correctness.** A disk target or a memory reservation is not an unconditional hard guarantee: active builds, pinned artifacts, other applications, and a single large compiler process can exceed a planning budget. Report that condition rather than silently deleting active data or suppressing errors.

The initial runtime has no LLM dependency, paid service, cloud account, or custom Rust syntax. Optional AI assistance can explain a structured report or propose a patch. The deterministic policy engine decides what is executed.

## 2. What is actually being managed

Separate five categories before proposing cleanup:

1. Downloaded registry/git source material in Cargo's home.
2. Intermediate compilation output, incremental state, generated build-script output, and final development artifacts.
3. A compiler-result cache such as sccache, which is an additional storage layer.
4. Rust toolchains, installed targets, components, and installed developer tools.
5. Duplicated worktree and editor-analysis build directories.

Cargo currently distinguishes final artifacts from intermediate output, with configurable target and build directories. Its documented automatic garbage collection covers downloaded global-cache content, not compiled build artifacts. [R1, R2]

Do not infer the user's largest category without measuring it. Report logical file size and allocated disk size separately when possible. Hard links, copy-on-write files, filesystem compression, and snapshots can make apparent size differ from actually reclaimable space. Mark unsupported accounting as approximate.

## 3. Architecture

```text
CLI / IDE adapter / agent launcher
                 |
            Invocation broker
                 |
       Policy + resource scheduler
          /          |          \
 Artifact catalog  Cargo adapter  Metrics recorder
          |          |                 |
     Safe reclaimer  Cargo -> rustc     Reports
                         |
                  optional sccache
```

RustRight is implemented in Rust ([ADR 0001](decisions/0001-rust-broker.md)); the RightKit Node broker & clients are the behavioural specification, preserving protocol, state layout, native containment semantics & supervised per-user service. Keep the initial dependency graph modest. The proposed CLI provides read-only diagnostics when the coordinator is unavailable.

The coordinator is an ordinary proposed local component, not a service being started by this document. It uses a per-user authenticated local endpoint and restrictive filesystem permissions. Its job/control endpoint must not accept unauthenticated network requests. The separate Windows sccache loopback endpoint retains the explicit trust limitation in section 15.

### Modules

**Inventory/catalog.** Discover only registered project roots or explicitly requested scan roots. Use Cargo metadata, effective invocation configuration, and observed artifact locations. Preserve JSON workspace state with keys derived from canonical roots & resolved through section 4's same-repository adoption alias. Record canonical paths, volume identity, worktree identity, toolchain information, last broker-observed use, advisory sizes & scoped pin state. SQLite is deferred unless cross-volume queries establish a need. A scan is interruptible and rate-limited.

**Cargo adapter.** Pass ordinary Cargo arguments through, preserving exit codes, signals, compiler JSON, diagnostics, and executable paths. Reject unsupported transformations instead of guessing. Version-gate newer configuration keys. The current build-directory setting can relocate intermediates; older toolchains can use isolated target directories with tested artifact-path discovery. [R1, R2]

**Scheduler.** Admit builds using disk headroom, measured memory demand, CPU allocation, priority, and active-workspace state. Preserve Cargo's internal job coordination rather than adding a conflicting per-process semaphore.

**Cache adapter.** Reuse sccache for supported compilation results. Let the upstream cache implement its compiler correctness keys. RustRight owns aggregate budgeting, profiles, diagnostics, and lifecycle—not a home-grown replacement compiler cache.

**Reclaimer.** Prefer whole inactive managed generations in v1. Fine-grained interpretation of Cargo-internal files belongs in a versioned adapter with regression tests, not an unversioned generic deletion routine.

**Diagnostics.** Join Cargo timing and dependency information with invocation history, cache statistics, and process metrics. Distinguish observed explanations, inferred explanations, and unknown causes.

## 4. Artifact storage and reuse

Use one configured managed root per selected volume & one persistent current generation per resolved cache identity. Canonical roots normally yield distinct keys; preserve the existing same-repository adoption exception below. All registered target triples & profiles for one resolved identity remain in its generation. Builds run in the primary checkout through the gate's commit snapshot; no worktree, clone or branch is created (gate contract §1; BROKER-CONTRACT.md §3).

```text
<configured-data-root>/build-control/      (rightkit-build-control/ on a host that has not run the managed-roots migration)
  ws/<workspace-key>/
    state.json
    g/<generation>/{target|t}/...
  global/compiler-cache/...
  trash/...
```

Preserve each generation's recorded `state.json.leaves` selection: new generations use `target`; existing `t` remains supported. For legacy state without a selection, current source chooses the nonempty leaf, or newer build activity when both have data; do not silently relocate either. An unselected sibling is only a cleanup candidate after exclusion & revalidation of leaf ownership, active/unreaped writers, consumers & grace. Preserve each worktree's stable path across ordinary source edits. Do not create a new directory for every commit or dirty-file change. Let Cargo perform normal source invalidation. Preserve live layout & Cargo invalidation across ordinary compiler/profile/input changes. Rotate only for explicit supported transitions such as uncertain writer death or idle-generation eviction; record cause & preserve old-owner protection. Expire inactive generations under policy.

**Existing cache-root adoption.** `ThinState.workspace` can resolve an outer cache root to one warm nested workspace's key/target within the same repository. Current `#decideAdoption` requires exactly one eligible candidate whose bytes exceed twice the outer root's own current-generation bytes; it excludes nested repositories & already-adopted candidates. `adoption.json` persists an accepted mapping; declined decisions may be reconsidered after own-generation rotation. This aliases cache ownership without moving files, not arbitrary sharing across worktrees. Source validates the adopted identity & protects adopted keys from whole missing-root reclamation; that skip is not a blanket generation pin. Current adoption selection does not itself refuse active owners. Extraction must bind every alias to the same scheduler exclusion, writer/resident state, consumer pins & byte accounting; resolve before admission & revalidate after waits so a changed mapping cannot use a permit for the wrong key. New adoption/remapping must defer while either identity has active/unreaped owners or consumers, & serialize with GC. Preserve valid mappings during migration; diagnose broken identity/missing mappings instead of silently assigning another writable cache. These protections require qualification, not an assumption that current source already provides them.

RustRight's generation identifier is for administration, not proof of artifact compatibility. Correct reuse can depend on compiler version, platform target, feature set, profile, flags, dependency contents, paths, environment inputs, and native SDK/build inputs. A crate name/version or a Cargo.lock hash alone is insufficient.

Use sccache across worktrees where supported. Do not promise that it eliminates materialized outputs in each workspace. Keep the shared-cache budget and materialized-workspace budget inside one total, otherwise the optimization can increase aggregate disk usage. [R3]

Do not hard-link arbitrary writable build outputs into an immutable shared store. Optional deduplication may later use immutable objects and verified copy-on-write materialization, with filesystem-specific tests. This is not a v1 dependency.

### Incremental builds versus compiler-result caching

Offer explicit, measured strategies:

- **Interactive editing:** retain incremental state for frequently edited local crates where it improves edit-to-result time; cache eligible dependencies.
- **Disposable CI:** benchmark non-incremental compilation plus shared compiler caching.
- **Storage-constrained:** reduce retained generations and debug-information volume, accepting an explicit rebuild/debugging tradeoff.

sccache does not cache incrementally compiled Rust crates or crates that invoke the system linker, and its Rust documentation calls out procedural macros that read filesystem inputs as a correctness caveat. Do not globally disable incremental compilation merely to report a higher cache-hit percentage. [R4]

## 5. Resource governance

Cargo's jobs setting controls build concurrency, not a hard RAM ceiling. Cargo/rustc also coordinate internal parallel work through a jobserver; build scripts need to cooperate with that mechanism. [R2, R5]

The v1 broker queues whole invocations and assigns their initial jobs budget. It does not claim to change an already running Cargo invocation's `--jobs` setting dynamically. A later jobserver integration is possible only after nested build scripts, sccache, cancellation, and deadlock tests pass.

Priority order is configurable. A sensible initial policy prioritizes an interactive check over a background release build. Multiple agents should join one admission queue instead of each assuming the full machine is available.

Measure compiler and linker peaks separately. Stop admitting additional heavy builds when memory pressure increases. On platforms with suitable process-isolation primitives, add explicit opt-in enforcement. Otherwise label memory settings as soft reservations. A single compiler process that cannot fit must produce a clear diagnostic or follow an explicit abort policy; a wrapper cannot make it fit by assertion.

Unmanaged `cargo`, editors, native build systems, and other applications are outside the broker's full control. Report that limitation. IDE and agent adapters expand coordination coverage; they do not justify claiming control over every system process.

For an external cache volume, record volume identity, not only a path string. A missing or replaced volume must fail or enter an explicitly configured fallback. Never silently fill the internal SSD because an external mount disappeared.

## 6. Cleanup safety model

Automatic removal is limited to re-creatable content in tool-owned, registered managed directories. Order candidates by estimated rebuild cost, not only by age and size, and record the eviction reason so the next build's cold-start receipt names it. Rebuild cost is not a job's `runMs`: receipts include warm no-op builds, tests and resident application runtime. Estimate it from successful compilations whose receipt classifies the start as cold, grouped by workspace, profile and target; take a high percentile; when no cold sample exists for that group, fall back to the heaviest measured group on the host and label the estimate conservative. Unknown cost never ranks a generation as cheap. Never automatically remove project source, untracked source files, Cargo.lock, credentials, installed applications, shipping release assets, or toolchains.

Every admitted writer is bound to its generation & broker workspace exclusion. Cleanup requires exclusive access, no active writer/resident or protected consumer, & proof that the directory is within the managed root. Persist scoped unreaped-writer & release-consumer pins as required by sections 13–13.2; do not revive the removed maintenance-lease engine. Expired timestamps alone do not prove death: use authenticated process/start identity & native reap evidence. PID existence alone is insufficient because PIDs can be reused.

Check canonical containment and reject symlink/junction escapes and traversal. Revalidate immediately before mutation. On Windows, handle open files and delayed deletion safely. For legacy unmanaged directories, produce a plan and require a maintenance window/adoption workflow rather than performing automatic pruning during unknown builds.

A cleanup plan contains candidate paths, reason, measured size, estimated physically reclaimable bytes, writer/resident/pin state, and expected rebuild cost when known. Prefer low-value inactive generations. Build cost estimates come from recorded timings and are labelled estimates.

Advance current-generation state when necessary & rename the candidate to same-volume trash under workspace exclusion. Release exclusion before recursive deletion. Preserve enough identity to resume safe trash cleanup after a crash, without adding the removed trash-intent transaction engine. Rename does not itself reclaim bytes. Count pending trash against the quota; retry failed deletions & isolate errors per entry so one failure cannot skip other maintenance. Never claim that a rename has freed disk space.

Source-root absence alone is not proof of permanent removal. Record first-observed absence independently of workspace age, verify source-volume identity & mount state, coordinate replica/worktree replacement, & revalidate before reclamation. An unavailable or replaced source volume preserves its warm generations. Keep post-build consumer grace & unreaped-writer pins even under pressure. Start bounded reclamation at a soft free-space threshold above the hard admission/cancellation floor; retain emergency refusal & cancellation at the hard floor.

Crashes, coordinator restart, disk-full conditions, cancelled builds, corrupted catalog entries, filesystem errors, and cache-server failure must have tested recovery paths. If safety cannot be established, skip cleanup and report why.

If the quota is exceeded but everything is active or pinned, do not violate pins. Reject/queue new builds or request an explicit policy change. Free-space accounting is a sampled observation, not an atomic reservation against every application on the machine.

## 7. Optimization beyond cleanup

**Rebuild explanation.** Record compiler version, effective flags, profiles, feature selection, relevant environment/configuration, dependency graph changes, and worktree identity per build. Explain a rebuild when there is evidence. Cargo-internal diagnostic tracing may be used behind a versioned adapter, but is not a stable public contract.

**Dependency/feature report.** Use Cargo's dependency-tree and feature views to identify duplicate versions and unexpected features. Do not automatically unify dependencies, remove features, or claim that separate builds are always redundant. [R6]

**Debug profiles.** Provide an opt-in limited-debug profile and a separate full-debug profile. Development builds keep Cargo's incremental default and must keep a stable code-signing identity across rebuilds (a real Team identity, never ad hoc), so macOS TCC grants survive each rebuild; signing itself belongs to the release tooling, and no RustRight profile may degrade it. Cargo supports explicit debug-information levels and per-package overrides. Lower debug detail trades away debugger capabilities; it is not free optimization. Keep release settings unchanged until tested. [R7]

**Editor budget.** Surface rust-analyzer's extra target-directory use and memory/thread settings. Existing unmanaged editor targets are report-only inputs for doctor & excluded from managed GC. New managed editor integrations must route through broker policy; an extra target directory requires an explicit, measured policy decision, not an implicit exemption from managed output rules. [R8]

**Linking and code generation.** Identify whether the bottleneck is frontend checking, monomorphization, code generation, a native dependency, or final linking. Benchmark only platform-supported linker alternatives and code-organization changes. Do not advertise one linker/configuration as universally best.

**Fast checks.** Prefer `cargo check` for early diagnostics where an executable is not needed. It skips final code generation, but does not replace builds, tests, or release validation. [R9]

**Runtime optimization.** Keep a separate report and benchmark suite for allocations, throughput, binary size, startup, and profiling-guided changes. Build-cache optimization does not intrinsically accelerate the shipped application.

## 8. Proposed interface

These commands are a product design, not commands installed by this document:

```text
rustright doctor
rustright status --json
rustright build -- <ordinary Cargo build arguments>
rustright check -- <ordinary Cargo check arguments>
rustright explain --last-build
rustright prune --plan
rustright prune --apply <plan-id>
rustright pin <generation-id>
rustright profile compare <profile-a> <profile-b>
```

The apply path must revalidate a plan; an old plan is not unconditional permission to delete its paths. JSON output is a stable versioned contract for editors and coding agents. A future `cargo right ...` alias can expose the same functionality without replacing Cargo itself.

Illustrative policy—not tuned to the user's machines:

```toml
schema_version = 1

[storage]
managed_budget_gib = 60
minimum_free_gib = 20
protect_active = true
protect_pinned = true
missing_volume = "error"

[scheduling]
interactive_priority = true
max_heavy_builds = 1
memory_mode = "admission-estimate"

[cleanup]
managed_only = true
legacy_targets = "report-only"
trash_counts_toward_budget = true
```

## 9. Delivery gates

**RR0 — Read-only evidence.** Correctly inventory registered projects, external volume locations, worktrees, source caches, toolchains, and editor directories. Produce reproducible reports without mutating source or caches. Record cold build, no-op build, small edit, branch switch, and multiple-worktree workloads on Mac and Windows.

**RR1 — Transparent broker.** Ordinary build/check/test commands retain output and exit semantics. Concurrency is coordinated across managed invocations. Cancellation proves process-tree death or records unresolved ownership while isolating new work & protecting old output. Direct Cargo/rustc/rustdoc/rustup bypass by managed agents fails closed. Any operator exception must be explicit, logged & outside ordinary managed-agent execution. **Acceptance on each native host:** pass 100% of a versioned fixture matrix covering build/check/test success & failure, stdout/stderr payload forwarding, exit codes, client disconnect, queued/running cancellation, uncertain reaping & direct-tool denial. Compare Cargo payload bytes separately from labelled broker diagnostics. Every cancellation must produce either verified death or a durable unresolved-owner record; zero subsequent writers may enter an unresolved generation, & 100% of managed-agent bypass attempts must be denied.

**RR2 — Managed storage.** Isolated generation directories work with Tauri and packaging paths. External-volume disappearance cannot cause an unnoticed internal-disk fallback. Corrupt/missing cache content produces a rebuild or explicit error, never a falsely successful result. **Acceptance on each native host:** 100% of missing/replaced/unreadable-volume fixtures fail closed with zero build/cache writes outside the configured data root; internal control-plane diagnostics remain permitted. Corrupt/missing-cache fixtures yield zero false-success receipts. Native Tauri & packaging fixtures resolve outputs to the generation actually used, including metadata-to-admission rotation & post-build GC pressure; all expected artifact hashes must match the successful build through sealing.

**RR3 — Safe reclamation.** Tests cover concurrent build/prune, PID reuse, symlink/junction escape, pins, corrupted catalog, interrupted deletion, full disk, Windows open files, and unmanaged builds. Active, unreaped & consumer-pinned generations are never deleted. Delayed trash deletion must release workspace admission; deletion failure retains byte charges & allows independent maintenance.

**RR4 — Optimization proof.** (#37) Compare baseline against managed profiles using the same commit, toolchain, target, features, hardware, and workload. Report total allocated cache bytes, actual reclaimed bytes, build wall time, edit-to-result time, compiler/linker peak memory, I/O, hit/miss reasons, and failures. Include no-op overhead and repeated trials. Do not ship changes justified only by hit rate.

**RR5 — Wider adoption.** (#57) Test at least two independent real applications. Publish configuration migrations, an uninstall procedure with explicit management removal (#58), and the supported Cargo-version matrix (#59).

## 10. Existing work and maintenance

Reuse sccache instead of rewriting compiler caching. Study selective cleanup tools as prior art. The cargo-sweep repository currently explicitly warns that it is unmaintained, so it should not be adopted as an unattended deletion dependency without an ownership and safety review. [R10]

Keep Cargo-internal assumptions behind adapters. Maintain a stable and candidate-toolchain test lane. When Cargo adds overlapping functionality, delegate to it and remove redundant code where safe.

An AI implementation task should include a bounded module, specified inputs/outputs, fault cases, tests written independently of the implementation, and a rollback condition. Never allow an agent to loosen cache-correctness checks merely to improve a benchmark.

## 11. Relationship to RightKit build control

RightKit (`tools/rightkit/packages/build-control-*` in the `claude` workspace) already runs a managed Cargo broker on macOS and Windows. Its canonical contract is `tools/rightkit/docs/RIGHTKIT-THIN-BUILD-CONTROL.md`. RustRight is not a second implementation. Treat this document as the product specification for extracting that broker into a standalone product, amended with the contracts RightKit learned in operation.

Parity on 8 October 2026:

| RustRight module / gate | RightKit today | Status |
|---|---|---|
| Invocation broker, shim, deny direct Cargo | `rustright cargo`, agent hooks, digest-pinned tools | Live |
| Scheduler: queue, priority, workspace locks | `ThinScheduler`: five lanes, compile-budget units, 30 s age boost; blocked heavy jobs can starve (section 13.1) | Partial |
| sccache adapter with health admission | Client-side sccache gateway; `CACHE_ADMISSION_BLOCKED` before spawn; failed connection probes cancel unfinished compile jobs (section 13.1) | Partial |
| Per-workspace generations, rotate only on unproven death | In-broker cancellation keeps the generation on `REAPED`; broker restart rotates every active writer unconditionally (`thin-state.mjs` `recoverActive`, verified at `claude@721c3f1`) | Partial; regression |
| Process containment, PID-reuse safety | Process group on macOS, Job Object on Windows, creation-time identity | Live |
| Disk floor admission plus mid-build pass | `freeFloorBytes`; below it (or over the cap) the broker prunes and admits, logging `STORAGE_LOW`; a running job is never cancelled for storage; proactive reclamation is not coordinated (section 13.1) | Partial; soft pre-admission pass live (rk-storage); the hard floor now prunes instead of refusing; section 13.1 item 6 partly closed |
| GC: never active, LRU idle eviction, rename to trash | `ThinState.gc`; unreaped-generation protection & maintenance fixes remain (sections 13 & 13.1) | Partial; safety gap. Scheduled pass and keep-score eviction of primary targets live (rk-storage); unreaped-generation protection not changed by rk-storage |
| Receipts, metrics, rebuild explanation | NDJSON receipts, `build-resources.v1`, cold/warm classifier | Live, partial |
| Cleanup plan, dry run, apply | storage CLI dry-run/apply, same-volume Trash | Live |
| Volume identity | `externalRoot.volumeId` in config | Recorded, not verified at startup (#64) |
| Missing volume fails closed | Broker probes the data root and refuses with `EXTERNAL_ROOT_UNREADABLE` on macOS since `claude@09dcd98`; the storage CLI's `managedStorageRoot` still has an implicit system-temp fallback in workstation mode (section 13); Windows unprobed | Partial |
| Memory enforcement | Budget units; live free-memory guard on Windows only, macOS deliberately unguarded (`thin-job-service.mjs`, `ThinScheduler` construction) | Partial |
| Identical-request coalescing | `coalescedClients` merges running jobs without source identity; can return stale results (section 13.1) | Partial; correctness gap |
| Lifecycle events, doctor, watchdog | Source emits lifecycle heartbeat; macOS watchdog targets system launchd only, with qualification gaps in section 15; doctor missing; Windows control root still data-root default | Partial; source availability is not installed qualification |
| Request evidence classes | Source accepts default class2 input-closure checks & class1 clone/protection paths; per-user extraction qualification requires the explicit gate in section 15 | Source present; deployment qualification separate |
| macOS service identity | Per-user extraction baseline; class-1 `_rightkit` system-daemon installer also exists in source (section 15), installation/qualification unverified here | Decided 17 Oct 2026 (#60): class-1 is not ported; the typed refusal RK_CLASS1_UNAVAILABLE is permanent |
| Generation pins | Native OpenSSL keys only; unreaped writers & release output consumers lack generation pins (sections 13 & 13.2) | Missing |
| Dependency/feature report, profile compare, editor budget | None | Missing |
| RR4 measured optimization proof | One v2.8 cache experiment | Missing |
| RR5 independent applications | First-party apps only | Missing |
| Broker/client extraction; optional Rust shim or rewrite | Existing Node broker & native addons form the extraction baseline; Rust options require RR4 benefit & parity evidence (section 16.1) | Proposed baseline; Rust option deferred |

Test evidence: about 530 `test()` cases across the build-control packages; the contract document records 304/304 plus a 57/57 Windows native set at v2.8.

RR0 remains unverified until retained Mac/Windows workload evidence covers section 9. (#56) RR1 is not met: unresolved-writer protection & remote ownership defects in sections 13–13.2 violate its criteria. RR2 & RR3 are partial: volume identity, fallback, cleanup & output-consumer protection remain open. RR4 & RR5 are not qualified. Component availability above does not qualify an entire gate.

## 12. Amendments from RightKit operation

The following are gaps in sections 1–10 that RightKit's incident history (`docs/incidents/2026-08-21-broker-crash-loop.md`) and acceptance work exposed. Each carries its implementation status in RightKit today: **Live**, **Partial**, or **Proposed** (designed, not approved or not built). All are adopted into this architecture regardless of status.

1. **No bypass.** (Live.) RR1 preserves mandatory managed-agent admission. With parallel agents, optional brokering is no brokering. Direct `cargo`, `rustc`, `rustdoc` and `rustup run` are denied for managed agents; an operator fallback is an explicit, logged policy setting, never an ambient path.
2. **Broker liveness.** (Partial.) macOS per-user control-root separation & typed data-root refusal landed in `09dcd98`; Windows defaults still colocate control with data. Current source also includes a 30 s lifecycle heartbeat & a macOS watchdog, whose system-domain restart does not cover the per-user baseline. Installed deployment & watchdog qualification are not established by source presence. Runtime/config/socket/hook assets belong on the internal disk; caches/targets/temp belong on the configured data volume. Reuse existing emitters & root resolver, add doctor, & qualify supervision against section 15's domain, timing & failure cases before claiming recovery.
3. **Client disconnect and orphans at restart.** (Partial. Disconnect survival is live; the restart path reaps first, then rotates every active writer regardless of that result (`thin-state.mjs`, `recoverActive`), so every cutover, crash, or logout during a build is a cold rebuild. Fix before any section 14 work.) A client that disconnects mid-response must not take the broker down. On restart the broker reaps the persisted process tree first; `REAPED` keeps the warm generation, `REAP_PENDING` rotates it while preserving unresolved-owner protection. The resident-recovery branch already conditions rotation on an unreaped result; writer recovery needs the equivalent distinction. A broker must never refuse to boot because one old tree cannot be certified dead; it degrades and keeps serving.
4. **Nested work.** (Live.) Build scripts invoking bare `rustc`, Cargo plugins re-entering Cargo, and `cargo run` are specified: compiler re-entry is delegated without a second compile permit and with cwd authenticated under the admitted root; plugin re-entry goes through the managed shim; `cargo run` releases its compile permit at Cargo's executable-start event and becomes a resident process that still reaps on cancel.
5. **Memory model.** (Partial. Budget units live on both hosts; the live available-memory guard exists on Windows only. The macOS native addon already reads `phys_footprint`; add reclaimable-aware host memory from `host_statistics64`.) Admission uses a machine compile budget in GiB-denominated units: a build root costs its Cargo jobs times measured per-job memory, a test root about half, an analysis root about a third. Lane caps remain a secondary bound. A live available-memory guard applies on both platforms; on macOS it must use reclaimable-aware accounting, not `freemem()`.
6. **Native build scripts.** (#65) (Proposed. Capacity plan v3 steps 2 and 4 are unapproved; only the Windows OpenSSL cache itself exists.) OpenSSL, CMake and cc fan-out dominate Windows cold builds and sccache does not cover them. v1 controls native fan-out through Cargo jobs/jobserver allocation plus supported native-tool controls such as `CMAKE_BUILD_PARALLEL_LEVEL`; an inherited `NUM_JOBS` override is not an independent cap because Cargo sets it for build scripts [R11]. Measure peak concurrent compiler children in OpenSSL/CMake fixtures against the configured budget. The first artifact cache is OpenSSL keyed by its full effective recipe, with reference-lifetime pins tied to consuming targets.
7. **Cargo configuration.** (Live.) Ancestor `.cargo/config*` files are read as bounded regular files; settings that cannot redirect tools, outputs, flags, aliases or targets are permitted (RightKit needed `net.git-fetch-with-cli`), everything redirect-capable is rejected with a typed error.
8. **Incremental compilation.** (#66) (Development default live; shipping-only classification needs the bench/raw-shim gate below.) Keep Cargo's default for development; the intended policy sets `CARGO_INCREMENTAL=0` only for shipping profiles to make otherwise eligible non-incremental compilations cacheable; linker-invoking crates & other upstream exclusions still apply. Current `cacheBuildProfile` also classifies default bench & non-Cargo shims as release; qualify explicit semantics for those cases before claiming shipping-only enforcement. Cross-workspace sccache reuse remains constrained by the recorded compiler-cwd behavior; do not repeat that settled experiment without changed upstream evidence.
9. **Activation approval.** (Proposed; does not exist today.) Runtime cutover refuses to activate without an approval record for the exact commit. An unapproved activation already caused one 5-minute-to-20-minute cold-build regression.

10. **Fixed-path, in-place install (decision: Adrian, 2026-10-17, "no new id, no new folder, for every app").** The broker is installed and updated IN PLACE at ONE fixed path with ONE stable identity. The live runtime is always `<runtime_root>/runtime/`, where the runtime root is its own directory at the final RustRight path (macOS `~/Library/Application Support/RustRight`, Windows `D:\.rustright`), apart from the control and data roots (macOS: `runtime/RustRight Broker.app`, bundle id `dev.rightkit.rustright-broker`; Windows: `runtime
ustright-broker.exe` and `rustright.exe`). The LaunchAgent plist, the Windows task launcher (`broker-launch.vbs`) and every agent shim name that path directly: no `runtime-current` link and no `runtime-<digest>` folder. Reason: macOS TCC keys Removable-Volume grants partly to the executable path, so every new path could re-prompt and wedge the broker in `open()` (Incident 11 October 2026, issue #47), and Windows RedirectionGuard refuses a non-admin link from elevated sessions (#9).
    - **Stage.** The candidate is verified (sha256 pins, bundle layout, content digest, codesign Identifier and TeamIdentifier, approval) into `<runtime_root>/runtime.next/`, and the staged client runs a `--version` self-test while the live broker still serves. Nothing is launched from a new path: the macOS preflight that did so is gone. A failed check leaves the live broker and `runtime/` untouched.
    - **Cutover.** drain, stop, `runtime` to `runtime.previous` (replacing an older one), `runtime.next` to `runtime`, health probe and start from the fixed path, health check. On failure: stop, `runtime` to `runtime.failed`, `runtime.previous` to `runtime`, restart. The path and identity the OS sees never change. On Windows a rename that hits a sharing violation (5, 32, 33) after the stop is retried for about 10 seconds.
    - **Migration.** A host still on `runtime-current` to `runtime-<digest>` moves at its next cutover: the current target becomes `runtime.previous`, plist/task/shims are rewritten to the fixed path, and the link is removed on commit. The first cutover into the runtime root also moves the runtime found under the control root to `runtime.previous` there (see "Rename to RustRight (#91) and the runtime root"). Other `runtime-*` directories are legacy and are left to the retention collector.
    - **Provenance.** Receipts and the runtime manifest record version and content digest (`contentDigest`); the directory name no longer carries it.
10. **Catalog scope.** (Live.) JSON workspace state with keys derived from the canonical root's SHA-256 & resolved through section 4's same-repository adoption alias is sufficient; section 3 defers SQLite until measured cross-volume query needs justify it.

### Rename to RustRight (#91) and the runtime root

Adrian, 2026-10-17: RustRight is the proper name. The names that no other tool reads are renamed on both hosts with the fixed path (item 10), and the live runtime moves to its final RustRight path in a **runtime root** of its own, so macOS access is granted once. The control and data roots do NOT move: other tools share them. Roots migrate later with RightKit (rightkit#293); runtime is already at its final path so the macOS grant never changes again.

| Surface | Was | Now |
|---|---|---|
| Client (agent-bin on both hosts, `.cmd` on Windows) | `rustright cargo|rustc|rustdoc|list|status|attach|cancel...` | `rustright cargo|rustc|rustdoc|list|status|attach|cancel|pause-admission...` |
| Old client name | the client | `rightkit`, retired (#91): refused by name, not forwarded. The binary run as `rightkit` prints `rightkit: retired name of the RustRight client (#91); run the same command as rustright` and exits 125 before anything reaches the broker; the installer no longer writes the entry, and an upgrade removes the forwarder an earlier install wrote (a foreign file of that name is left alone). Until then it was a forwarding shim that printed `rightkit: deprecated, use rustright` and behaved identically |
| Messages and error prefixes | `rightkit: ...` | `rustright: ...` |
| macOS launchd label | `dev.rightkit.build-control-managed` | `dev.rustright.broker` (the old label is booted out and removed at cutover) |
| macOS bundle | `RustRight Broker.app`, id `dev.rightkit.rustright-broker` | unchanged (see below) |
| Windows scheduled task | `RightKitManagedAgentBroker` | `RustRightBroker` (the old task is removed at cutover) |
| Windows pipe | `\\.\pipe\rightkit-build-control` | `\\.\pipe\rustright-broker` |
| Windows task definition file | `rightkit-broker-task.xml` | `rustright-broker-task.xml` |
| macOS socket | `<control root>/broker.sock` | unchanged: it stays in the control root |
| **Runtime root** (macOS) | `<control root>/runtime` | `~/Library/Application Support/RustRight/runtime/` (`runtime.next` and `runtime.previous` beside it in `~/Library/Application Support/RustRight/`) |
| **Runtime root** (Windows) | `<control root>\runtime` | `%LOCALAPPDATA%\RustRight\runtime\` (`runtime.next` and `runtime.previous` in `%LOCALAPPDATA%\RustRight\`) after the host's migration (#54); `D:\.rustright\runtime\` until then |
| macOS control root | `~/Library/Application Support/RightKit/build-control` | `~/Library/Application Support/RustRight/build-control` after the managed-roots migration (Adrian, 2026-11-04: the broker's data is RustRight's) |
| macOS data root | `/Volumes/D/.rightkit-managed` | `/Volumes/D/.rustright` after the managed-roots migration; `.rightkit-managed` stays as RightKit's gate root |
| Windows control root | `D:\.rightkit-managed` | `%LOCALAPPDATA%\RustRight\build-control` after the host's migration (#54, Adrian 2026-11-02: apps live on the internal drive; named `RightKit\build-control` before 2026-11-04) |
| Windows data root | `D:\.rightkit-managed` | `D:\.rustright` after the managed-roots migration; `.rightkit-managed` stays as RightKit's gate root |

Path table (final):

| | macOS | Windows |
|---|---|---|
| Runtime root (`--runtime-root`, `RUSTRIGHT_RUNTIME_ROOT`) | `~/Library/Application Support/RustRight` | `%LOCALAPPDATA%\RustRight` |
| Live runtime | `<runtime root>/runtime` (`RustRight Broker.app` inside) | `<runtime root>\runtime` |
| Staged / rollback / failed | `runtime.next`, `runtime.previous`, `runtime.failed` in the runtime root | same |
| Rollback journal | `<runtime root>/.runtime-rollback.json` | same |
| Control root (config, approval, fence, socket, logs, plist or launcher, `agent-policy/`) | `~/Library/Application Support/RustRight/build-control` (`RightKit/build-control` before the managed-roots migration) | `%LOCALAPPDATA%\RustRight\build-control` (`...\RightKit\build-control` before it) |
| Data root (`build-control/`, `state/`, `logs/`, `receipts/`, `snapshot-leases/`, `snapshot-requests/`, `attestation/`, `tmp/`, `agent-bin/`, `agent-policy/`, `zig/`, `ownership-install/`) | `/Volumes/D/.rustright` | `D:\.rustright` |
| Gate root (RightKit's `snapshots/`, `trusted-gates/`, `pins/`, `build-ownership/`, `scan-tools/`, `checkers/`, `runs/`; `broker.gateRoot`) | `/Volumes/D/.rightkit-managed` | `D:\.rightkit-managed` |
| Agent entries | `rustright` in `<control root>/agent-bin` and in `<data root>/agent-bin` (the `PATH` entry); never `rightkit` (a forwarder an earlier install wrote there is removed). `/Volumes/D/.rightkit-managed/agent-bin` is a link to `<data root>/agent-bin` after the migration | the one `agent-bin` under `D:\.rustright`; `D:\.rightkit-managed\agent-bin` is a junction to it after the migration |

**The bundle id is not renamed.** macOS privacy grants (TCC), such as Removable Volumes, are keyed to the signed bundle's identifier. Adrian granted
`dev.rightkit.rustright-broker` on 17 October 2026. A new id would discard that grant and prompt again, which is what "no new id" (Adrian, 2026-10-17) forbids.
The bundle is still named `RustRight Broker.app`; only its identifier keeps the old spelling.

Kept on purpose, because other tools read them: the bundle id; the protocol and ownership schema strings
(`rightkit.build-control.client.v2`, `rightkit.build-control.runtime.v2`, `rightkit.build-control.agent-shims.install.v1`, the `entrypoint: "rightkit"` request field);
the `RIGHTKIT_*` environment names (the `rightkit-build-control` directory is `build-control` since the managed-roots migration, and read under its old name on a host that has not migrated); the `.rightkit-managed-agent-shims.json` ownership file; the `.rightkit-test-env.json` and
`.rightkit-local-build.json` repository files; and the `@rightkit/build-control-policy` package (rightkit#293).

**Never touched.** `agent-policy/` (its hooks run in every Claude session), `scratch/`, `tmp/` and `artifacts/` in any root, and every entry of `agent-bin` that is not a RustRight shim: `right-ctl` stays where it is.
In the data root's `agent-bin` the cutover writes only `rustright`, and only over a file that carries the RustRight shim marker (anything else makes the plan refuse before anything is stopped). It also removes the retired `rightkit` forwarder an earlier install left there, only when that file carries the marker; a `rightkit` file without it is left alone.
A rollback restores the files the cutover touched there exactly as they were (or removes them when they were absent).

**Runtime-root move (the first cutover).** The runtime a host still has under the control root (`<control root>/runtime`, or the target of a legacy `runtime-current` link) becomes `<runtime root>/runtime.previous`:

1. Staging verifies the candidate into `<runtime root>/runtime.next` while the live broker, still under the control root, keeps serving. Gates, the self-test and the drain run against the old layout.
2. The rollback journal is written in the runtime root. It records the prior runtime by its absolute path under the control root, plus the config bytes, the service definition and every shim and agent entry the cutover will rewrite.
3. The old service stops. A failure here restarts it where it is: nothing has moved.
4. Swap, by rename on the same volume (never a copy; a cross-volume rename fails before anything has moved): the prior runtime to `<runtime root>/runtime.previous` (replacing an older one), then `runtime.next` to `runtime`. If the second rename fails the first is undone.
5. The health probe runs from `<runtime root>/runtime`. The plist (or launcher and task), written under the new label (or task name) and naming `<runtime root>/runtime`, and the shims are written; the service starts and is probed.
6. On success: the fence is committed, the journal is discarded, a legacy `runtime-current` link is removed, and the old label is booted out and its plist deleted (macOS), or the old task deleted (Windows). Other `runtime-*` directories under the control root are legacy and are left to retention.
7. On any failure after the swap: `runtime` to `runtime.failed`, and `runtime.previous` back to its absolute path under the control root; the snapshot restores config, definition and shims; the old service starts again. The runtime is back exactly where it was.

Later cutovers swap inside the runtime root only (`runtime` to `runtime.previous`, `runtime.next` to `runtime`), so the path the OS sees never changes.

**Managed-roots migration (opt-in, not the default; Adrian, 2026-11-04).** "How can we leave it as rightkit when we moved the broker out of rightkit ... it should be under d/.rustright." The cutover's explicit `--migrate-managed-roots` flag, never run by detection, renames the entries the broker and the installer own from the old data root to `.rustright` (`rightkit-build-control` becomes `build-control`; `state`, `logs`, `receipts`, `snapshot-leases`, `snapshot-requests`, `attestation`, `tmp`, `agent-bin`, `agent-policy`, `zig`, `ownership-install`) and a control root that is its own directory to `RustRight/build-control`, each by rename on its own volume (never a copy), verified by entry counts, with a journal written before the first rename and after every step. RightKit's gate data (`snapshots`, `trusted-gates`, `pins`, `build-ownership`, `scan-tools`, `checkers`, `runs`) and every other app's leftovers stay in the old root, which becomes the gate root (`broker.gateRoot`, where snapshot binding looks). `<gate root>/agent-bin` is left as a directory link (symlink on macOS, junction on Windows) because every app's `PATH` names it and the directory is shared. A failure reverses every step by the journal. The old whole-root `--migrate-roots` is retired. The full rules, the order and the forwarding rationale are in `docs/contracts/managed-roots.md`.

## 13. Operational findings on the existing broker

Observed on 8 October 2026, in priority order:

- **GC is not fully safe (P1).** On restart, a writer whose process tree could not be reaped is rotated away and its `active` record cleared; GC then classifies that generation as retired and deletes it after the 30-minute grace once over cap, while the orphan may still write into it. Reproduced against a fixture on 8 October 2026. Persist unreaped-generation ownership, pin that generation and keep its capacity charge until death is verified, and let GC skip pinned generations. This precedes any cost-aware eviction.
- Control plane on the external volume: one permission loss on `/Volumes/D` stopped the macOS broker (870 `MODULE_NOT_FOUND` entries from the launchd-spawned node), and `packages/release/managed-cargo.mjs` then fell back to raw Cargo. Resolved for macOS in `09dcd98` (control root internal, typed refusal instead of raw Cargo); Windows remains.
- `managedStorageRoot` in `build-control-core/src/storage.mjs` implicitly falls back to `RUNNER_TEMP` or system temp when the expected volume is absent. Workstation mode must fail closed with a typed refusal rather than inspect/mutate another root. Preserve explicitly configured CI storage: select CI mode/root deliberately & validate `RUNNER_TEMP` or another configured root; mere workstation volume loss must not select CI. Acceptance: missing workstation volume with no explicit root produces zero temp-root writes, while explicit CI configuration works without that volume.
- A heartbeat & macOS watchdog now exist in source; per-user domain support, persistent restart cooldown & native qualification remain open (section 15). The earlier inventory of 146 stale `runtime-*` directories motivates runtime retention; it is a historical observation, not a fresh count.
- 86 `GENERATION_GC_FAILED` ENOENT events from sizing live `rustc*` temp directories; `directorySize` now tolerates vanished entries and active trees use advisory sizes, so this is closed at HEAD.
- Shared `release/managed-roots.mjs` now resolves control/data roots & is imported by the broker. Audit remaining hard-coded callers & converge on that owner; extraction must preserve the dependency boundary or move it once with compatibility coverage, not create another resolver.
- Storage governance spread across eight files and one crate.
- Three byte-identical ownership catalog copies and three duplicated helper modules drift silently; make them build outputs with a digest test.
- `build-control-phase0` and `build-control-staging` are dead code but still wired into the root `package.json` test scripts and phase0 schemas are referenced by evidence JSON; deletion must remove those references.
- Logs are append-only with no rotation, receipts have no retention, and legacy `runtime-<digest>` directories have no GC beyond the retention collector, which keeps `runtime`, `runtime.previous` and `runtime.next`. Moving the control plane to the internal disk makes this unbounded growth on the system volume.
- The earlier `rightkit-browser` lock mismatch is closed: reviewed HEAD & working lock both name 0.2.3, matching its manifest. This verifies that mismatch only, not whole-lock resolvability; retain the managed `--locked` qualification gate.

### 13.1 Validated review follow-up

Opus 5.5/high reviewed current source on 8 October 2026; the lead checked its claims, reproduced scheduler starvation & transient missing-root reclamation in isolated Node fixtures, & returned corrections for a second review. Findings below are source-confirmed; remediation & acceptance checks are proposed. Fixture clocks are simulated, not production benchmarks. Source references are relative to `tools/rightkit/packages/`.

1. **Running-request coalescing can return stale results (P1).** `build-control-broker/src/thin-job-service.mjs` (`#submit`, `#normalize`) merges eligible class2 QUEUED or RUNNING requests by command/environment identity without a per-follower source identity; class1 is excluded. Class2 source now snapshots inputs before execution & re-digests at completion, marking changed inputs as `inputs-mutated`; this is leader-job evidence, not proof of follower input/authority equivalence. A follower also bypasses its own ownership admission. Checks can be disabled or unverified, which must never imply clean evidence. Interim policy: disable automatic coalescing with `coalesceIdenticalRequests=false`, covering the default, explicit deployment configuration & tests; explicit status/watch attachment remains available. Re-enable only with an explicit eligibility boundary before input-dependent admission/preflight, or proven source & authority equivalence with atomic post-await eligibility checks. Preserve per-request validation, follower admission parity, scheduler priority promotion, cancellation ownership & retry boundaries. A `!job.child` guard alone does not specify these requirements. The managed launcher waits for START after RUNNING is recorded, so there is no demonstrated QUEUED/payload-start race. **Acceptance:** edit after leader starts → distinct execution under the disabled-coalescing interim policy; an enforce-mode violation in follower inputs cannot inherit a clean verdict; changes during preflight/index retry cannot share an older result. If merging is re-enabled, an eligible interactive follower must promote a queued batch ticket without preemption.

2. **One failed cache probe causes widespread cancellation (P1).** `build-control-broker/src/thin-cache.mjs` (`#ensureHealthy`, `#recover`) turns a failed connection probe into recovery; `thin-job-service.mjs` (`cacheUnavailable`) cancels unfinished compile-class jobs. Distinguish live-but-unresponsive from confirmed dead. With a live gateway, retry within a bounded deadline, then refuse new admissions with a typed error while preserving existing jobs & the current epoch. Retry exhaustion does not prove process death. Retain existing recovery/cancellation for confirmed death & ordinary job deadline, stall or operator cancellation. Recovery from persistent unresponsiveness requires an explicit policy & native validation before changing running-job behavior. Never replace a gateway underneath active clients: drain them first, or cancel them under an independently justified cancellation policy with an explicit reason before replacement. Strict cache requirements still prohibit uncached fallback. **Acceptance:** transient & repeated probe timeouts leave existing jobs running, bound new-admission wait & emit probe-failure diagnostics; confirmed exit follows recovery policy with affected jobs & cause recorded.

3. **Transient missing source can discard all warm generations (P2).** `build-control-broker/src/thin-state.mjs` (`gc`) classifies a missing source root as dead; grace uses workspace `updatedAt`, not absence duration. Reproduced: age an idle workspace 31 minutes, hide its source immediately before GC, & run below the cache cap; all managed generations disappear. Source files are not deleted. Persist first-observed absence, require at least two observations separated by an explicit absence grace, verify source-volume identity/mount state, coordinate replica replacement, & revalidate exclusion/pins immediately before mutation. Legacy identities without volume proof remain report-only. **Acceptance:** brief disappearance, source-volume loss & two-step replica replacement preserve warm targets; restoration clears absence state; confirmed lasting removal on the same available volume permits safe reclamation.

4. **Aging does not prevent starvation (P2).** `build-control-broker/src/thin-scheduler.mjs` (`#canRun`, `#drain`) skips blocked candidates & admits smaller jobs that fit. Reproduced with budget 3: twenty replacement jobs of cost 1 start while a cost-3 build remains queued across 600,000 simulated ms. After a configured wait, reserve the resources needed by the highest-ranked blocked ticket; stop lower-ranked admissions that consume them, including cost-free readers conflicting with a waiting writer. Unrelated controls/work may proceed; never preempt active holders. Recompute reservations when a ticket starts or is cancelled so stale reservations cannot block the next eligible job. **Acceptance:** the fixture's heavy job starts after reservation activates & conflicting holders release; continuously arriving readers cannot prolong a writer's wait. The bound includes active holders' remaining lifetime, not just the reservation threshold.

5. **Deletion holds exclusion & errors disrupt maintenance (P2).** `build-control-broker/src/thin-state.mjs` (`evictIdleWorkspace`, `gc`'s `discard`) awaits recursive deletion inside workspace state exclusion; idle eviction also retains the scheduler write permit. Idle errors are swallowed by the eviction callback, while retired/dead-root errors can abort the outer pass. Persist the transition & rename under exclusion; reap trash outside workspace exclusion with bounded retries, per-entry diagnostics & physical-byte accounting until deletion succeeds. Isolate maintenance stages so one deletion failure cannot suppress temp/native/cache maintenance. **Acceptance:** delayed deletion releases workspace admission after rename to trash; injected EBUSY leaves trash charged, reports failure & permits unrelated maintenance; restart resumes pending trash work safely.

6. **Disk-pressure reclamation is disconnected from emergency handling (P2).** (#76) `build-control-broker/src/thin-job-service.mjs` (`#admitStorage`, `#startSampling`) rejects/cancels at `freeFloorBytes`; neither schedules proactive reclamation. `gcFreeFloorBytes` is a separate setting used only when GC runs. With disk-floor enforcement enabled, require a soft cleanup threshold above the hard floor & trigger bounded, rate-limited, single-flight reclamation when crossing it. Preserve immediate hard-floor refusal/cancellation, post-build consumer grace & unreaped-writer protection. **Acceptance:** pressure between thresholds schedules safe cleanup without cancellation; pressure below the hard floor retains emergency behavior even when reclamation is slow or impossible. **Status (rk-storage, dd0302a, 5e1daaa): partly closed.** Compile admission runs one rate-limited, single-flight pass when free space is under `bounds.gcFreeFloorBytes` or the budget is exceeded, and that trigger alone never cancels or refuses. The GC also runs every `bounds.gcIntervalMs`. Open: no threshold watch between admissions, and config validation does not require `gcFreeFloorBytes` to sit above `freeFloorBytes`. No issue number is recorded for this change.

7. **Optional/zero cache caps break maintenance (P2).** `build-control-broker/src/config.mjs` accepts an omitted or zero `targetCacheCapBytes`; `thin-job-service.mjs` passes omission as null, but `thin-state.mjs` rejects both. The exception skips subsequent maintenance stages. Define omission as no size ceiling, reject zero at config validation, & keep safe stale/dead-root/orphan, free-disk-pressure, temp & native cleanup independently operable. **Acceptance:** omitted cap does not cause `GENERATION_GC_FAILED` or suppress otherwise due maintenance; zero fails validation; free-disk enforcement still works without a size cap.

Ownership inventory concurrency belongs to section 14, remote/preflight item 3. Rebuilding a binary while `cargo run` remains resident is a **native hypothesis**, not a confirmed defect: exercise Windows replacement & macOS signing behavior before changing resident lifetime or workspace exclusion.

Delivery order: unreaped-generation protection & stale-result coalescing first; cache-probe cancellation next; then missing-root/trash maintenance, proactive disk reclamation & scheduler fairness. Implementations must emit causes & outcomes in lifecycle/job receipts and pass the focused acceptance cases above before performance claims are made.

### 13.2 Astra review: ownership across component boundaries

An independent `gpt-6-astra`/high review on 8 October 2026 found the gaps below. The lead validated source & reproduced both remote ownership races with isolated Node fixtures, a simulated broker & disposable replicas; no native build was run. Repairs remain proposed. Source paths are relative to `tools/rightkit/packages/`.

1. **PREPARING cancellation permits two owners of one replica (P1).** (#78) `build-control-clients/src/remote-worker.mjs` releases its slot guard after persisting PREPARING; installation & broker submission continue without fenced ownership. CANCEL can mark that request terminal before its broker ID is persisted, allowing another request to reclaim the slot. Reproduced: delay the first broker SUBMIT reply, cancel its PREPARING request, submit a second request into the same slot, then deliver the first reply; both requests become QUEUED against the second request's source, with no broker cancellation. Stale-PREPARING reclamation has the same missing proof of owner death. Serialize ownership transitions across cancellation, installation & durable broker mapping; fence stale workers before source mutation or submission, revalidate ownership after installation & at broker SUBMIT, & persist the broker mapping only under the same valid ownership transition. A check separated from mutation by an unprotected await is insufficient. An ambiguous SUBMIT outcome must retain ownership until reconciled through a durable request identity. **Acceptance:** cancel at every PREPARING boundary, delay/lose SUBMIT acknowledgements, & exceed the stale threshold with a live worker; no source replacement while an earlier owner can still submit or run, no cancelled-to-QUEUED resurrection, & no untracked accepted job.

2. **Remote deadlines release source slots before process death (P1).** (#78) `remote-worker.mjs` (`acquireSlot`, `status`, `resolveOwnerFate`) treats deadline expiry, LOST & terminal records as reusable ownership without proving the old process tree stopped. The deadline branch even suppresses cancellation errors. Reproduced: STATUS reports RUNNING, CANCEL fails, yet a second submission replaces the replica & starts another job. Terminal receipts with `reap.reaped=false` also permit reuse. Separate client-visible terminal outcome from source-slot releasability; retain the slot through unresolved submission, cancellation, broker loss & uncertain process death. Require authoritative proof that no old owner can execute; a never-started cancellation may establish that without a reap receipt. **Acceptance:** cancellation acknowledgement alone, failed cancellation, unreaped termination & restart/LOST preserve source bytes & ownership; verified shutdown or broker-authoritative never-started cancellation with a request fence releases the slot; local CANCELLED state alone is insufficient. These source protections precede section 14's remote reuse optimization & complement generation pins.

3. **OpenSSL producer locks can be stolen from live producers (P2).** (#77) `build-control-broker/src/native-openssl.mjs` (`#lock`, `#produce`) declares another process's lock stale after 45 minutes even if its PID is alive. Both producers then use the same work directory; the later producer removes it, & the older producer's unconditional release can remove the replacement lock. Use OS-held exclusion or serialized recovery bound to process start identity & unique ownership; elapsed time alone cannot revoke a live owner, & token checking must not leave a compare/delete race. **Acceptance:** a live producer beyond 45 minutes remains exclusive; dead/reused-PID recovery admits one successor; an old release cannot remove successor ownership or work files.

4. **Release output consumers outlive generation ownership (P2).** `release/build-release.mjs` resolves `managedCargoTarget` once through `cargo-target.mjs` before building & uses that path through sealing. Broker admission can select a later generation after GC/rotation; release code holds no broker generation pin, & a long post-build signing/packaging phase can also outlast cleanup grace. Bind output consumers to the generation actually used by the build, retain a scoped consumer pin through signing/packaging/sealing, & reconcile rotation explicitly. Reading a receipt path alone does not prevent subsequent deletion. **Acceptance:** GC/rotation between metadata lookup & build admission, plus delayed post-build consumption beyond grace, still seals only that build's outputs; pins release after success or verified consumer death, with native host coverage before delivery.

5. **Release retention lock cannot distinguish PID reuse (P2).** `release/artifact-storage.mjs` (`acquireRetentionLock`) records PID & time, but tests only PID liveness; an unrelated process reusing a crashed owner's PID prevents retention indefinitely. Missing/malformed owner records also remain unrecoverable through this path. Reuse `artifactProcessIdentity` & `leaseOwnerState` for retention-lock ownership, persisting compatible `ownerPid`, `ownerHost` & `ownerStartTime` fields plus a unique token. Preserve conservative handling for unavailable start identity; serialize recovery/release & diagnose malformed or unreadable ownership. Token checks alone cannot close a compare/delete race. **Acceptance:** a reused PID cannot block retention, a live owner remains exclusive, concurrent reclaimers cannot both enter, & stale release cannot delete successor ownership.

The remote deadline starts after broker submission today. The dual-host contract specifies an absolute deadline for accepted requests but does not require snapshot/transfer time to consume it; this is a **scope clarification, not a confirmed contract violation**. Define & report preparation, transfer, admission & execution durations separately before choosing a total-operation budget; any cross-host deadline must define clock-skew handling.

Delivery order: close both remote ownership gaps alongside section 13's unreaped-writer protection before changing replica reuse; preserve release consumer ownership before broadening reclamation; then harden native-producer & retention locks. Emit lifecycle causes & ownership dispositions for every refused or deferred reclamation.

## 14. Build-performance findings

Static lock snapshot rechecked on 8 October 2026: SHA-256 `eb7784f30c9a3e2dd024d295388d576259b5b814f3e151eeb5c858dff6f431e1`. Counts below come from parsing that working-tree lock; transitive closure includes every lockfile edge across targets/features, not actual compiled units or measured build cost. Earlier metadata-specific closure counts are superseded. Re-run target/feature-qualified metadata before choosing changes.

| Fact | Value |
|---|---|
| Lockfile packages | 789 |
| Names resolved at more than one version | 77 |
| Lockfile packages depending directly on `syn` | 56 |
| All-edge lock closure of `rightkit-shell` | 485 |
| All-edge lock closure: asr / mcp / embed / agent-tools / browser / qts | 240 / 198 / 223 / 264 / 193 / 182 |

Compile speed:

- Collapse duplicate versions: `windows-sys` at five versions, `base64` four, `syn`, `toml`, `schemars`, `getrandom`, `hashbrown`, `libloading` three each. Owned causes that fully disappear with one fix: `spm_precompiled` drags `base64 0.13` into asr and embed; the `windows` crate splits 0.61 versus 0.62 across nine crates. Partial causes: `rightkit-qa` pins `toml 0.8` but `system-deps` keeps it; `rightkit-tauri` pins `getrandom =0.2.17` but `ring` and `rand_core 0.6` keep it; `prost-build` in qts pulls old `heck` but `glib-macros` keeps it. State per fix which duplicate actually leaves the lock. The remainder comes from the tauri/wry/gtk stack.
- Move every external dependency into `[workspace.dependencies]`; only `serde` and `serde_json` are there today. `sha2` is declared 0.10 or 0.11 across 14 crates, `tokio` carries six distinct feature sets across seven declarations.
- Make `rightkit-ort` the sole `ort` declarer. It already forwards `coreml`, `directml` and `half`, and asr, vad, embed, ocr and qts already depend on it, so this is deleting five direct `ort` lines (six crates, eleven declaration lines, six distinct feature sets) and forwarding features. `rightkit-vad` plus `rightkit-asr` default to `download-binaries`, contradicting `rightkit-ort` policy. Feature unions differ per product, so sccache misses.
- One HTTP stack inside RightKit: `rightkit-mcp` compiles reqwest 0.12 alongside ureq. Keep ureq, add an async transport in `rightkit-http`, drop that reqwest. Tauri and `chromiumoxide` keep reqwest 0.13 plus hyper and tokio-rustls in every Tauri product regardless; the saving is one duplicate reqwest line, not the stack.
- Gate `rightkit-shell`'s tauri/wry dependency behind a feature so non-UI consumers avoid unneeded Tauri dependencies; quantify actual selected closure per consumer.
- Linker: nothing is set anywhere. The broker strips `RUSTFLAGS` from requests and rejects `linker` codegen options (`build-control-core/src/index.mjs:26,332`), so a faster Windows linker must be broker-owned `RUSTFLAGS` for development and release-iterate profiles. That changes every sccache key once per profile and applies to build scripts and proc-macros. Run it as an RR4 experiment with the exact MSVC spelling (`-Clinker=rust-lld` or `-Clink-self-contained=+linker -Clinker-flavor=msvc-lld`) before adoption. Whether macOS Rust 1.98 links with ld-prime is unverified.
- The thin contract's incremental wording needs alignment with `cacheBuildProfile`: source forces `CARGO_INCREMENTAL=0` for the release cache class, including default Cargo bench & non-Cargo shims; development & release-iterate retain manifest/Cargo policy. The intended shipping-only policy in section 12.8 needs explicit bench/raw-compiler classification acceptance rather than claiming these are all shipping invocations.
- Approve and ship capacity plan v3 steps 2 and 4 (`docs/plans/2026-10-05-rightkit-build-capacity-and-dev-parity.md`) before any further sccache tuning.
- Adopt `cargo nextest` in applications; it is already policy-allowed.
- Evaluate broker-owned `CARGO_PROFILE_DEV_DEBUG` & `CARGO_PROFILE_DEV_BUILD_OVERRIDE_*` for opt-in development tuning, preserving full-debug choice & shipping settings. Cargo has no environment mapping for per-package profile overrides, so dependency-wide debug stripping requires manifest changes or separately approved broker-owned config support [R2]. Neither is silently injected today; verify selected settings with the pinned toolchain & policy before adoption.
- Measure shim overhead: every `rustright cargo` (then `rustright cargo`) spawns Node. RR4's no-op trial must report it; this is the one place a static Rust client binary has a per-invocation win.
- Add `[workspace.package]` for shared edition, rust-version and license beside the dependency table, and a `cargo metadata --locked` check in the local verification so a stale lock fails early.

Crates:

- Delete or fold: `rightkit-computer` (deprecated, no tests, no consumers), `rightkit-qts-ggml` (59 lines) into qts, `rightkit-playback` into media, `build-control-phase0` and `build-control-staging` (dead).
- Zero- or near-zero-test crates shipping to applications: hotkeys 0, overlay 0, agent-tools 1, cache 2, audio 3. Gate adoption on unit tests for pure modules.
- 20 of 47 crates have no consumer, and applications pin stale versions (db 0.2.1 versus 0.3.0, shell 0.1.2 versus 0.1.3, logs 0.1.0 versus 0.2.0). Generate an adoption dashboard from `rightkit-versions.json`.
- Preserve published-package consumption for development & shipping. Do not inject `[patch.crates-io]` or parent workspace paths into application builds; those violate RightKit dependency ownership. Optimize the existing publish/adoption pipeline separately, with explicit version bumps & lockfile review.
- Vendored C in `rightkit-qts-ggml-sys` (8 MB) and the 13.9k-line `rightkit-asr` fork are the largest maintenance liabilities; track upstream deltas as patches.

Remote reuse, broker bookkeeping & repeated preflight (adversarial review, Codex `gpt-6-astra`, 8 October 2026; items 1, 2, 4, 5 & 7 verified against `claude@2d8ffef`; item 3 refreshed against `claude@30a7b0fa`; item 6 verified against `heardright@14f239f1`). After section 13's safety & correctness fixes, suggested optimization order is 1, 2, 4, 8, 3, then 5 & 6. This is investigation priority, not measured savings; address these before any broker rewrite:

1. **Remote snapshots defeat warm reuse.** (#71) `remote-snapshot.mjs` builds an archive from a fresh `commit-tree` whose message carries the current timestamp, so identical source trees produce different archive hashes. Independently, `remote-coordinator.mjs` uploads every submission & `remote-worker.mjs` replaces the whole replica through staging, rewriting source mtimes & risking avoidable Cargo freshness invalidation. Removing the timestamp alone fixes neither unconditional step. Use the snapshot's Git tree hash as content identity, skip transfer & materialization when verified replica content matches, & sync changed paths while preserving unchanged files' mtimes and existing validation & exclusive installation. Acceptance: repeated identical submissions transfer zero source bytes, rewrite zero source files & preserve previously fresh workspace units; changed submissions correctly apply additions, edits & deletions without rewriting unchanged files. Compare end-to-end duration, transferred bytes & rebuilt units with the current path.
2. **Repeated history rescans & unbounded completed-job retention.** Output events repeatedly serialize retained history to compute its byte size (`thin-job-service.mjs`, `#publish`). History per job is bounded to 512 events & a configurable byte cap (8 MiB default), but completed jobs remain in memory indefinitely with their histories. Track bytes incrementally, keep a bounded queue, & retire completed jobs to durable receipts while preserving status & attach behavior.
3. **Ownership cache hits still pay for inventory.** (#72) Current `ownership-admission.mjs` launches a fresh input worker before every verdict-cache lookup, including hits; there is no TTL shortcut. It enumerates repository content, reads Git blobs & rebuilds authenticated input evidence; its blob cache dies with the worker. Input workers start before in-flight scan deduplication & have no aggregate concurrency bound; report mode overlaps this work with compilation. Bound workers globally & per repository, then share inventory only with revalidated dirty/untracked content, coverage, repository identity, trust, approvals, catalog & scanner-policy bindings. A HEAD tree hash alone cannot identify those inputs. Acceptance: concurrent submissions respect worker limits; edits or authority changes during inventory cannot reuse an earlier verdict.
4. **Diagnostics time is missing from receipts.** (#73) Without Cargo JSON, completion walks fingerprint directories while still holding the scheduler permit, and `terminalAt` is captured (`thin-job-service.mjs`, `#finish`) before that scan and the receipt write. Reported totals omit the delay. Measure through actual result delivery, prefer streamed freshness evidence, and bound the fallback scan.
5. **Pre-generated bindings still drag generators into builds.** `rightkit-qts-ggml-sys` ships checked-in Windows bindings yet keeps `bindgen` as an unconditional build dependency; `rightkit-qts` requires `prost-build` plus vendored `protoc` for every consumer. Make regeneration an explicit maintenance feature or tool and ship validated generated sources for supported targets.
6. **Repeated app orchestration around incremental Cargo.** Verified in HeardRight's `tauri-app-next/src-tauri/tauri.conf.json` (`build.beforeBuildCommand`) & `tauri-app-next/right-release.config.mjs` (`development.targets.win.build`): every build-hook invocation runs resource preparation, legal notices, sidecar preparation, TypeScript & Vite; Windows dev builds also request NSIS. Measure each stage's existing reuse & cache remaining unchanged work by declared inputs & tool versions, preserving payload checks & stable signing.
7. **Startup before a Rust shim.** Local commands import remote-coordination code eagerly and nothing configures Node's persistent compile cache. Try lazy imports and `module.enableCompileCache()` first; keep the Rust shim proposal (section 16, decision 1) only if measured startup stays significant.
8. **Adoption discovery can block admission.** (#74) `thin-state.mjs` (`#adoption`, `#decideAdoption`) recursively sizes the outer current generation even when a clean advisory measurement exists, enumerates workspace entries & sizes dirty candidates under its state transition lock. `ThinJobService` resolves workspace at submission & again after acquiring its scheduler permit; a missing/stale declined decision can therefore repeat expensive discovery while holding capacity. Reuse generation-bound clean measurements, bound/defer unknown sizing & perform discovery before scheduler admission. After admission, revalidate only persisted mapping/identity; if changed, release the permit & retry bounded admission, never scan or continue under the wrong key. Incomplete discovery must not infer a unique candidate or commit adoption; retain safe existing ownership pending a complete decision. Record discovery duration, measurement freshness, deferred work & result in receipts. Acceptance: clean measured decisions perform zero recursive size walks; unknown sizes respect the scan budget; zero adoption walks occur with a build permit; mapping changes cannot bypass exclusion; RR4 no-op/rotation trials report this overhead.

TypeScript workspace:

- 18 packages each run standalone `tsc` with no project references or shared base config; add composite references.
- The root `test` script chains eight `pnpm --dir` calls serially; three packages force `--test-concurrency=1` where only the broker needs it.
- `packages/release` is 17.2k non-test lines (31.2k with tests) mixing release, ownership enforcement and a pre-broker Cargo guard; split ownership out and delete the guard.

After safety prerequisites, benchmark dependency/feature consolidation, Windows linker/native-build tuning & remote reuse. Finish Windows control/data separation as a reliability prerequisite. This shortlist is not a ranking of measured savings.

## 15. Service model and health surface

**Per-user extraction baseline.** v1 preserves the existing per-user model: macOS LaunchAgent in `gui/<uid>` & a Windows task under its configured user/logon identity. Builds must not gain more authority than their admitted user. Keychain, TCC, signing & Git access require native validation in the actual service session; being the same user alone does not prove inherited grants. Detached Windows work needs an explicit supported login/reboot policy under section 16.2. Multiple users sharing hardware remain outside this single-user admission design.

**Evidence-class boundary.** Current `ThinJobService` defaults requests to class2 & accepts class1. Class2 uses an input snapshot/completion check when enabled; input mutation or missing verification cannot support protected acceptance. Class1 follows clone-based admission, protected invocation & separate evidence recording. Evidence class is a request contract, not proof of service-user identity or installed protection. The per-user extraction baseline supports class2 development only until class1 is qualified; class1 requests must receive a typed refusal rather than silently fall back. This is a required extraction gate, not a claim current source already applies that blanket restriction. Before allowing class1, native fixtures must establish immutable input identity, supported isolation, output binding & correct evidence, with no class2 downgrade after any failure.

**Service-identity alternative in source.** `build-control-broker/scripts/install-class1-macos.sh` also defines a system LaunchDaemon running as `_rightkit`, root-owned runtime/config under `/Library/Application Support/RightKit`, same-volume build inputs & a root watchdog. It requires root for installation. Its presence does not prove activation or permission parity; this review did not verify installation. It is excluded from the per-user extraction baseline until an explicit migration qualifies client authentication, source/output access, signing/TCC/Git boundaries, rollback & uninstall. Never describe both service identities as one installed model.

**Reuse existing health source.** `broker.mjs` starts a 30 s `HEARTBEAT` after listening, on both platform branches. `watchdog.mjs` probes within 5 s, treats heartbeat age over 120 s as stale & supports a 300 s cooldown parameter. Its CLI does not persist/pass `lastRestartAt` across invocations, so the cooldown is not yet an enforced deployment guarantee. Its restart target is `system/<label>`; missing sockets are reported without restart, relying on launchd KeepAlive. The class-1 installer schedules it every 60 s; the per-user baseline needs a domain-aware equivalent. Before adoption, persist cooldown state, bind probes/restarts to expected runtime identity & service domain, & distinguish responsive-but-degraded from ready. Windows watchdog deployment remains unqualified.

**Cockpit is the proposed display.** RustRight owns facts & CLI actions; Cockpit reads the same host-local health contract. No new control protocol is required. `health.json`, its schema, Cockpit integration, retention & the `rustright` command facade are proposed unless separately qualified. (#61)

- Existing lifecycle log: `LISTENING`, `HEARTBEAT`; macOS `DataRootService` adds `DATA_ROOT_UNAVAILABLE` & `DATA_ROOT_RESTORED`. `EXTERNAL_ROOT_UNREADABLE` is a diagnostic code carried by data-root events/responses, not a distinct lifecycle event. During degraded shutdown `BROKER_TERMINATION_SIGNAL` also goes to lifecycle.
- Existing job-service `events.ndjson`: `BROKER_READY`, `BROKER_TERMINATION_SIGNAL`, `CACHE_RUNTIME_BLOCKED`, `CACHE_ADMISSION_BLOCKED`, `GENERATION_GC`, `GENERATION_GC_FAILED`, `TARGET_CACHE_CAP_UNENFORCEABLE`, plus job events. Low storage prunes and never cancels or refuses a job: `STORAGE_LOW` is logged (stage `admission` or `running`) and the receipt carries `storage`. There is no `BROKER_STARTING` emitter. Watchdog emits `WATCHDOG_OBSERVED`, `WATCHDOG_SUPPRESSED` & `WATCHDOG_RESTART` to stdout; installer-selected stdout files retain them.
- Proposed health snapshot: schema version, listening/degraded/down state, external-volume identity/mount state, active/queued jobs, disk floor, cache gateway status, last cold-build cause & runtime/process-start identity. Derive timestamps & expiry from existing heartbeat/probe evidence; a file is a last observation, never proof its process still lives. Write temp-plus-rename with Windows busy-file handling; readers tolerate missing/invalid snapshots.
- Paths come from installed configuration & `release/managed-roots.mjs`, not UI literals. Per-user macOS default is `~/Library/Application Support/RightKit/build-control`; Windows defaults to `%LOCALAPPDATA%/RightKit/build-control` (#54; a host not yet migrated still has its control state in its data root). Lifecycle is `logs/lifecycle.ndjson`; configured job log is `logs/events.ndjson` when explicit controlRoot is supplied, with a legacy `rightkit-build-control/logs/events.ndjson` fallback. Class-1 has its separate root above. Publish resolved paths through status.
- Retention is proposed: rotate logs, expire receipts safely & collect unused runtimes (#63); preserve active ownership & diagnostic evidence. Version the health/NDJSON contracts before relying on them as stable consumer APIs.
- Job endpoint is local. Windows sccache uses unauthenticated loopback TCP; local cache poisoning remains an explicit single-user trust assumption. Class-1 separation does not remove that assumption; stronger isolation requires a separately qualified transport/access boundary.
- Existing CLI operations include list/status/attach/cancel; doctor, pause-admission & the product prune/health facade require implementation & acceptance. (#38, #62) Restart must address the selected service domain & respect active ownership protections.

A native tray remains possible later as another local reader of the same `health.json`; nothing in the broker depends on any display.

## 16. Design decisions and missing gates

Extraction, layout & terminology below define the proposed baseline. Remaining experiments or host-policy choices must close before their dependent delivery gate; none is permission to activate a runtime. Recommendations derive from the 8 October 2026 reviews.

1. **Superseded by [ADR 0001](decisions/0001-rust-broker.md): Rust implementation, Node as specification.** Original recommendation, kept for its parity list: Sections 3 & 11 adopt the existing Node broker as the implementation baseline. A Rust rewrite forfeits two C addons with platform fixes (Windows DACL repair retained in native helpers (current task selects InteractiveToken, not S4U), synchronous Job assignment before IPC start, macOS libproc process-group enumeration and `phys_footprint`), about 530 tests, v2.7/v2.8 native acceptance, runtime cutover machinery, and existing consumers (release package, four agent-CLI hooks, remote coordinator and worker). Recommendation: extract. Move `build-control-{core,broker,clients,policy}` into RustRight as the product, in Node, with the control plane on the internal disk; consider replacing the client shim with a static Rust binary only if RR4 demonstrates material startup savings; any broker rewrite requires a measured reason & a parity gate replaying existing tests against the wire protocol plus native containment acceptance.
2. **Windows service lifetime.** (#68) Current `runtime-cutover-windows.mjs` chooses InteractiveToken because its S4U task path rejected interactive pipe clients; a native DACL helper alone does not prove equivalent noninteractive access. Baseline detached jobs require that configured user session remain available; no auto-login is prescribed. Supporting unattended restart after reboot requires an explicit host-policy decision covering credential storage, screen locking, updates, task identity & client access, with native acceptance. A reboot terminates running processes: durable requests must resolve to verified terminal/lost ownership & safe retry, not claim process survival. Any optional auto-login/automatic lock arrangement needs separately accepted credential-at-rest & session policy before adoption.
3. **Shared dependency artifacts across worktrees.** (#6) Retired: the contract has no worktrees (gate contract §1; BROKER-CONTRACT.md §3). Kept for history: keep isolated workspace targets by default. Dependencies-only sharing is an RR4 hypothesis; define shared-directory ownership, writer exclusion, consumer pins, invalidation & GC before experimenting. Compare 1/2/4 worktrees for rebuilt units, bytes, lock-wait time & end-to-end latency. Do not assume registry fingerprints are path-independent or that fewer rebuilt crates outweigh serialized writers.
4. **sccache net value.** Preserve section 12.8's settled cwd-hashing limitation unless upstream support changes. RR4 must compare sccache on/off in a controlled, approved fixture: development workloads may benefit mainly from eligible dependency compilations, while shipping profiles can also reuse eligible workspace-crate compilations at the same path. Measure hits, end-to-end time, gateway overhead & memory by profile; do not infer value from hit rate. Live managed operation remains fail-closed when configured to require sccache. The v2.8 incremental-policy experiment does not establish its net value.
5. **Per-profile exclusion.** One writer per workspace queues an agent's `cargo check` behind a release build of the same workspace. Cargo locks `target/<profile>/.cargo-lock`; evaluate per-profile-directory exclusion in RR4.
6. **Preserve layout & isolation.** Section 4 adopts `<data-root>/rightkit-build-control/ws/<key>/g/<gen>/{target|t}`, honoring persisted `leaves` records & legacy selection rules. Canonical workspace keys distinguish repositories; preserve same-repository cache-root adoption & its ownership gate in section 4. Repeated submissions reuse the resolved generation/leaf; adopted aliases share one identity, while unrelated roots remain isolated. Any relocation needs an explicit migration experiment demonstrating preserved freshness before activation.
7. **Cost-aware eviction.** Prerequisite: the unreaped-generation protection in section 13, because today's GC can delete a generation an orphaned writer still uses. After that, GC is value-blind: whole generations only, ordered by age and size; sccache's own LRU is uncoordinated with it; an idle current generation is evicted silently and the next build is cold without a stated cause. Cost-ordered eviction uses the estimation rule in section 6, not raw `runMs`. Per-profile or per-triple eviction inside a generation is a later step. **Status (rk-storage, 7618ba4, f9454a8, c018b32): partly closed.** Primary targets are evicted in keep-score order (recency, build frequency, the forecast's cold-minus-warm rebuild time, per GiB held), with pinned and top-K targets kept from the budget pass but not from the free floor once an operator's dry run has armed it (until then the floor only reports). Non-primary targets remain LRU. Open: eviction inside a generation (per profile or per triple). No issue number is recorded for this change.
8. **Stray build output detection.** The rule that no repository may hold a local `target`, `.cache/cargo-target` or unexplained debug output is enforced only by denial on the managed path. rust-analyzer's own target directory, the macOS raw-Cargo fallback, and the 2026-08-21 incident all produced local output nothing detects. `doctor` must scan registered repositories and report them.
9. **Keep the thin state model.** Sections 1–10 use JSON state, workspace exclusion, generation rotation & trash. Scoped safety pins address verified ownership gaps without restoring the removed SQLite lifecycle, maintenance-lease or trash-intent engines. No plain-Cargo bypass is part of managed operation.

Additional delivery gates alongside section 9:

- **Migration.** Preserve `rightkit-build-control/ws/<key>/g/<gen>/{target|t}`, schema-1 state including `leaves`, `adoption.json`, existing receipts & ownership records. Add adoption fixtures for deterministic reuse, ambiguity/nested-repository refusal, invalid recorded identity, concurrent alias admissions, active/unreaped/consumer ownership during new mapping, mapping changes while queued & GC/cutover. Require one exclusion/pin/accounting identity per accepted alias, no active-owner remapping & no deletion through an alias. Test `t` only, `target` only, both nonempty & missing leaf metadata; retain the selected leaf's bytes & warmth, revalidate orphan siblings under exclusion, & never remove the selected leaf as an orphan. Acceptance: for idle warm workspaces with unchanged compiler, inputs, paths & cache contents, zero migration-induced cold starts across cutover. Include active/unreaped, legitimately evicted & toolchain-changed cases; every cold start must carry its observed cause or explicit unknown classification, never falsely blame migration or assert warmth. Safety-driven rotation remains required when death is uncertain.
- **Security.** (#69) Unix temporary-socket tests assert mode 0600 & reject insecure/foreign-owned parents (`build-control-broker/src/utilities.test.mjs`); Windows tests assert DACL-helper invocation & fail-closed behavior with a mocked addon (`windows-job.test.mjs`). Add live installed-endpoint permission checks per host, including actual Windows access rejection; also cover the Windows sccache port & hook-based denial for four agent CLIs.
- **Uninstall.** Define removal for the qualified service model, shim/`PATH` restoration & retained generations/`CARGO_HOME`. Any later class-1 migration also needs safe daemon/watchdog/service-user removal with explicit data-ownership disposition; extraction does not authorize those effects.
- **Multi-toolchain.** (#67, #59) One pinned toolchain per broker; `rustup run` is denied; nothing says what a worktree pinning another channel does. Section 10's candidate-toolchain lane needs a gate.
- **Supervision.** (#70) Proposed targets: consumer health refresh every 30 s with a 5 s probe deadline; show unreachable within 35 s, or stale heartbeat within 150 s when socket observation is unavailable (120 s age plus refresh). An eligible restart attempt must reach LISTENING or typed degraded state within 60 s; eligibility includes a persisted 300 s cooldown. Measure kill, wedge, wrong-runtime, restart-failure & volume-loss cases on each native host. Failure to recover stays visibly failed; unavailable/replaced volumes remain degraded & cannot be fixed by restart alone. These are qualification targets, not claims current source meets them.
- **RR1 & RR2 evidence.** Section 9 defines per-host fixture gates; retain case identifiers, expected results, observed results & native host/runtime identity. Passing one host cannot qualify the other.

## References

Public documentation/source inspected on 8 October 2026. References support upstream facts; the architecture and policies above are proposed design decisions.

[R1] Cargo build cache: `https://doc.rust-lang.org/cargo/reference/build-cache.html`

[R2] Cargo configuration, including build directories, jobs, and global-cache scope: `https://doc.rust-lang.org/cargo/reference/config.html`

[R3] sccache README and storage/integration overview: `https://github.com/mozilla/sccache`

[R4] sccache Rust limitations: `https://github.com/mozilla/sccache/blob/main/docs/Rust.md`

[R5] Cargo build scripts and jobserver coordination: `https://doc.rust-lang.org/cargo/reference/build-scripts.html`

[R6] Cargo tree and feature inspection: `https://doc.rust-lang.org/cargo/commands/cargo-tree.html`

[R7] Cargo profiles and debug information: `https://doc.rust-lang.org/cargo/reference/profiles.html`

[R8] rust-analyzer configuration: `https://rust-analyzer.github.io/book/configuration.html`

[R9] Cargo check: `https://doc.rust-lang.org/cargo/commands/cargo-check.html`

[R10] cargo-sweep maintenance warning and selective-cleanup prior art: `https://github.com/holmgr/cargo-sweep`

[R11] Cargo build-script environment (`NUM_JOBS`, `CARGO_MAKEFLAGS`), checked 8 October 2026: `https://doc.rust-lang.org/cargo/reference/environment-variables.html#environment-variables-cargo-sets-for-build-scripts`

### 14.x Remote worker: elastic replica slots (resource-gated, not count-gated)

Superseded by the contract: one target and one build per host, with no clone or replica copy of a repository (BROKER-CONTRACT.md §3; gate contract §1). Current behaviour:

The remote worker no longer limits builds by a fixed slot count. A submit takes any idle replica slot of its repository, else creates the next slot number. Creation is bounded by two things only: `max_slots_per_repository` (default 64; `RIGHTKIT_REMOTE_MAX_SLOTS` on the worker host) and a free-space floor on the `remote-workspaces` volume (`max(20 GiB, 10% of the volume)`; `RIGHTKIT_REMOTE_FREE_FLOOR_BYTES`). Memory admission stays with the host broker (80% of RAM with the live available-memory guard).

When neither an idle slot nor a new slot is available the submit is queued, not refused. The acknowledgement is `state: "QUEUED"` plus `queuedFor: "replica-slot"`, `position` (1-based, per repository) and `reason` (`disk-floor` or `slot-ceiling`). Waiters are FIFO in `state/remote-slots/<repo>.queue.json` (under its own lock) with request records in `WAITING_SLOT`, reported as `QUEUED`. Promotion has no daemon: any worker call for that repository (the waiter's own `status`, a sibling job's `status` that frees a slot, a new `submit`) promotes the head waiters inline, at most three per call. `cancel` on a waiter removes it from the queue.

Under disk pressure (free < 2 x floor) each `submit` and `status` first deletes the replica directory and manifest of slots idle longer than `RIGHTKIT_REMOTE_SLOT_IDLE_TTL_MS` (default 24 h), oldest first, only when no live lock holds the slot and its last owner is provably finished (reaped receipt, or never reached the broker). The lease file stays, so slot numbering is stable and the slot is reinstalled on reuse. Not done here: the broker's per-workspace target/generation directories for a reclaimed slot are not collected; that needs broker-side GC. (#75)
