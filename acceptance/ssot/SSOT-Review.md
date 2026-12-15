# Review of the supplied audit for acceptance-test delivery

Reviewed the uploaded archive whose SHA-256 is `8e75f74af1145c90a8b9458b32bbc3962d0024d5c117be3bd8cede950546c33d`. It is byte-identical to the previous 14 December audit. This review changes the test inventory and traceability, not the archived source report.

## What is preserved

All **215 numbered observations L0–L214** remain present, retaining the source's 119 Active, 27 Revised, 15 Unresolved and 54 Outside classifications. All **77 LR/S annex records** retain their original dated text and source references. The latter overlap the numbered observations; **292 displayed records are not a claim of 292 unique bugs**.

The supplied archive explicitly lacked an exhaustive semantic crosswalk for the 77 annex records. Every retained annex entry has now been read and mapped individually. The mapping records 20 runtime lessons, 17 revised lessons, five evidence checks, 33 documentary obligations and two superseded mechanisms. These categories describe the behavioral lesson, not an assertion that the original incident has been reproduced or closed.

The catalogue contains **53 behavior groups**, a positive and single-fault negative control for each, and **40 additional paired variants** for behavior that generic group names would otherwise conceal. Those are **93 control pairs / 186 case designs**, organized under the existing ten journey families. They are not 93 cold repositories. Implemented journey phases can satisfy more than one record when the independent assertion actually matches, but must not acquire unrelated coverage merely because their parent journey is green.

## Corrections that matter for the tests

1. **The expected response is specified, not inferred from an exit code.** Invalid invocations generally require refusal. Corrupt or stale cached state may validly require recomputation. Therefore a negative test passes when the specified safe response occurs. Any unrelated error, missing prerequisite, zero selected cases, or a different failure reason is an invalid witness.
2. **Source presence is not executed coverage.** The archive's 153 located assertion anchors are retained as historical traceability. None is automatically marked as a current implemented assertion or passing test.
3. **Unresolved history stays unresolved.** A new passing test cannot retroactively explain the original L212 Windows interval. The tracker must show the historical disposition separately from current candidate prevention evidence.
4. **Outside-runtime records remain visible.** Agent behavior, owner decisions, historical review failures and certain host/product obligations cannot honestly be certified by a gate binary. Their applicable documentary/evidence controls are shown, with no invented runtime green status.
5. **The agreement to consolidate RightKit gate machinery is applied.** Public entry, plan/workflow generation and authoritative admission belong to the one gate implementation. An old command alias can locate it; it cannot preserve a competing executor. Signing, package creation, installed QA and provider upload remain ordered effects consuming the gate's authoritative state.
6. **The current four routes are retained.** `ci-only` has explicit cold, warm and occupied-Rust-lane controls; all forbid local producer and Go QA work. `ci` must refuse dispatch after a required local failure and check remote startability before expensive work. Preflight must invoke no compiler or installer.
7. **Shared cache does not mean shared final outputs.** Compatible Cargo intermediates are shared; workspace final products remain privately owned. Native platform/feature/profile differences are legitimate distinct units. A frontend-only edit leaves independent Rust unchanged, while an asset actually embedded by Rust correctly invalidates the affected Rust closure.
8. **The release graph is acyclic.** Producer admission enables packaging. Installed-package QA consumes that exact package. Publication admission then requires all final outcomes and exact artifact hashes. Moving installed QA before package creation is not a safety improvement; it is a dependency cycle.
9. **The latest scope and sequencing correction is explicit.** Current gate adoption covers the 14 named Right Suite repositories and their selected Cargo/Go/Node products. The original 53-repository inventory and old 30-repository Phase A do not block delivery. Gate-related RightKit machinery moves into the gate now; broad RightKit Go/Rust migration follows the scoped gate and real-app acceptance. Native helpers already required by a selected product remain dependencies. Independent previously authorized work is not silently cancelled.
10. **Historical mechanisms are not automatically current requirements.** No blanket cache-miss refusal, retired signed receipts, privileged trust-refresh, named-machine publishing rule, historical reviewer identity, or arbitrary old line-count cap has been added back.

## Annex controls that now have explicit variants

| Record | Positive control | Negative control |
|---|---|---|
| LR10-3 | Exact committed Git tree and modes on Windows | Reconstruct modes from host filesystem attributes and detect wrong tree identity |
| LR10-4 / LR17A-3 | A normal request succeeds after process observation and ownership recover | One failed process listing cannot strand admission or authorize stealing a live owner |
| LR19N-1 | Warm repeat with the same effective inputs | Change only correlation labels; actual compatible compilation must not repeat |
| LR19N-2 | Exact required outcome identity set passes | Equal-count substitution of an unrelated passing ID is refused |
| LR19N-3 | A legitimate declared-input change recomputes only dependents | A retired blanket miss-refusal implementation fails acceptance |
| S12.4-8 | The actual packaged helper exits and its candidate directory can be replaced | A surviving process/handle fails cleanup despite generic child-test success |

## Readiness represented honestly

`requirements.json` is a machine-readable contract and crosswalk. Every base case starts **unbound / not run**. The executable suite must bind a precise assertion and its code location; evidence then binds the candidate, suite, fixture, manifest, platform, run, attempt and artifact identities. A design, code anchor, run, pass and complete qualification are separate states.

Native Windows/macOS/Linux, interactive Windows console behavior, live hosted dispatch and three-runner cache persistence require their real execution environments. Synthetic evidence is suitable for testing evidence validation itself, never for declaring the gate's corresponding runtime behavior passed.

No builds or external mutations were performed by this catalogue review. The root delivery work owns the executable assertions, observed test results and final HTML assembly.
