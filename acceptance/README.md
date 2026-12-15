# SSOT regression acceptance

Open the [standalone tracker](SSOT-Failure-to-E2E-Tracker.html) or the [source matrix](Error-to-E2E-Test-Matrix.csv). The [control register](ssot/Control-Status.csv) gives the source, function, prerequisites and applicability of every assertion. The version tracked by Git contains the definitions. Import a matching `results.json` or generate an annotated copy from a verified evidence export.

The [runbook](ssot/README.md) covers local execution, the Linux loop, evidence checks and the separate release decision. See [results](ssot/RESULTS.md) for how to identify the run for a commit.

| Inventory | Count |
|---|---:|
| Numbered archive observations L0 through L214 | 215 |
| Annex records, with overlap | 77 |
| Behavior groups | 53 |
| IDs preserved from the checkpoint | 353 |
| Original controls with executable coverage | 349 |
| Added checks | 348 |
| Total entries | 701 |

The 697 executable entries include 515 direct checks and 182 controls derived from named assertions in the same run. Derived controls reuse their underlying evidence. Two documentary and two deferred entries remain visible and cannot pass from binary execution. Linux requires 686 entries. Eleven additional entries require desktop hosts. The [scope matrix](ssot/Right-Suite-Delivery-Matrix.csv) distinguishes the 14 named repositories from the wider historical inventory. Product discovery and fixture runs cannot certify installed applications.

The Linux count comprises 511 direct checks, including 14 evidence-validator checks, and 175 derived controls. Within the original 353, Linux runs 342. Seven original controls need a Windows host, including the open-reader test G-F02-N. The seven #2382 checks run the production generator and verifier on Linux and inspect the manifests for both desktop targets. The installed application and console tests retain their native prerequisites.

The ordinary Linux Go E2E package now has 351 top-level names. The merge added 66 to the previous 285. The 20 Go finding checks use a separate build tag and five more additions are Windows-only. The coordinator reuses 104 Go tests as evidence for specific controls. Count each run within its own scope. The 13 additions since the first Linux report are five paired journeys and three bindings to existing Go tests. They cover unexecuted Node and Go tests, staged product repair, competing compilers, a held Rust test, two raw Cargo baselines and an existing concurrency test. The corrected queued-source journey retains its original IDs.

Of the 292 archive rows, 198 describe a gate runtime obligation. Each links to a direct assertion. The other 94 preserve external, documentary, evidence or superseded work. The archive disposition stays separate from present results, including when a previously unexplained failure has a passing prevention test.

The [coordinator](ssot/tools/run_acceptance.py) combines runtime, policy, transport, target, Go regression, historical, frozen upstream, RightKit, hosted and evidence checks. The [qualification workflow](../.github/workflows/consolidated-gate-qualification.yml) also runs the testkit, Go tests, lab and mutation checks. A successful Linux loop confers no desktop release approval.

The [archived inputs](original-source/) and [checkpoint catalogue](ssot/catalogue/checkpoint.json) remain available for review. The engine and the deterministic RightKit companion are both part of the test identity. Running an older release against these definitions can reveal failures.

## Combined branch

The Linux workflow also runs [the combined findings check](run-findings.mjs). It compares the two sets of 292 IDs, preserves both scope classifications, and runs the Go `openfailure` tests, RightKit finding files and L154 managed sync. Its artifact contains `records.csv`, `results.json` and Go events. A failing, missing or skipped probe leaves this check red. A row without a finding probe has no new verdict from this check. Neither the catalogue nor the historical tracker alone establishes closure.

After [preparing the pair](ssot/README.md#prepare-the-linux-candidate), run `node acceptance/run-findings.mjs "$OUT/pair" "$OUT" "$OUT/findings"` from the engine root. Run the ordinary gate E2Es from `qualification-gate/src` with `go test -json -count=1 -timeout=45m ./e2e`. The two commands use different build tags. The Go shards include files applicable to their host. Fetch the real `tauri-build` dependency as in the qualification workflow before an offline Linux run.
