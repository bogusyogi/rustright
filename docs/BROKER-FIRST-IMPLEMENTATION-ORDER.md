# Broker-first implementation order

**Status:** DRAFT 2026-10-28, from Adrian's choice "broker-first, then RK". It reorders the work only. [BROKER-CONTRACT.md](BROKER-CONTRACT.md) and the RightKit gate contract stay LOCKED and unchanged: every requirement, interface name, acceptance ID and the §12 step numbering still hold. Execution hold: Adrian validates each step outside before the next starts. Every runtime result is **NOT RUN** unless a row names evidence.

## Order

| Seq | Contract step | Work | Depends on | State |
|---|---|---|---|---|
| 1 | 1 (verifier part) | `snapshot_tree_of` / `verify_snapshot` in `check_admission.rs` by the gate's §1 method, with the index seeded from the expected tree; fixture tests. Not called by admission in Seq 1. | none | **PASS** on Mac and Dell at `9b031c9`; broker-to-RK snapshot comparison subsequently passed on both (see Step 1 record) |
| 2 | 4 (broker half), 9 (signing) | Accept `commit`, `snapshot`, `declaredInputs`, `ownership`; apply volume, disk and link checks; bind seeded tree at START and exit; hold per-snapshot lease through reap; sign evidence; preserve outputs and production execution path. Validate with native fixtures and test doubles for pending RK functionality. B9, B11, B12. | Seq 1; gate integration remains pending | **Accepted** at `026f354` (tree `a3da35915caaf6f4abcfe42bc1879aff390e7c52`): Mac 24 and Dell 13 snapshot fixtures, signing test on each, Mac Clippy; independent Oracle review passed after the durable-lease and survivor correction. Accepted on filtered runs; the full-suite flakes are [rustright#178](https://github.com/bogusyogi/rustright/issues/178) |
| 3 | 2 | D2 verdict reuse; `cargo -V` and `rustc -vV` from the pinned digest; queued-event fields. B19, B17. | Seq 2 validated | **Accepted (code and native-fixture scope)** at `63aba15` (tree `ced300835e82bcf19868bccf8870355a12595a13`; see Step 3 record). Overall gate BLOCKED by [#175](https://github.com/bogusyogi/rustright/issues/175) and [#178](https://github.com/bogusyogi/rustright/issues/178); real-gate reuse waits on [rightkit#1257](https://github.com/bogusyogi/rightkit/issues/1257); installed measurements and signed reuse evidence (Seq 9) pending |
| 4 | 1 (remaining), 4 (integration) | Complete gate integration and remaining foundation, including interim freeze work. | Gate: snapshot creation and sync, ownership handle, `check --commit --full-a --snapshot`; freeze work outside Seq 2 | **Broker remaining-foundation code and native-fixture scope accepted** at `4fd0f4a` (see Step 4 record); live RK integration and installed Mac B20 pending |
| 5 | 5 | Verdict reuse keyed on the commit tree. | Seq 3, 4 | Not started |
| 6 | 6 | Freshness census in the receipt; D3 warm sizing. B8. | Seq 4 | Not started |
| 7 | 7 (broker half) | Admit the batched Clippy invocation as one job; per-package attribution. B4 to B6. | Gate: batching | Not started |
| 8 | 8 | Retire `checked-trees`, in-place mode, the freeze and ADR 0003. | Seq 4 live on both hosts | Not started |
| 9 | 9 | Gate receipt consumers validate signed evidence, including freshness. | Seq 2, 6 | Not started |
| 10 | 11 | Install on Mac and Dell; B13, B14. | Seq 1 to 9 validated | Not started |
| 11 | 12 | Root migration (#91), on Adrian's go. | Seq 10 | Not started |

Gate (RK) integration follows broker fixture work. Snapshot execution remains off the production path until the gate halves land and integration is authorized.

## Why this order holds

- Seq 2 establishes the broker boundary first using fixtures; RK owns snapshot creation, ownership and snapshot-aware Class A integration.
- Seq 3 follows independent validation of Seq 2. The production path stays unchanged during Seq 2.
- Step 8 stays after step 4 so Adrian's validation of step 4 keeps its fallback (contract §12).

## Step 4 record (broker remaining foundation)

**Accepted scope (2026-10-29):** broker remaining-foundation code and native fixtures at `4fd0f4a5eb3d71b8ad223de797948c370b4ac869`, tree `65b94c0276180bff5d6d0caa32dbf33ab75424cf`. Independent Oracle source review passed after correcting journal finalization and Windows torn-tail recovery. The coordinating chat verified the native receipts and accepted this scope; the validation ledger is `/Volumes/D/scratch/gate-contract-validation/VALIDATIONS.md`.

The broker checks the submitted snapshot's managed path and volume before lease creation and applies the disk floor to its filesystem. Interim freeze changes refuse a Mac file already immutable at plan time, retain restored journals for the existing seven-day window, record flag batches and Mac chflags audit evidence, and recheck restoration before writing the final journal marker. A failed or torn leak-record write remains recoverable; the locked journal handle permits truncating a torn tail on Windows. The existing production execution path, output and cache locations remain in place.

| Evidence | Mac | Dell |
|---|---|---|
| Final command | Pinned `cbf926e7…/rightkit-gate.mjs --base 75a5c61` | Same, with `C:\Users\adrds\AppData\Local\nvm\v26.12.1` on PATH |
| Policy fixtures at final tree | **189 passed**, receipt `2a3eb0ef-1093-4821-be1c-5465b57db8b9` | **169 passed**, receipt `b6e6e193-db37-448d-aef4-656491515046` |
| Fixture scope | Real immutable-at-plan refusal; simulated post-restoration leak and zero-byte/torn leak-record recovery | Simulated post-restoration leak and zero-byte/torn leak-record recovery, including native Windows truncation |
| Raw job log | `/Volumes/D/.rightkit-managed/rightkit-build-control/logs/jobs/2a3eb0ef-1093-4821-be1c-5465b57db8b9.log` | `D:\.rightkit-managed\rightkit-build-control\logs\jobs\b6e6e193-db37-448d-aef4-656491515046.log` |
| Gate log | `/Volumes/D/scratch/rustright-step4-mac-final.log` | `D:\scratch\rustright-step4-dell-final.log` |

Both receipts bind the final tree and host-pinned calling gate. Class A, rustfmt, policy feature and dependent-crate checks passed on both. Full gate remains **BLOCKED** by policy Clippy [#183](https://github.com/bogusyogi/rustright/issues/183) and policy documentation [#184](https://github.com/bogusyogi/rustright/issues/184); earlier broker documentation failure [#175](https://github.com/bogusyogi/rustright/issues/175) remains separate.

The broker suite was run at earlier source `75a5c61ab86f4cbcf35feb4f32fc3e43d6a42d75`, tree `ec1e779b77eb1535bf19929b1a33632e92c12c1c`: Mac receipt `797a87ef-4a37-48b5-b16a-96e752253ccb` had 561 passed, one detached-survivor failure tracked in [#178](https://github.com/bogusyogi/rustright/issues/178), six ignored; Dell receipt `6e89eadb-38a0-42e9-8aff-9fe5f783adf2` had 197 passed, none failed, one ignored. Broker source is unchanged between those runs and the final candidate; the broker suite was **not rerun** at the final tree, though dependent broker compilation passed on both hosts.

This acceptance does **not** complete Seq 4 live integration. RK snapshot creation and sync, ownership handle and snapshot-aware Class A remain pending; installed Mac B20 is **NOT RUN**. Nothing was installed or activated; Seq 5 and later remain outside this acceptance.

## Step 1 record (verifier and fixtures)

Evidence state per contract §13. Source `9b031c9` (tree `4d447c72eb9f3fbe32934c526f2ff90a37229c75`, pushed to `main`; the Dell checkout is the same commit and tree). Nothing installed; no snapshot execution activated. Step 2 was subsequently authorized for fixture implementation.

| Item | Mac | Dell |
|---|---|---|
| Command | `rightkit-gate --base 6c5974d` with the pinned gate `cbf926e7…/rightkit-gate.mjs` | same, node `nvm\v26.12.1` first on PATH for the run (the `C:\nvm4w\nodejs` link is dead) |
| `test:rust:rustright-broker` | **PASS**, receipt `85b06f49-82b7-4b83-a630-3d169c27c798` (513 passed, 0 failed, 6 ignored) | **PASS**, receipt `34ad172c-4843-4ee9-9c2e-371a45f61df7` (156 passed, 0 failed, 1 ignored) |
| Verifier fixtures (4, `check_admission::tests::snapshot_verifier::*`) | **PASS** (all `ok` in the receipt; mode and link cases are unix-only and ran here) | **PASS** (all `ok`; the mode and link cases are not compiled on Windows) |
| clippy, check-features, rustfmt, Class A scans | pass | pass |
| Receipt `check.treeId` | `4d447c72…` | `4d447c72…` |
| Gate overall | **BLOCKED** by `doc:rustright-broker` | **BLOCKED** by `doc:rustright-broker` |

Fixtures: tree equals `HEAD^{tree}` and the checkout's index, status and git directory are untouched; a file added, removed, changed, mode-changed or linked in the snapshot changes the tree; a committed file an ignore rule also matches stays part of the identity and its deletion or change is refused, while an untracked ignored output is allowed; an unresolvable commit and an empty or missing snapshot are errors. Logs: `/Volumes/D/scratch/rustright-step1/mac-gate2.log`, `D:\scratch\rustright-step1-dell-gate2.log`. Earlier runs at `607b3fc` are void for this record (clippy `to_owned` in a test; the fixtures were `cfg(unix)` and never compiled on the Dell).

**Tracked apart from Step 1:** `doc:rustright-broker` fails at `ports.rs:356` (link to private `DISCOVERY_CONCURRENCY`) and `lib.rs:1` (unresolved `Dispatch`), in files outside the Step 1 diff: [rustright#175](https://github.com/bogusyogi/rustright/issues/175). Not fixed.

**Contract §12 Step 1 is not complete:** the remaining broker foundation was subsequently accepted in the Step 4 record above. Installed Mac B20 and an installed-build comparison remain **NOT RUN**; nothing was installed.

### Broker verifier against an RK-created snapshot (2026-10-29)

The required Mac broker-verifier comparison and an additional Dell comparison passed using the independently reviewed opt-in test helper at RustRight `f9c6f10bf4295077fe52a4f3b2af371447eeea7d`, tree `33e3eed123be0ef758402c090a5792c232652fa4`. The selected RK commit was `a64eb511f7afa6d03a408bc7c2856cda39ae1f34`; the broker verifier, `git rev-parse <sha>^{tree}` and RK gate each printed `1365517360dcbfb420b327dd4bdf5849ab53e3b9`. The helper calls the actual `verify_snapshot`; this is a native fixture run, not an installed-build result. It does not claim that a later RK lock-only revision was compared.

Both runs used pinned `cbf926e7…/rightkit-gate.mjs --base e60b857`. The opt-in requests were removed after each run; their exact contents are preserved beside the gate logs.

The gate's cache bypass is owner-terminal-only, see rightkit#1265.

| Evidence | Mac | Dell |
|---|---|---|
| RK snapshot | `/Volumes/D/.rightkit-managed/snapshots/770a65dcafd91981` | `D:\.rightkit-managed\snapshots\226c20f30c489153` |
| Broker receipt | `14c29e9d-058f-4f64-8ed1-52315c82a589` | `9958ba30-14c1-4f84-b69e-b8afcde659b4` |
| Comparison | **PASS**, actual comparison marker and test `ok`; broad suite 562 passed, one tracked [#178](https://github.com/bogusyogi/rustright/issues/178) failure, six ignored | **PASS**, actual comparison marker and test `ok`; broad suite 198 passed, none failed, one ignored |
| Raw job log | `/Volumes/D/.rightkit-managed/rightkit-build-control/logs/jobs/14c29e9d-058f-4f64-8ed1-52315c82a589.log` | `D:\.rightkit-managed\rightkit-build-control\logs\jobs\9958ba30-14c1-4f84-b69e-b8afcde659b4.log` |
| Gate log | `/Volumes/D/scratch/rustright-snapshot-compare/mac-gate.log` | `D:\scratch\rustright-snapshot-compare\dell-gate.log` |
| Request SHA-256 | `1f7bd77ca007e6da13b2263933a77a414241a1be2124a896db33f0dff40846c1` | `1b1ee9caa85ef1d51fc3e58a34e8cad4af538ace1200bc5add05bf3ba4f63d4e` |

The Mac receipt is **FAILED** because of the separate broad-suite failure; Dell's broker receipt succeeded. Both overall gates remain **BLOCKED** by broker documentation [#175](https://github.com/bogusyogi/rustright/issues/175). These comparisons do not complete live RK integration, installation or B20.

## RK handoff: seed the temporary index (rightkit#1255)

The gate contract's §1 method (temporary index, `add -A`, `write-tree`) must start the index from the commit's tree (`git read-tree <sha>^{tree}`), not empty. From an empty index, `add -A` skips a committed file that a `.gitignore` rule also matches, so the id is wrong with the file present and blind to its deletion (reproduced by hand: `6960e73` against commit tree `8ad08e9`). The broker verifier is seeded and PASSES; the RK snapshot comparison above covers the selected candidate, while snapshot-aware `check` integration (E6, E17) remains pending. Filed as [rightkit#1255](https://github.com/bogusyogi/rightkit/issues/1255). Both contracts are LOCKED: whether §1's wording changes is Adrian's.

## Step 3 record (D2 verdict reuse; broker-first Seq 3)

Source `63aba15` (tree `ced300835e82bcf19868bccf8870355a12595a13`), on top of accepted `026f354`. Nothing installed or activated; the snapshot path, freeze policy, outputs and cache are untouched. Evidence state per contract section 13: fixture results below; installed behaviour NOT RUN. The first candidate `7cd0353` was BLOCKED by independent review; the corrections are recorded below.

**Independent acceptance (2026-10-29).** Code `63aba15` / tree `ced300835e82bcf19868bccf8870355a12595a13`: root verified the raw final receipts `614c44cc-6f04-44d8-b8d6-13256669b44d` (Mac, 560 passed, 2 Step 2 failures) and `db6bd4f1-0121-4c6e-93e2-29c8b88028fe` (Dell, 197 passed, 0 failed) against that tree, and that the final Class A, rustfmt, clippy and check-features scans pass on both; the independent Oracle review of the final corrections passed (registry/src bound; native Windows ChangeTime and file identity; a file whose stamp cannot be proved is neither reused nor memoised; the warm-up cooldown leaves no stale fallback), and the earlier wrong-run, registry-bytes and link blockers are closed. **Scope of the acceptance: code and native-fixture behaviour only.** The overall gate remains BLOCKED ([#175](https://github.com/bogusyogi/rustright/issues/175) documentation failure; [#178](https://github.com/bogusyogi/rustright/issues/178) Step 2 snapshot flakes); real-gate reuse waits on [rightkit#1257](https://github.com/bogusyogi/rightkit/issues/1257); installed measurements are NOT RUN; reuse evidence is unsigned until Seq 9. Step 4, install and activation are not authorized.

**Scope.** `verdict_reuse.rs` (shared verdict store, key, per-request START consumption, live-scan refresh boundary, host digests), `version_probe.rs` (broker-local `cargo -V` and `rustc -vV`), `check_admission.rs` (admission through the store; stale cache comment corrected), `service.rs` (version answers before admission; `requester`, `parentGateRun`, `brokerVersion` on QUEUED events; host double injectable for tests), tests.

**Behaviour.** The key binds the commit tree, gate entry and captured checker, the gate's Class A environment digest, declared inputs, registered toolchain identity, the registry state, the `~/.cargo/advisory-db` revision and local changes, and the `cargo-deny`, `cargo-audit` and `actionlint` digests. Green and labelled deterministic-red verdicts are reused; timeouts, cancellations, transient errors and incomplete runs store nothing. Every hit re-runs the live remote scans first and records `reusedFrom` (correlated to the reusing request) and `refreshed`; a failed refreshed scan turns the reused verdict red while the deterministic scans stay un-run. The environment and whole key are rechecked at START; each request's pin and receipt stay its own.

**Corrections after review of `7cd0353`.**
1. *Registry state.* The digest binds the bytes cargo reads: every file under `registry/index` (sparse `.cache` entries included), `registry/cache` (crate bytes) and `registry/src` (the extracted sources cargo-deny reads for dependency manifests and licence files), git indexes by `for-each-ref` and `rev-parse HEAD` (not `.git/HEAD` text), and links by the bytes behind them (symlinks, junctions and other Windows reparse points are followed, with a depth cap; a dangling link or loop is unprovable). Unreadable or unprovable state gives no digest and therefore no reuse; it is never hashed as empty. Files are memoised by length, modification time, file index and change time (Unix `ctime`; the NTFS `ChangeTime` read from the open handle on Windows), so a same-length rewrite with the modification time restored is seen; where a file system gives no change time the file is rehashed in full each time and is never proven by the background warm-up, so reuse stays off. Unchanged state costs a stat walk (an open per file on Windows). The production host proves the digest on a background thread and gives none until every file has one, so no admission waits on hashing the crate cache and reuse starts only once the memo is warm.
2. *Storage binding.* A fresh result is stored only under the key built from the environment its own run named; the host parts are read before the run and compared after it, so a part that moved mid-run stores nothing; a run that names no environment, or an invalid one, is never stored, whether or not a lookup key existed. A deterministic-red label must name at least one scan before `env=`.
3. *Native fixtures.* The admission fixtures now run on every platform: a real git checkout, the broker's own tree id, store and START probe, and a stand-in gate (a shell script, or `rightkit-gate.cmd` on Windows). Windows also runs service-level version-probe (no job, no receipt, no queue event) and QUEUED-field fixtures. Mac additionally runs a service-level D2 fixture (reuse, live refresh, new advisory, START key change).

**Not claimed.** The reuse fields in `receipt.check` are not part of the signed `provenance_payload`; reuse evidence is not authenticated, and binding it to the signature is pending with the gate's consumer integration (Seq 9). Service-level reuse on Windows is not run; Windows covers reuse through the admission path, not the service entry.

**Integration dependency (not silently weakened).** The current gate has neither the live-scans command nor a deterministic-red label ([rightkit#1257](https://github.com/bogusyogi/rightkit/issues/1257)). A gate that does not answer `live-scans` in the documented form is never reused: the broker runs full Class A as before and stops probing that gate. Against the real gate, production behaviour is unchanged until RK ships both. Reuse is proven only against stand-in gates.

**Native results (managed route `rightkit-gate --base 026f354`, pinned gate `cbf926e7...`, both hosts on the identical commit).**

| Item | Mac | Dell |
|---|---|---|
| clippy, check-features, rustfmt, Class A scans | pass | pass |
| `doc:rustright-broker` | fail, [#175](https://github.com/bogusyogi/rustright/issues/175), unchanged | fail, same |
| `test:rust:rustright-broker` at `63aba15` | receipt `614c44cc-6f04-44d8-b8d6-13256669b44d`: 560 passed, 2 failed (`recovered_lease_detects_a_real_marked_detached_survivor`, `submitted_snapshot_is_bound_leased_and_signed`: Step 2, [#178](https://github.com/bogusyogi/rustright/issues/178)); every Step 3 test passed | receipt `db6bd4f1-0121-4c6e-93e2-29c8b88028fe`: **197 passed, 0 failed** |
| Control, Step 3 reverted (Step 2 tree `a3da3591...`) | `d691e6f7-31fa-4cb8-ad90-4f464e7152db`: 518 passed, 1 failed (the same survivor test) | |

The overall gate stays BLOCKED on both hosts (#175, and the Step 2 flakes on the Mac). The control shows the Mac survivor-test failure predates Step 3.

**Bounded before/after (fixtures; Mac M6, one binary, same toolchain, warm target; D2 off is the same code without the host environment).** The stand-in gate has fixed latencies (Class A 300 ms, each probe 50 ms): counts are exact; times are fixture times and say nothing about the installed gate.

| Case | Before (D2 off) | After (D2 on) |
|---|---|---|
| One tree admitted 6 times: Class A runs / env-digest / live-scan calls | 6 / 0 / 0 | 1 / 5 / 5 |
| Admission ms per request | 1212, 1017, 886, 992, 1003, 734 (median 995) | 1316, 564, 887, 684, 679, 634 (median 681) |
| 24 `cargo --version` probes: total ms / receipts / job processes | 2451 / 24 / 24 | 92 / 0 / 0 (slowest 90 ms, includes the one run of the tool) |

Not measured: installed-build admission, probe and receipt counts per 24 h, the `CHECK_ADMISSION cached:true` share (contract step 2's installed bound), the cost of the registry digest on a real `CARGO_HOME`, and Dell timings (the timing fixtures are Unix-only). The Mac receipts of the last 24 h before Step 3 show 500 of 559 checked requests uncached (median 31.0 s, p90 76.6 s, max 357.6 s; one tree checked 82 times): the baseline D2 is meant to cut once the gate helpers exist.
