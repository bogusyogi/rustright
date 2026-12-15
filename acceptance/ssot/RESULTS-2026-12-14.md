# Delivered acceptance results — 14 December 2026

## Result

The final coordinated Linux run completed in **37.499 seconds**. It invoked the real candidate gate and real standard checker. Real Go tests ran. External GitHub transport was controlled; no network request or hosted run was made.

| Observed state | Checkpoints |
|---|---:|
| Passed | 101 |
| Failed assertions | 3 |
| Blocked capabilities/bindings | 56 |
| Complete-contract designs without full executable bindings | 186 |

**This is not a fully implemented or qualified acceptance suite.** The pack contains **160 executable checkpoints in 11 journey functions**, plus the 186 broader positive/negative contract designs that preserve the complete SSOT obligations. A specific checkpoint's code and result do not imply that every variant of its parent requirement is covered. **35 of 53 groups have at least one executable checkpoint; full coverage of those groups is not claimed.**

The entire source inventory is mapped: 215 numbered observations and 77 overlapping annex records. All 53 groups have positive/negative designs. These three facts—traceability, executable coverage and successful qualification—are reported separately.

## Corrected delivery scope

The owner narrowed current delivery to the 14 named Right Suite repositories and Cargo, Go and Node. The original 53-repository inventory and its 30-repository Phase A are historical reference data. The five additional generic adapters are deferred and their ten discovery checkpoints have been removed. Existing native helpers of selected products remain real dependencies; unsupported SDK/mobile products are not silently declared qualified. See `DELIVERY-SCOPE.md`.

## Run scope

| Part | Journey functions | Written checkpoints | This run |
|---|---:|---:|---|
| Current engine, actual Go QA, recovery/queue/trim and native branch | 6 | 50 | 47 passed; 1 failed; 2 native blocked |
| Actual standard CLI, one fault at a time | 1 | 40 | 40 passed |
| Real gate with controlled external GitHub transport | 1 | 16 | 14 passed; 2 failed |
| Consolidated plan/workflow/release contract | 3 | 54 | 54 blocked: public operation bindings are not present |
| **Total executable** | **11** | **160** | **101 passed; 3 failed; 56 blocked** |

The 37.5-second wall measurement includes the prepared engine/policy runs, transport observer preparation and the blocked target reporting. It excludes building the supplied gate/standard binaries, native Rust work, Windows/macOS execution, real hosted CI, real installers and publication. It is **not** a timing claim for complete qualification.

The engine journeys use two-way bounded parallel execution and share compiler caches and supplied immutable executables. Phases within a journey reuse mutable state. Assertions are not each given a new cold repository. The transport observer is built once for its journey. No recurring Cargo-versus-gate race runs.

## Three red checks, two underlying defects

### 1. A required Go test can skip and still qualify

**Case: `RUN-H02-N-skipped-go`.** The valid control executes the actual required Go test. Its negative changes only the fixture input so the same test reaches `t.Skip`. The retained Go JSON stream has the test's `run` and `skip` events followed by the package-level pass. The gate reports `final: pass`, and `gate stored` reports no missing outcome for the same source.

