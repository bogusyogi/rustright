# Gate failure catalogue: freeze and change rules

L242 records the loss of a regression suite without making Gate fail. `failures.csv` is the shipped Gate-side catalogue, not a proof register. The 440 ID/owner pairs present at RustRight `429e900d12fb6920118a8ea41d26f1da402faf40` form the first immutable cohort. `required-failure-bindings.txt` lists them as `ID:owner` independently of the live CSV. The guard checks the complete ID/owner set, not a minimum size, and authenticates each immutable cohort against a checked-in content digest so a matching deletion or owner reassignment in both files cannot escape the test. This is an integrity check, not a security boundary against a change to the test itself.

- **Add:** Review the authoritative observation and assign its stable ID. Add the CSV row and append the reviewed ID/owner pairs in a new sorted cohort to the roster without editing any earlier cohort. Append a count and SHA-256 for the new cohort to `failureBindingPins`; the input is the `ID:owner` pairs separated by LF with one final LF. Record the owner decision, source anchor, and intended test bindings in the change record. A name is not a binding or pass.
- **Supersede:** Never delete or reuse an old ID. Retain its catalogue row and frozen roster entry, append a new ID only when there is a genuinely new observation, and record the old/new IDs (or retained ID when only the witness changes), reason, owner approval reference, prior witness and replacement assertions in a checked-in supersession entry below. The old row can point to the successor's witness only if it still asserts the old obligation; otherwise keep an explicit unresolved coverage gap in the evidence ledger. An approved supersession is not execution evidence and never reduces the historical count. Preserve D9 evidence before removing a frozen test.
- **Gate witnesses:** The immutable cohorts in `required-gate-witnesses.json` and any later separately pinned cohort retain the historical obligation and exact witness string for each Gate-owned row. For a reviewed replacement, preserve the historical obligation and witness in the immutable cohort, add complete before/after obligation and witness pairs, owner approval and evidence in `approvedGateWitnessChanges`, and add the narrative entry below. Neither a bare reference nor a frozen historical reference proves that the requirement is exercised now.
- **Owner:** Existing owner bindings cannot be transferred in this snapshot. A proposed transfer needs a separately approved schema and enforcement change that preserves the prior requirement and witness; a supersession note alone does not make a transfer valid.
- **Review:** Reject any modification of an existing cohort or its pin, dilution of historical obligations, or external witness being credited by this guard. Require coverage-owner review for any change. Test names in Gate source are only static references; `release`, `rules` and `legion` are external/unbound here even when the CSV's references are nonempty. Current pass/fail requires the applicable test actually ran against the candidate with checked evidence. Journey-step references index syntactic `j.step` registrations in the test body, not nested function literals, helpers or branches that only run when an unshadowed literal boolean has the opposite value. A literal `for false` contributes only its initializer, not its body or post. A block also stops counting registrations after a direct unconditional return until a label (a possible jump target). This does not prove general control-flow reachability or test execution.

## Supersession entries

- **L126**, same ID and witness. Adrian approved the narrower requirement on 26 December 2026 at 00:11:42 IST: “Yes, narrow L126.” An unchanged verified build is reused across a package-only change; Stage 3 must test the new commit unless revision independence is proven. The same-commit reuse control, the verified artifact digest, and both packaging failure fences remain in the journey. No test is assumed independent merely because it omits a declaration. The frozen cohort and the separate L307 rule are unchanged.

## Scope

The first cohort is **440 shipped RustRight IDs**, not the complete acceptance universe. The separate authoritative inputs have **292 archive observations** and **411 official Orthic IDs**, and their union with the Gate catalogue has **444 IDs**. Official IDs L321, L322, L326 and L328 are missing from the shipped catalogue: they are explicitly unresolved, not silently waived by this freeze. Their admission, the 33 Gate-only rows and the seven differing shared rows require separate scope and witness disposition. Nothing in this guard marks the release, rules, Legion or native product journeys as executed.

## Package discovery addition, 27 December 2026

Adrian’s 1b regression check request covers the malformed RightKit package manifest at 5607e40a, repaired by a379e320. Gate discovery accepted both revisions before this change. GATE-PACKAGE-JSON binds the new check to TestPackageManifestCannotSilentlyDropChecks. This separate cohort leaves the initial 440 obligations and witnesses intact. Its presence records the requirement only.

## Parallel package controls, 28 December 2026

