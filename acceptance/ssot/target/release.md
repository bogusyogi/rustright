# Release scenario binding

`release.py` connects the eight positive and eight negative `TARGET-RELEASE` controls to the selected RustRight executable and the matching RightKit checkout. The positives share one real run. The fixture exercises release admission for two small files. Native installer qualification, platform signing, GitHub dispatch and live publication require separate evidence.

## Execution

`prepare --repo <fixture>` keeps the four scripts created by `run_target.py`, adds a small Node process adapter and declares three workspaces in the fixture's `gate.json`. The target runner commits these source files before selecting the fixture commit and tree.

`run --scenario <request> --standard <gate-standard> --rightkit <checkout> --rightkit-commit <sha> --candidate-commit <sha>` requires the target runner's `send: false`, `GATE_ACCEPTANCE_NO_SEND=1` and run ID. Every scenario checks both clean source revisions and the engine version. A private `GATE_HOME` and local `RUNNER_TEMP/gate-bin` select the one-shot path of the production RightKit launcher. This local fixture sets `GITHUB_ACTIONS=true` for that selection only. Its evidence cannot establish a hosted Actions run.

1. `rightkit-gate --to compile` builds the product and runs its required test. RightKit's `readGateStored` must return one selected, digest-matching stored file before any handoff to the package step.
2. RustRight's `gate ci --to package` packages those bytes. The package step uses Node's Ed25519 implementation to sign the package in Minisign format with a fresh in-memory key for the non-suite fixture. The adapter deploys the package, detached signature and public updater key into a new directory. Installed QA calls RightKit's `assertUpdaterMatchesShippedKey` before running the original fixture test. The driver checks the observation, verdict, event order, signature, key and package bytes against the originals.
3. RightKit's `gateAdmissionRefusal` re-reads each workspace through `readGateStored`. Both records and both physical digests must still agree. RightKit's `resolveUpdaterTrust`, `assertUpdaterKeyId` and `assertUpdaterSignature` verify the selected package again before the private provider handoff. The fixture never accesses a production signing key or requests a platform trust decision.
4. `publish-update --dry-run` must select exactly one private update key and the same registration path. That CLI intentionally leaves digest metadata empty in dry runs. The driver therefore gives its observed route, the real package file and the gate digest to RightKit's `uploadVerifiedR2File` with `dryRun: true`. The latter checks the actual file before returning the measured digest and size. Neither operation sends a request.

## Faults and evidence

The driver withdraws the installed-QA cache entry in its owned home for each outcome fault, preserves the original verbatim and restores it after the observation. The production reader must then accept the original package again. A fresh `gate stored` refusal must name `test:1` in the package workspace, with Class A and the stored package still intact. The normalized error identifies the observed state using additional evidence because the gate reports a missing pass without encoding every historical terminal status.

| Fault | Independent evidence required |
|---|---|
| Failed QA | Original installed test prints its observation and exits 1. The gate fails QA while reusing the package. |
| Missing QA | Only the producer test remains after withdrawing the installed test verdict. |
| Pending QA | An owned gate service and broker show the exact job testing inside a hold point. The live stored refusal names both `pending` and `test:1`. |
| Cancelled QA | The same hold point is reached, the real job is cancelled, and its terminal status is read before admission. |
| Skipped QA | Node reports one skip and exits zero. The gate must still fail the test. |
| Equal-count substitution | An unrelated inventory test passes. Its unmodified verdict occupies the installed-QA slot. The producer and inventory passes cannot satisfy the missing installed test. |
| Same-size tamper | A separate copy differs by one byte at the original length and modification time. RightKit must explicitly reject its digest while the store still passes. Its independent updater verifier must return `PUBLICATION_SIGNATURE_INVALID` for the altered bytes. |
| Unsupported provider | Both artifact admissions pass. Only the provider name changes, and RightKit must reject it before planning an upload. |

The scenario command record contains the source, digests, public key, detached signature, observed outcomes, raw test output, child-process observations and hashes of the original subprocess logs. During read-only admission, the shipped RightKit process ledger must show actual `version` and `stored` requests against the pinned gate. Additional children, fixture work or HTTP request starts fail the run. These observations cover the exercised Node and gate paths only.

## Separate dependency checks

The consumer journey in [order.py](../consumers/order.py) exercises the paired `right-release steps --qualification-plan` verifier. The opt-in plan declares a release graph per app configuration. Packaging precedes installed QA, and publication depends on the package and every required suite. The consumer tests remove one publication prerequisite and introduce a reverse edge from packaging to installed QA in independent runs. Each must produce its precise production diagnostic. Only the fixture run above establishes actual packaging, verification and test execution.
