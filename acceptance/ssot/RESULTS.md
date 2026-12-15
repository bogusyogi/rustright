# Evidence for a candidate

Use the [branch runs](https://github.com/bogusyogi/rustright/actions/workflows/consolidated-gate-qualification.yml?query=branch%3Acodex%2Fssot-regression-suite-20261215) for the exact commit under review. A new commit needs a new result. The checked-in tracker is built without a reported pass to avoid attributing an earlier commit's result to the current checkout.

1. Match the run's full head SHA and tree to the checkout. Check that its test, lab, mutation, SSOT and final jobs succeeded.
2. Download `ssot-ubuntu-latest-<attempt>` for the coordinated Linux report, paired candidate and `ssot-evidence.zip`. The evidence includes the originating subreports, hosted artifacts and their digests.
3. Download `acceptance-join-<attempt>` for the verifier decision. Reproduce the decision using the [runbook](README.md). A Linux pass needs 686 required entries and zero failed, missing or blocked required outcomes. The 15 inapplicable entries must stay outside the pass count.
4. Import `results.json` in the [offline tracker](../SSOT-Failure-to-E2E-Tracker.html) to inspect the observed states. The derived controls link to the direct assertions that decide them.
5. Inspect the separate `ssot-findings-<attempt>` artifact. The combined job also requires the Linux probes for the historical findings to pass. Use `records.csv` to distinguish the 292 record mappings from observations. A record with no finding probe has no verdict from that lane.

A Linux pass leaves `full_qualification=false`. It grants no publication approval. A missing, expired or unsuccessful RightKit run precludes a hosted pass. Integrity checks alone cannot certify the engine, a product or a host.

## Earlier baseline

The [14 December report](RESULTS-2026-12-14.md) covers the previous `f2d28684` candidate. It recorded 101 passes, three failures and 56 blocks. The skipped Go test and two invalid remote requests remain explicit regressions. The old counts describe that baseline only.