This cohort records eleven obligations covering queue contention, the OD-27 machine folder rule, package scheduling, RightKit release tooling, source identity, discovery & receipt integrity. It leaves both prior cohorts unchanged. A witness identifies a test to run. It cannot establish whether that test passed, a faster build or historical prevention.

## Named packages, 29 December 2026

Adrian requested parallel RightKit Rust builds with regression protection. Gate owns these three observations from the RightKit batch & publisher review. No prior obligation or witness changes.

- GATE-NAMED-BATCH binds the shared directory contention in cargo_cohort.go to TestJourneyNamedRightKitBatch, including the case where one package would lend a feature to another.
- GATE-NAMED-BIN binds binary isolation in cohort_outputs.go to TestJourneyNamedBinaryBatch.
- GATE-STORED-MANY binds the repeated publisher lookups in cli.go to TestStoredManyAdmissions & TestStoredManySelectors. Each selected package still needs its own proof.

## 29 December 2026 · Lock refresh

Adrian requested automatic RightKit updates across consumers. Stream exposed a missing input in the temporary Cargo workspace. GATE-LOCK-TARGETS binds staging in pins_resolve.go to TestPinFetchIncludesImplicitCargoTargets. Gate must copy implicit test, example & benchmark targets before offline fetch. This appends one Gate obligation and preserves all 455 previous bindings.

## 29 December 2026 · RightKit manifest checks

GATE-CHILD-SOURCES protects the catalogue test inputs. TestOneDirectoryExclusionTracksTheSelectedTree checks the selected revision, new crates, nested sources, similar names, manifests & invalid selectors. The source preflight keeps every source file.

## 29 December 2026 · Shared Cargo test executables

GATE-UNIT-READERS protects active test programs. TestAnotherCheckoutCannotEvictAnActiveTest covers two readers, another checkout, unrelated work & an abandoned ticket.

## 1 January 2027 · Gate planning

Adrian requested fixes for Gate & CI on both machines. Gate owns these two
regressions from the RightKit planning investigation at de9fda2f.

- GATE-ROOT-PATHS binds internal/discover/cargo.go to TestMemberCargoInputs for shared targets, patches & transitive path inheritance.
- GATE-TREE-INDEX binds commit.go to TestIndexedReadsRespectDirectoriesAndSubmodules for directory boundaries & submodule refusals during filtered lookups.

This adds two obligations. All previous cohorts retain their original pins.

## 1 January 2027 · Gate process identity

Adrian requested paired Gate & CI proof. In hosted job 164312427317 at
aacac544, journey_queue_test.go:301 found PID 1632 active after a kill.
GATE-HELD-STEP keeps both PID checks in TestJourneyWhileABuildRuns & also
requires the original Windows process object to have exited at each handoff.
The job alone cannot distinguish PID reuse from a surviving child.

## 1 January 2027 · GATE-STORED-UPGRADE

Adrian requested fixes & desktop proof for Gate and CI. Gate owns this case.
The 39-package request at RightKit 311e9a867c3f took over two minutes to start. In cli.go storedReply calls classa.go storedClassAAfterUpgrade separately for each admission.
TestStoredUpgradeSharesScanButNotVerdict covers the obligation.
Existing witness cohorts & pins stay intact.

## 1 January 2027 · GATE-PARTIAL-TIMINGS

Adrian requested fixes & desktop proof for Gate and CI. Gate owns this case.
At RightKit 88cc4071f0 the first 18 packages exhausted 590 seconds with none finished. campaign.go had accepted a fraction of a second of test history as the whole cost.
TestCampaignPartialTimingsKeepPlanningReserve covers the obligation.
Existing witness cohorts & pins stay intact.

## 1 January 2027 · GATE-REMOTE-HEAD

Adrian requested fixes & desktop proof for Gate and CI. Gate owns this case.
In hosted job 164345007225 the same-commit test reported a failed branch verification. journey_ci_test.go now initializes the files read by teststep/main.go before starting any remote caller.
TestJourneyRemoteRunsSideBySide covers the obligation.
Existing witness cohorts & pins stay intact.

## 1 January 2027 · GATE-REQUESTER

Adrian asked which session started a build. A folder, commit & process ID left that unclear.
Gate owns this case. TestJourneyRequester checks the original requester through detachment, overlapping requests, status, completion & the build ledger.
TestRequesterAttribution covers session labels, native launcher fallback & legacy records. All previous cohorts & pins remain unchanged.
