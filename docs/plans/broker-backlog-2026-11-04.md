# Broker backlog evidence, November 4, 2026

Read-only source: Claude chat **Broker (Claude B)**, Dell, session `a5243dab-faa1-4ce4-a2c2-409481d16efc`, workspace `D:\Claude\rustright`. Original transcript is under `ClaudeProfiles/claude-b/claude-config/projects/D--Claude-rustright/` on Dell. This summary records historical conversation claims; it does not certify deployment. No message was sent to that chat during reconciliation.

| Transcript location (UTC) | Evidence |
|---|---|
| 10:43–10:55, lines 3429–3556 | Adrian requires automatic handover, same job IDs/order, no caller resubmission, completion-aware treatment of running jobs. New broker serves new work; near-complete jobs finish old; early jobs requeue. |
| 12:03, line 5225 | Broker reports Dev Drive comparison did not justify relocation; recommends same-volume managed-root rename with source checkouts retained. |
| 15:43, line 11577; 19:07, line 12209 onward | Broker reports both hosts at `bebfe52`; `f834d5d3` remains uncompiled/uninstalled. Earlier source presence or successful empty-host switches do not prove contention/live handover. |
| 16:51, line 11787 | Pending: real-Cargo pool/failure tests, broken-crate receipt proof, lease-status timing/history pruning, sccache comparison, linker comparison, production measurements, root migration & eight open issues. |
| 17:55, lines 11825–11852 | Adrian: "no, it just needs to have some receipts from class A". Broker retires worker protocol; gate runs Class A, broker verifies receipt at admission & START. |
| 18:04, line 12017 | Eight issue closure conditions listed; Bottlenecks' measurement freeze reported ended. Remaining pool fix, Class A receipt, lease-status & directory move also listed. |
| 18:55, line 12138 | Records no Node in broker/installer, release build for dev installation, real-broker tests, no C: agent data & receipt-only Class A. Daily broader efficiency scan & no-visible-Terminal signing rule assigned outside broker. |
| 19:09–19:22, lines 12232–12269 onward | Root move requires coordinated gate resolver; artifacts/runs ownership & legacy environment-variable meaning remained open. Recommendation is not owner acceptance. |

Eight issues also returned by GitHub open-issue search on November 5: [#54](https://github.com/bogusyogi/rustright/issues/54), [#58](https://github.com/bogusyogi/rustright/issues/58), [#70](https://github.com/bogusyogi/rustright/issues/70), [#93](https://github.com/bogusyogi/rustright/issues/93), [#130](https://github.com/bogusyogi/rustright/issues/130), [#219](https://github.com/bogusyogi/rustright/issues/219), [#226](https://github.com/bogusyogi/rustright/issues/226), [#227](https://github.com/bogusyogi/rustright/issues/227). Some issue bodies retain older implementation descriptions; open state alone does not establish missing code.

The [locked plan's acceptance register](rustright-toolchain-plan.md#inherited-work--explicit-acceptance) assigns each obligation, phase & owner. Already reported repairs are regression subjects, not automatic rewrite tasks. [Original measurement record](../audits/broker-2026-11-04/MEASUREMENTS.md) supplies historical baselines.
