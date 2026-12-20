# Desktop release decisions

This is the local operating contract for RustRight agents. It records required behavior. Verify implementation against real targets before claiming qualification. Owner source [OD-05, OD-10 & OD-18](https://github.com/bogusyogi/orthic/blob/9bea8ba99760b4058928c607274fd7f4c16c84aa/OWNER-DECISIONS.md#L49), [E2E standard D1–D11](https://github.com/bogusyogi/rightkit/blob/main/docs/E2E-TESTING-STANDARD.md) & [control ADR](https://github.com/bogusyogi/rightkit/blob/main/docs/design/ADR-0005-one-control-service-in-every-app.md).

## Gate boundary

Keep a single Go Gate. Return the selected build and its verified inputs, exact stored hashes & complete test outcomes. Reject wrong-platform, missing, failed, pending, cancelled or stale results before reuse. Keep signing, packaging, QA evidence & publication in RightKit. Never reintroduce local cryptographic Gate receipts under OD-05. Do not rebuild to support QA or upload. Preserve diagnostics for redirected profiles, SSH & unavailable storage. No manual environment workaround is a qualification result.

## Build once, test independently, publish separately

- RustRight Gate builds from the selected commit. Check repository, commit, platform, target, lockfiles, required test outcomes & artifact hashes before reuse. RightKit owns signing, packaging, installed QA & distribution. Apps consume published packages and own their journeys, state inventory & composition.
- Use the same production binary for personal use & background QA. Keep the public CLI limited to declared operations. Owner control enables headless driving without stealing focus. It grants no release authority. Linux cloud development access grants no production approval.
- Allow standalone QA, a pause for personal testing, then a separate explicit request to publish. QA alone never uploads. Keep upload free of compiles, packaging, signing & journey reruns. A requested combined operation may orchestrate these steps.
- Automatically record PASS or FAIL against exact signed installer SHA-256, app, platform & sealed outputs. Retain the runner, journey definitions, executed binaries & actual results. Reuse valid PASS indefinitely for those bytes, even across sessions, retries, later checkout changes or newly added journeys. Changed bytes need new QA even at the same version. Verify original release inputs independently. Reject a mismatched, incomplete or falsified result before any R2 or GitHub write.
- Use standard pipeline enforcement. No agent writes a PASS by hand, supplies a receipt key via environment or approves a runner by typing an owner's name. Owner approval of each exact runner is separate from unattended QA & publication. No per-release prompt. Local integrity checks alone cannot establish historical execution against a hostile same-account process with equivalent access. Keep direct provider permissions separate from this guarantee.

## Real journeys & preservation

- Exercise all applicable journeys for each new installer. Measure before optimizing. Focused development checks cannot qualify a release. Exercise success, cancellation, failure, recovery & persistence. Include HeardRight dictation through paste, audio & history, and CodeRight session workflows. Enforce EN1–EN7. Only Adrian’s written exception permits a unit test for behavior E2E cannot cover. Preserve D9 evidence before deleting tests.
- Run on the owner's real tool & data. No fake, seeded or redirected profiles. Snapshot before the first mutation, including setup & smoke. Inventory preferences outside folders (including UserDefaults and registry when used), databases, history, files, accounts & shared helpers. Never expose private data in evidence.
- Restore every QA change and verify by reading effective state after relaunch. Cover success, failure, cancellation, timeout & crash recovery. Retain recovery material until verified. Incomplete restoration blocks PASS. Preserve unrelated concurrent work. Document each exclusion, writers, scope & reason. Require coverage-owner review on change. Refuse before mutation if an excluded store could be affected or safe restoration is impossible.
- Test the actual customer upgrade from the live installer. Verify existing choices & data after migration, first launch & restart **before QA cleanup**. Verify interrupted update & rollback leave a usable previous state. A staged payload alone cannot prove upgrade safety.
- HeardRight first, then ViewRight, on Mac & Dell. These four historical cells anchor qualification. Apply the standard to remaining owned desktop apps including RightPass & PlayRight, with per-app acceptance. Exclude third-party repositories, SellRight & WorkRight from this rollout. Legion follows its separate Go route. Preserve OD-18 sequencing.

Turn every failure into a regression assertion. Keep frozen suites immutable. Require an independent challenge of the exact integrated pair. Report unrun native cases explicitly.
