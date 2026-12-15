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
| Added checks | 334 |
| Total entries | 687 |

The 683 executable entries include 501 direct checks and 182 controls derived from named assertions in the same run. Derived controls reuse their underlying evidence. Two documentary and two deferred entries remain visible and cannot pass from binary execution. Linux requires 672 entries. Eleven additional entries require desktop hosts. The [scope matrix](ssot/Right-Suite-Delivery-Matrix.csv) distinguishes the 14 named repositories from the wider historical inventory. Product discovery and fixture runs cannot certify installed applications.

The [coordinator](ssot/tools/run_acceptance.py) combines runtime, policy, transport, target, Go regression, historical, frozen upstream, RightKit, hosted and evidence checks. The [qualification workflow](../.github/workflows/consolidated-gate-qualification.yml) also runs the testkit, Go tests, lab and mutation checks. A successful Linux loop confers no desktop release approval.

The [archived inputs](original-source/) and [checkpoint catalogue](ssot/catalogue/checkpoint.json) remain available for review. The engine and the deterministic RightKit companion are both part of the test identity. Running an older release against these definitions can reveal failures.