The source cause is the command-level success rule in `qualification-gate/src/goqa.go`: zero command exit status establishes the Go QA pass and its stored completion record. It does not reconcile mandatory case IDs against terminal test outcomes. Source: [candidate goqa.go](https://github.com/bogusyogi/rustright/blob/f2d28684787499ff03d26f75350e968aca9c5c74/qualification-gate/src/goqa.go).

**Required change:** put the required test/journey IDs in the selected plan and consume structured terminal outcomes. Every mandatory ID must have a terminal pass. Missing, filtered, skipped, cancelled, timed-out or failed mandatory cases must block admission. Bind stored admission to the manifest and exact observed IDs; counts alone are insufficient. Explicitly optional cases retain their own policy. `go vet` remains a command outcome with its own semantics.

### 2. Remote startability checks occur after local work

**Cases: `TRANSPORT-public-guard-N` and `TRANSPORT-source-binding-N`.** A private `ci` request executes local producer, app tests and Go QA before refusing dispatch. A request whose commit is absent from the remote also performs local Go QA before refusal. The independent process/Go witnesses make the extra work observable. Private `ci-only` did avoid local work.

The early `ciRefused` / `ciStartable` path checks workflow and origin shape. The public/private and remote-commit checks occur later in `ciDispatch`, after local work. Sources: [candidate cli.go](https://github.com/bogusyogi/rustright/blob/f2d28684787499ff03d26f75350e968aca9c5c74/qualification-gate/src/cli.go) and [candidate dispatch.go](https://github.com/bogusyogi/rustright/blob/f2d28684787499ff03d26f75350e968aca9c5c74/qualification-gate/src/dispatch.go).

**Required change:** perform the read-only remote eligibility/source checks for both CI routes before admitting local producers or Go QA. Bind the pre-dispatch decision to the exact repository, commit/tree and workflow revision. Revalidate at the actual dispatch boundary if necessary, but do not wait until after a local build to discover a known-private or missing-source request. An uncertain remote check must fail closed without local compilation.

The transport is controlled to make negative conditions deterministic; this is protocol/ordering evidence from the real gate, not live GitHub qualification. Neither production checkout was changed.

## Negative-test sensitivity demonstrated

The unmodified standard checker passes both `POL-R1-P` and `POL-R1-N`. In an isolated copy of its actual source, the `--no-deps` rejection condition was removed and the real checker rebuilt. The same positive control still passed, while `POL-R1-N` failed because the broken checker accepted the invalid lock proof. That is the expected mutation result. The production source was untouched.

The evidence verifier has 15 focused controls, including a paired check that a deferred reference case cannot block current delivery while the same unimplemented case made mandatory does block it. They reject changed suite identities, missing executable identities, unknown/deleted/unimplemented cases, flipped polarity, skipped result labels, duplicate outcomes, missing evidence, unfinished reports and mocked-gate claims. The HTML importer was separately exercised with deliberately invalid inputs. These controls test the evidence system and are never counted as gate passes.

## What remains genuinely open

The 186 unbound designs remain visible: 182 are current automated contract designs, two are documentary controls and two are explicitly deferred database-specific variants. Current mandatory designs remain incomplete; the pack does not claim that all were converted into executable regressions. Some broad groups are partly exercised by the new narrow checkpoints. Remaining coverage includes exact packaged installation/upgrade, actual shared Rust compiler units and invocation observation, cross-home native ownership/reuse, toolchain installation races, deterministic Windows handles/PID/boot behavior, live hosted dispatch and three-runner cache transfer, the selected Cargo/Go/Node product and native platform paths, real installed-package QA and provider publication.

The 54 target assertions are written, with actual subprocess and independent graph/artifact oracles, but need bindings to the consolidated operations being moved out of RightKit. Their template is not a replacement implementation and cannot return invented success. The two native Rust checkpoints require the real toolchain; they are blocked here. Their narrow artifact-preservation scope does not independently prove zero `rustc` invocations.

All 15 historically Unresolved observations remain historically unresolved. All Outside/documentary records remain visible; related passing code tests cannot certify an agent's compliance or explain a past event.

## Identity and integrity

- Candidate source under test: `f2d28684787499ff03d26f75350e968aca9c5c74`.
- Exact suite identity: `d080797d4bd20029cbd2749dfbcd08eb254e98a76b74e0667dfea50925692050`.
- Gate executable SHA256: `cef8e752bcd69e9e4c41900cd619531be50c162e2ad87507bd5534c922a40108`.
- Artifact set identity: `db9ec280f46bea63ed872fbd6db9b83389f0516b1de22b021e5ab893ee01a13c`.
- Actual report: `evidence/scoped-delivery-linux/results.json`.
- Local build provenance, source file hashes and build limitation: `evidence/candidate-build.json`.
- Structural report/inventory/evidence validation: no errors.
- Runtime test status: **FAIL**, with the three checks listed above.
- Full qualification: **false**.

The supplied source revision is independently recorded by the local build evidence, but this is not an authenticated release pipeline or proof of the distributed archives. The verifier deliberately refuses to promote caller-provided commit strings into full source/distribution qualification.

The original uploaded audit is unchanged. RustRight, RightKit and the archived SSOT main references were rechecked and still matched the audit at this review. No app was deployed, no package published, and no developer machine changed.

## Tracker validation

The final HTML embeds the entire catalogue, the exact 14-repository current scope with a reference-only toggle for the original 53-repository matrix, and the exact coordinated report. JavaScript syntax and DOM execution checks cover initialization, search, evidence validation and note migration. A real Chromium rendering was unavailable in this environment; no visual browser-rendering claim is made. The page uses no external assets and can be opened directly in a browser.
