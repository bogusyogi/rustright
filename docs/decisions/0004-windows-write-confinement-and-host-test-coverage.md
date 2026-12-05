# ADR 0004: Windows write confinement without runtime elevation, and host-scoped test rows

Date: 3 November 2026 (revised after EGM review, same day)
Status: proposed (decision authority: Adrian)
Charter result: significant (trust boundary, durable gate contract, cross-boundary: broker, gate, two hosts); depth D2, objective `sufficient`, rigor standard.
Related: `BROKER-CONTRACT.md` interface item 19, commit `079da2d3`, rightkit#1450, ADR 0003.

Three decisions came out of the first compile of `079da2d3`. Decisions 1 and 2 are ADRs (hard to reverse, surprising without context, real trade-off). Decision 3 is a D0 log entry. EGM (four reviewers) found Decision 2 as first drafted unsound as the simplest design; this revision replaces its recommendation.

## Decision 1: a crate with no code on a host

**Question.** `rustright-test-broker` is `#![cfg(unix)]`, so on the Dell it compiles to nothing. Gate 0.6.36+ fails any `test:rust:<crate>` row that executes zero tests (D17, rightkit#1236). The Dell compile fails on this crate alone.

**Alternatives.** C1 Windows real-broker harness (named pipe, native job program, `TerminateProcess`): honest, large, blocks the compile. C2 gate auto-skips a row when the crate has no code on the host: also passes an accidentally empty crate, the failure D17 exists to catch. C3 an explicit per-crate host declaration in the gate. C4 extract a platform-neutral piece to test: changes production code for the gate.

**Recommendation.** C3 now, C1 as a tracked follow-up.

**C3 specification (for rknn; `@rightkit/release`).**
- Key: `ci/gate.config.json` `rust.<crate>.testHosts`, a list of host names from one vocabulary (`unix`, `windows`). Today the file holds only `cargoWorkspaces`, so the `rust` section is new. For this crate: `{"rust":{"rustright-test-broker":{"testHosts":["unix"],"reason":"Unix-only crate; Windows real-broker harness tracked as follow-up"}}}`.
- Semantics: a host named in `testHosts` must execute at least one test (zero still fails). A host not named is exempt: no row, recorded in the report as exempt with the reason. A crate without a declaration keeps D17 unchanged on every host.
- Acceptance cases: declared host with 0 tests fails; undeclared crate with 0 tests fails; exempt host passes with the exemption in the report; declared host with at least 1 test passes.
- Dependency: the Dell compile stays blocked on this crate until the gate ships it; there is no interim in this repo (rknn said not to add `gate.config` entries the gate does not read).

**Residual risk.** No test runs a real broker serving jobs on Windows (`crates/rustright-broker/tests/e2e_binary.rs` runs the shipped binary on Windows but serves no jobs). Adrian's order is end-to-end against the real broker; the Windows half is unmet until C1.
**Exit.** Delete the declaration when C1 ships. **Review triggers.** A second crate asks for one; C1 is scheduled.

## Decision 2: Windows write confinement fails on the Dell

**Question.** The mechanism sets an inheritable Low mandatory label (`S:(ML;OICI;NW;;;LW)`) on each write root and lowers the child's token to Low. Setting a label needs `WRITE_OWNER`. The broker's roots grant this user only Modify, so labelling at spawn fails; the Windows unit test (`write_confine.rs`) fails for the same reason.

**Evidence (Dell, 2026-11-03).**
- On a fresh folder owned by this user, `icacls /setintegritylevel` is denied until `icacls <dir> /grant <user>:(WO)`; afterwards it succeeds. The owner needs no elevation for the grant.
- Owners under `D:\.rightkit-managed\rightkit-build-control`: `tmp`, `ws` and the target dirs are `BOGUS-DELL\adrds`; `global`, `global\cargo-home`, `global\compiler-cache`, `global\tools`, `logs`, `receipts`, `state`, `trash` are `BUILTIN\Administrators`.
- Children are mostly user-owned: of the first 4,000 entries of each, `cargo-home` had 3,996 owned by `adrds` and 4 by Administrators, `compiler-cache` 3,968 and 32. `cargo-home` holds 166,554 files. Propagating a label over existing children needs `WRITE_OWNER` on every child, so a root-only re-own is not sufficient and a per-spawn self-grant over a populated tree is slow and half-failing.
- The agent launcher already runs agents at Low integrity (`crates/rustright-agent-launch/src/win.rs:37-57`) and the broker's pipe carries a Low label (`pipe_security.rs:15`), so nested `rustc` requests can still connect.

**Alternatives.**
- C1 (first draft). Self-grant `WRITE_OWNER` at spawn on user-owned roots, one-time re-own of the Administrators roots. Rejected after review: no spec for the grant (inheritable? revoked?), not shown to cover existing children, a runtime path that can leave a half-labelled tree, and the grant is not confined to the control root (`WRITE_KEYS` includes `npm_config_cache`, `HF_HOME`, `NUGET_PACKAGES`).
- C2. Mac-only confinement. Leaves the original probe finding open on the Dell.
- C3. Move the Administrators roots to broker-owned directories: renamed children keep their DACLs and gain no label, so the child problem is unchanged; only worth it if the children were broker-created.
- C4. Restricted token with a per-job SID: needs the same `WRITE_DAC`; no gain.
- **C5 (selected).** Label once at install, verify at spawn.

**Recommendation.** C5.
- **Install-time label.** An elevated install step (rknn over ssh, or `rustright-install`) sets the inheritable Low label recursively on the persistent write roots only: `tmp`, `ws`, `global\cargo-home`, `global\compiler-cache`, the zig cache dirs and any other root `WRITE_KEYS` names under the control root. An elevated Administrator holds `WRITE_OWNER` through the Administrators ACE, so no re-own and no self-grant are needed. The step reads back each root's label.
- **Never label** the control root as a whole: `state`, `receipts`, `logs`, `trash` stay Medium so a confined job cannot tamper with evidence.
- **Spawn-time verify.** `label_low_integrity` already skips a root that carries the label; at spawn the broker only verifies, and refuses the spawn when a root lacks it. No grant code in `write_confine.rs`. New children inherit the label.
- **Invariant (already true, now stated).** A confined spec never runs unconfined: an unlabelled root or a token that does not read back Low refuses the spawn (`contained.rs`, `write_confine.rs`). The refusal keeps the existing `RK_SPAWN_FAILED` code with a message naming the root and "run the install labelling step"; no new error code.
- **Sequence.** Label before the new broker is installed; installing needs Adrian's approval in any case. Until then the installed broker (658a78d) does not confine, so nothing regresses.

**Consequences.** `rustright-install` gains the labelling step with readback; `contained.rs` verifies instead of setting where the root is outside the job's own scratch; BROKER-CONTRACT item 19 gets the install precondition and the refusal text (drafted at implementation). The Windows unit test passes where the user holds `WRITE_OWNER` on the temp dir; it must be changed to label a directory it creates under a labelled test root, or run elevated.
**Tests to add.** Refusal naming an unlabelled root; verify skips a labelled root; install step is idempotent and its readback fails on a partial label; a confined `cargo build` of a fixture crate on a populated copy of `cargo-home`; first-label duration on the Dell (166,554-file `cargo-home`) recorded as the acceptance number.
**Residual risks.**
- A Low label on a shared root lets any other Low process of the same user write there.
- Low integrity breaks a build script that talks to a Medium service; sccache's transport on Windows is unverified and must be tested (named pipe would fail a Low client).
- Adapters are not confined yet (item 19).
- Labelling is a persistent change; rollback means removing the label and the install step, and the record accepts leaving labels in place on a code revert (harmless to an unconfined broker).
**Exit.** Remove the Windows branch in `contained.rs`; the receipt already records the mechanism (`seatbelt`, `low-integrity`, `none`). **Review triggers.** A job refused for an unlabelled root; a new write root introduced by a tool; the first Windows regression attributed to Low integrity. Open check: who relies on Administrators ownership of `cargo-home` and `compiler-cache` is moot under C5 (ownership is not changed).

### Decision 2, revision 2 (4 November 2026): C5 failed in use; write-restricted token proposed

**What happened.** C5 was installed and the Dell roots were labelled Low. The gate's test step then failed (`d2d9e82b`): a process started from a file that carries a Low label runs at Low, and every file a confined job writes into a labelled root inherits the label. So the test executables in `target`, and the binaries the end-to-end tests launch from it, ran at Low and got "Access is denied" creating a temp directory. The same executable copied to an unlabelled folder ran normally. A mandatory label confines the writer and also everything it builds, so the integrity-label design cannot work for a build broker. Windows confinement is off since `d2d9e82b`. The receipt records mechanism `none` with the reason, BROKER-CONTRACT item 19 says so, and the Dell `ws` label was reset to Medium.

**Alternatives now.**
- C5 kept, outputs relabelled Medium after each job: a confined job's binaries would run at Low inside the job (the test step runs inside the job), so it fails the same way.
- C2 Mac-only confinement, declared: honest, but it leaves the Dell write finding open.
- **C6 (proposed). Write-restricted token.** The job's primary token is `CreateRestrictedToken(..., WRITE_RESTRICTED, restricting SIDs = { S-1-5-33 WRITE_RESTRICTED_CODE })`. Read and execute checks use the normal token, so the job reads the toolchain, the sources and the user's profile as it does today. A write is granted only if both the user's SIDs and the restricting SID are granted by the target's DACL. The job can write only where an ACE names `S-1-5-33`. Integrity stays Medium, and no label is written, so outputs run normally anywhere.
- C4 (per-job SID) stays rejected: one ACE per job on populated trees is the slow, half-failing per-spawn path that revision 1 rejected. One fixed SID granted once has the same sharing property as the Low label: confined jobs can write each other's roots, which the per-job workspace layout already separates by directory.

**C6 specification.**
- **Install step (elevated, once; rknn over ssh or `rustright-install`).** Add the inheritable ACE `(A;OICI;FA;;;WR)` to the persistent write roots only: the same root list as C5 (`tmp`, `ws`, `global\cargo-home`, `global\compiler-cache`, the zig cache dirs, every other `WRITE_KEYS` root under the control root). Propagate it over existing children, then read back the ACE on each root and on a sample of children. `state`, `receipts`, `logs`, `trash` never get it. An elevated Administrator has `WRITE_DAC` through the Administrators ACE, so nothing is re-owned. Removing the ACE is the rollback, and leaving it in place is harmless to an unconfined broker.
- **Per-job scratch.** The broker creates the job's scratch and `TMP`/`TEMP` directories itself and adds the ACE at creation. It owns them, so this needs no elevation.
- **Broker pipe.** Nested `rustc` requests from inside the job open the pipe for write, so the pipe DACL (`pipe_security.rs`) gains `(A;;GRGW;;;WR)`. The Low mandatory label on the pipe stays for the Low agent launcher.
- **Spawn-time verify.** The broker refuses the spawn with `RK_SPAWN_FAILED` naming the root and "run the install ACL step" when a write root lacks the ACE. It reads back the child token's restricting SIDs and `WRITE_RESTRICTED` flag before resuming the child. A confined spec never runs unconfined (the existing invariant).
- **Receipt.** Mechanism `write-restricted-token`. The `low-integrity` value is retired.

**What must be measured on the Dell before acceptance (each needs a compile).**
1. A confined `cargo build` and `cargo test` of a fixture crate, and of the RustRight workspace itself through the gate: build scripts, proc macros, `link.exe`, test executables and `e2e_binary.rs` all pass.
2. Writes outside the roots are denied: the existing probe (`build.rs` writing to the user profile) gets `ERROR_ACCESS_DENIED`, as Seatbelt's EPERM is on the Mac.
3. sccache: the client inside the job reaches the server. The server runs outside the job, and its cache directory is a write root.
4. Things a write-restricted token is known to break, checked case by case: registry writes under `HKCU` (some tools cache settings there), the console, and named objects (mutexes, events) that a tool creates in the session namespace. A tool that fails here gets a named entry in item 19, not a silent exemption.
5. First-ACL duration over the populated 166,554-file `cargo-home`, recorded as the install number.

**Residual risks.** Any other write-restricted process of this user can write the roots (the same exposure as the Low label). An unforeseen tool failure under a write-restricted token is the main risk: item 4 is the check, and C2 is the fallback if it cannot be closed. Adapters are still not confined (item 19).
**Status.** Proposed; Adrian decides. Implementation is small (token creation in `contained.rs`, the ACE at scratch creation, the pipe SDDL, the install step), but every acceptance check needs a gate compile and a Dell install.

## Decision 3 (D0, decision-log entry): the `Slot` fake in `rustright-service` tests

`crates/rustright-service/tests/data_root.rs` defines `Slot` (lines 21-36), a recording `DataService`, used by three tests: lifecycle (`:72`), factory retry (`:120`), periodic check (`:150`). Adrian's order is no fakes anywhere. The only production implementor is `Hosted<D: Dispatch>` in `crates/rustright-broker/src/server/gate.rs:36`, which is `pub(crate)` and generic, and whose `data_root_restored` exposes no counter (it restarts the cache gateway and logs `CACHE_RESTARTED_AFTER_DATA_ROOT` or `CACHE_RESTART_DEFERRED`). A recording `Dispatch` elsewhere would be `Slot` moved.

Decision: delete `Slot` and the three tests that need it from the service crate. Keep the service crate's tests that need no service (probe report, errno policy, volume identity, stale-probe sweep, `:176-246`). Re-cover the lifecycle through the real broker: the observable is the real log line (`data_root_restored`, `CACHE_RESTARTED_AFTER_DATA_ROOT`), exercised by a test that starts the broker with `rustright-test-broker` (Unix) and removes then recreates its data root. The factory-failure and exactly-once assertions are dropped unless a real cause can produce them (an unwritable state directory); they are not re-created with a closure returning `Err`. Windows lifecycle coverage waits for Decision 1's C1. Independent of the Dell compile; not a blocker. This entry lives here until the repo has a decision log.
