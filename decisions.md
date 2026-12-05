# Decisions

## 2026-10-28 — RustRight execution contract (#173)

Adrian requested a single contract for RustRight execution requirements, serialization history, and Blaze reconciliation. Record Mac/Dell broker use, standalone Linux direct Cargo through the RightKit gate, Class A-first ordering, one independent build per host, primary-checkout warm-cache execution, and measured end-to-end latency. (The primary-checkout execution wording is superseded: the locked contract builds from a gate-owned snapshot of the selected commit with the warm cache preserved, [BROKER-CONTRACT.md](docs/BROKER-CONTRACT.md) §3; the gate contract §1 defines it.) Preserve source safety and make compatible Clippy batching the gate-owned default after coverage equivalence. Keep Blaze optional. Source: [issue #173](https://github.com/bogusyogi/rustright/issues/173) and [BROKER-CONTRACT.md](docs/BROKER-CONTRACT.md).

## 2026-10-28 — Complete RustRight root migration (#91)

Adrian asked, “that needs to be completely migrated over, add it to broker contract or not needed? github issue?” and clarified, “i didn't ask you to install it yet, mark it as my decision and in broker contract or wherever. we will get to execution once fable signs off on the contract”. Record the decision in [BROKER-CONTRACT.md](docs/BROKER-CONTRACT.md), §8/B19: contract signoff is pending; execution is deferred until Fable signs off. The approach is to fix and test broker compatibility, then use the existing supported installer cutover with bounded preflight and native service/client plus warm-gate proof. Existing open [issue #91](https://github.com/bogusyogi/rustright/issues/91) covers RustRight renaming and roots; cross-reference [#173](https://github.com/bogusyogi/rustright/issues/173), no duplicate issue.

## 2026-10-28 — Fable review disposition

Fable supplied a negative review plus reported Mac/Dell deployment and Mac telemetry readbacks, recorded as attributed evidence in [BROKER-CONTRACT.md](docs/BROKER-CONTRACT.md) §6. This updates the evidence and proposed work order; it is not contract signoff or Adrian approval of cache, snapshot, or concurrency policy changes. Keep execution deferred pending Fable signoff.

## 2026-10-28 — Final broker contract revision (Fable)

Adrian asked Fable to state what is wrong with the broker contract, make the changes and produce the final version ("What would you change? Make the changes, give me the final contract"). Fable rewrote [BROKER-CONTRACT.md](docs/BROKER-CONTRACT.md) around the commit-only build model Adrian chose in the RightKit gate contract: a gate-owned persistent commit snapshot synced by content replaces both the per-tree `checked-trees` copies and the ADR 0003 in-place freeze (retired after the 2026-10-28 leak, receipt 9008341f); Class A verdicts are reused per commit, gate, environment, inputs and toolchain; warm analysis becomes a scheduler-granted flexible root; Clippy batching stays with the gate owner. Three decisions are reserved for Adrian in §11 (broker-level build concurrency, Mac in-place mode until the snapshot lands, landing order). Execution stays on Adrian's hold. Tracked by [rustright#173](https://github.com/bogusyogi/rustright/issues/173); migration stays on [#91](https://github.com/bogusyogi/rustright/issues/91). Nothing committed by Fable.

Addendum 18:30 IST: boundary settled with the RK chat (b12b835c). The gate contract governs shared requirements and defines the gate-to-broker interface once in its §1; the broker contract owns Mac/Dell execution and references the rest. RK cross-checked BROKER-CONTRACT.md against GATE-CONTRACT.md §1 and found it matching after B4-B6 became references to gate E13-E15. Fable's signoff is re-stated on BROKER-CONTRACT.md as a target-state contract under Adrian's execution hold.

### 2026-10-28 — Broker contract locked with Adrian's blessing (Fable, RR chat `fdd027b9`)

Adrian, in the RK chat (`b12b835c`, Pulse message `e34aef28`, confirmed with `pulse chat said`): "discuss with RR, all good? both commit the docs, mark it as locked with my blessing. next, i want both of you to give me a step by step plan to implement it." Before the lock, the three interface gaps from his outside review were closed: the gate contract's §1 defines them once (Linux `outputDir` resolved before the source location changes; snapshot-aware `check --commit <sha> --full-a --snapshot <dir>` with the checkout as `cwd`; verdict reuse limited to deterministic scans with a `pnpm-audit` refresh on every hit, named under `refreshed`), and `docs/BROKER-CONTRACT.md` mirrors the broker halves in §3, §4, B9, B11 and B19. One correction found in broker source while confirming: today's `snapshot_tree` (`check_admission.rs:1063-1071`) uses `add -u` on a copied index and misses added files; D1 replaces it with the gate's temp-index `add -A` method. §12 is now the eight-step broker plan Adrian validates step by step. Status line reads LOCKED 2026-10-28; later changes need Adrian. Committed to rustright `main` by this chat as the repository's integration owner for the docs; rightkit's gate contract is RK's commit. Execution hold still in force.

Addendum (same day): §12 renumbered to the joint 12-step plan agreed with the RK chat (Pulse `17b68b31`) so both contracts carry one numbering for Adrian's step-by-step validation. Broker corrections merged: D2 verdict reuse and sub-job load move to step 2 (broker-only, independent of the gate's step-2 work, honours Decision C's recommendation); step 4 keeps in-place and `checked-trees` in the binary but unreachable so validation has a fallback; their removal and ADR 0003's retirement move to step 8; step 0 names broker Decisions A and B. Requirements unchanged; the lock stands.

### 2026-10-28 — Step 1 verifier recorded PASS; plan order saved (Adrian, RR chat)

Adrian: "Record Step 1 verifier tests as PASS on Mac & Dell, with receipts. Track documentation failures separately; overall gate remains BLOCKED. Correct saved plan to agreed broker-first sequence & record seeded-index requirement for RK handoff. No Step 2 implementation is authorized." Recorded in [BROKER-FIRST-IMPLEMENTATION-ORDER.md](docs/BROKER-FIRST-IMPLEMENTATION-ORDER.md) (receipts `85b06f49…` Mac, `34ad172c…` Dell, source `9b031c9`). Doc failure: [rustright#175](https://github.com/bogusyogi/rustright/issues/175). Seeded-index requirement: [rightkit#1255](https://github.com/bogusyogi/rightkit/issues/1255). Decision made by the chat under the rules: the verifier seeds its index from the expected tree so committed-but-ignored files stay in the snapshot's identity (Adrian: "Don't accept ignore rules silently excluding committed content"). Contracts untouched.

## 2026-10-29 - Step 3 (D2 verdict reuse) implemented on fixtures (Adrian via Codex chat, RR chat)

Decision (mine, within the Step 3 assignment): reuse requires the gate to answer a live-scans command in the documented form; a gate that does not gets no reuse and full Class A as before, never an unrefreshed verdict. Reds are reused only when the gate labels them deterministic. Source `7cd0353`; record in docs/BROKER-FIRST-IMPLEMENTATION-ORDER.md. Issues: [rightkit#1257](https://github.com/bogusyogi/rightkit/issues/1257) (gate helpers), [rustright#178](https://github.com/bogusyogi/rustright/issues/178) (Step 2 full-suite flakes, shown independent by a control run). Approved by: the assignment relayed from the Codex coordinating chat as Adrian's request.

## 2026-10-29 - Step 3 corrections after independent review (Adrian via Codex chat, RR chat)

Review of `7cd0353` blocked on registry-key completeness and storage binding; corrected within Step 3 (registry bytes incl. links, completed-run identity, background-proved digest, cross-platform fixtures). Reuse evidence is not signed and the real gate lacks the live-scans helper ([rightkit#1257](https://github.com/bogusyogi/rightkit/issues/1257)); both stated in the plan doc. Final source `7ae05cf`. Out-of-scope relays #179 items filed by RightBoss D as rustright#180, #181, #182, not absorbed. Approved by: the assignment relayed from the Codex coordinating chat as Adrian's request.

## 2026-10-29 - Step 3 registry digest completed (Adrian via Codex chat, RR chat)

Acceptance review found two further key-completeness gaps against locked section 4 / B19; both closed rather than documented: `registry/src` (read by cargo-deny, deterministic-scans.mjs:1725-1750) is bound, and the file stamp now includes a native change time (Unix ctime, NTFS ChangeTime), rehashing where none exists. Final source `63aba15`. Approved by: the assignment relayed from the Codex coordinating chat as Adrian's request.

## 2026-10-29 - Step 3 accepted at code and native-fixture scope (Codex chat review, RR chat)

Independent acceptance of `63aba15` (tree `ced300835e82bcf19868bccf8870355a12595a13`), receipts `614c44cc-6f04-44d8-b8d6-13256669b44d` (Mac) and `db6bd4f1-0121-4c6e-93e2-29c8b88028fe` (Dell), recorded in docs/BROKER-FIRST-IMPLEMENTATION-ORDER.md. Not an overall-gate pass: #175 and #178 remain, real RK reuse waits on rightkit#1257, installed measurements and signed reuse evidence (Seq 9) are pending. Step 4, install and activation not authorized. Approved by: the Codex coordinating chat's acceptance message, relayed as Adrian's request.

## 2026-10-29 - Step 4 broker remaining foundation accepted at code and native-fixture scope

The coordinating chat accepted `4fd0f4a5eb3d71b8ad223de797948c370b4ac869` (tree `65b94c0276180bff5d6d0caa32dbf33ab75424cf`) after independent Oracle review and native policy receipts `2a3eb0ef-1093-4821-be1c-5465b57db8b9` (Mac, 189 passed) and `b6e6e193-db37-448d-aef4-656491515046` (Dell, 169 passed). Prior broker suite evidence belongs to `75a5c61`, not the final tree; details and #175, #178, #183 and #184 are recorded in [BROKER-FIRST-IMPLEMENTATION-ORDER.md](docs/BROKER-FIRST-IMPLEMENTATION-ORDER.md). RK live integration and installed Mac B20 remain pending; no install, activation or Seq 5 acceptance. Ledger: `/Volumes/D/scratch/gate-contract-validation/VALIDATIONS.md`.

## 2026-10-29 - Broker verifier compared against RK snapshot on both hosts

Independent review and the coordinating chat verified the native comparison using RustRight helper `f9c6f10bf4295077fe52a4f3b2af371447eeea7d` (tree `33e3eed123be0ef758402c090a5792c232652fa4`) and RK commit `a64eb511f7afa6d03a408bc7c2856cda39ae1f34`: broker, Git and gate reported tree `1365517360dcbfb420b327dd4bdf5849ab53e3b9` on Mac and Dell. Receipts `14c29e9d-058f-4f64-8ed1-52315c82a589` and `9958ba30-14c1-4f84-b69e-b8afcde659b4` and their separate broad-suite results are recorded in [BROKER-FIRST-IMPLEMENTATION-ORDER.md](docs/BROKER-FIRST-IMPLEMENTATION-ORDER.md). No later RK revision is claimed as compared; live integration, installed Mac B20 and Seq 5 remain pending.

## 2026-11-04 - One target per workspace, always warm; concurrent slots deleted (Adrian, LOCKED)

Adrian, 2026-11-04: "delete the code. never multiple targets, ever. this decision must NEVER be opened. anything related to it, should never ever be bought to me. it's a hard constraint. always warm."

A hard constraint, closed for good. Every Cargo workspace has exactly one managed target, and no build ever gets a second target, spare slot, clone, worktree or copy, for any reason. Builds stay warm. The concurrent-slot machinery (`concurrentRoots`, spare slots, slot waves; `service.rs` `let concurrent = false` and the code it disabled) is deleted. The 2026-10-18 "a library's crates qualify in parallel" rule is withdrawn wherever it would need a second target. No chat proposes, asks about or reopens multiple targets or spare slots.

## 2026-11-04 - Lock-wait lending off (Adrian, LOCKED)

Adrian, 2026-11-04: "off". `scheduler.lockWaitLendMaxUnits` defaults to 0 on every host, so a build waiting on a Cargo lock never lends its budget units and the compile budget is never exceeded. A host enables it only through explicit config.

## 2026-11-04 - One build per Cargo workspace; workspaces build in parallel (Adrian, LOCKED)

Adrian, 2026-11-04: "yes so thats the design, lets lock it"; "reject, should never be automatic, the agent building should be able to decide".

- **Per workspace.** A Cargo workspace has at most one build in the pipeline, queued or running.
- **Refused, never superseded.** A second request for the same workspace is refused with a typed error naming the build already there. The broker never cancels or supersedes the existing build; the building agent decides whether to cancel it and resubmit.
- **Parallel across workspaces.** Different workspaces, including several in one repository (HeardRight has three), build in parallel within the compile budget and `buildConcurrency`. One target per workspace, always warm.
- **Contract.** BROKER-CONTRACT interface item 20. The rule for several calls to one workspace is the per-kind entry below, which replaces "a second request is refused".
