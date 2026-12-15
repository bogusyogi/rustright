# RustRight acceptance tests and SSOT tracker

**Open `SSOT-Acceptance-Tracker.html` to inspect the failures, their positive and negative controls, executable code bindings, and actual run evidence.** Open `RESULTS.md` for the exact delivered results and remaining gaps. The complete uploaded source audit is retained beside this `pack` directory in `source-audit/`.

This is a tests-first delivery. It does not rewrite the production gate, publish a package, install anything on the Dell/Mac, or claim that every historical requirement is implemented or qualified. The current candidate is deliberately allowed to fail a newly written regression. A test that detects a defect is working; changing that test to accept the defect would erase the protection.

## Delivery scope

**14 named Right Suite repositories; Cargo, Go and Node now.** Pulse, CodeRight and HeardRight come first. See `DELIVERY-SCOPE.md` and `Right-Suite-Delivery-Matrix.csv`. The original 53-repository inventory is reference data. Its old 30-repository Phase A and five deferred generic adapters are not release prerequisites. Moving the gate responsibilities out of RightKit stays current; the broader RightKit language migration comes after the scoped gate/app delivery.

## Positive, negative and mutation tests

| Kind | What changes | Correct operation result | Correct test result |
|---|---|---|---|
| Positive | A valid request and all required inputs/outcomes | Accept, execute and produce the expected observable result | PASS |
| Negative: invalid request | One source identity, selector, policy rule, output or required outcome is invalid | Refuse for the specified reason, with no forbidden work | PASS |
| Negative: damaged cache | A reusable artifact is corrupted or missing | Refuse stale admission and, on an execution request, recompute the necessary work safely | PASS |
| Broken implementation | A gate rule is intentionally removed or weakened | The acceptance assertion detects the defect | The affected test FAILS; the mutation experiment succeeds |

An unrelated error is not a passing negative control. If the fixture cannot establish its valid baseline, the negative is BLOCKED. A missing compiler, failed login, malformed setup or early preflight error cannot stand in for the intended assertion.

## What the tracker shows

- All **215 numbered observations, L0–L214**, with their original text, source revision, historical disposition and current requirement.
- All **77 LR/S annex records**, individually mapped. They overlap the numbered observations and are not counted as 77 additional distinct defects.
- **53 behavior groups** with complete paired contract designs and explicit variants for easy-to-miss historical failures.
- Actual executable checkpoints as separate `RUN-*`, `POL-*`, `TARGET-*` and transport IDs. A narrow passing checkpoint does not certify every behavior in its parent group.
- The **14-repository current scope** by default, with a reference-only toggle for the original 53-repository inventory. Native workspace boundaries and source findings remain visible; old adoption labels do not expand the current release requirement.
- A selected candidate/platform/run. Reports from different candidates or runs are not silently combined into green coverage.
- Notes, owner and next action, saved in the browser; Export/Import progress preserves them. Manual notes cannot mark tests passed.

The page works offline and has no third-party scripts or network dependencies. Use **Import run JSON** for the coordinator's `results.json`. The HTML checks identity and report structure, but cannot authenticate the author or re-execute tests. Keep the raw evidence and use the command-line verifier when checking artifact files.

Historical `Unresolved` stays visible even after a later prevention test passes. An unexplained old failure is not retroactively explained by a green new candidate. Outside-runtime agent/owner/host obligations remain visible without fabricated gate passes.

## Run the suite

Prerequisites are Python 3.10+, Git, and the actual built candidate executables. Supply the actual Go compiler for real Go QA and the CI-transport observer. Native Rust tests require the real compatible Cargo/rustc/rustdoc already installed; this suite does not install them. The target workflow tests need PyYAML only when those operations are bound; see `target/requirements.txt`.

From this `pack` directory:

```sh
python3 tools/verify_pack.py
python3 tools/run_acceptance.py \
  --gate /absolute/path/to/gate \
  --standard /absolute/path/to/gate-standard \
  --go /absolute/path/to/go \
  --candidate-commit FULL_40_CHARACTER_SOURCE_COMMIT \
  --out /absolute/path/to/new-results \
  --parallel 2
```

On Windows use `py -3` and Windows executable paths. Add `--native` when the real Rust prerequisites are available. Add `--target-binding /path/to/reviewed-binding.json` only when the consolidated gate exposes the plan/workflow/admission operations described in `target/README.md`. The template binding is explicitly unbound and cannot manufacture a pass.

The output directory must be new. Existing runs and shared caches are retained. Every command is invoked with an argument array, not through a shell. The gate and standard are supplied once; they are not rebuilt per test. A single small transport observer is prepared once for its journey.

The coordinator returns `1` for a failed assertion and `2` for incomplete capability/coverage. Either must block a claim of full qualification. A sub-run that passes only its selected scope is not full acceptance. `results.json` includes a terminal entry for every catalogue case, including designed/unimplemented controls and blocked capabilities.

Verify the report and all referenced evidence files:

```sh
python3 tools/verify_pack.py \
  --results /absolute/path/to/new-results/results.json \
  --check-evidence --json
```

This command checks the report's integrity and inventory. A structural PASS does **not** mean that its test results passed. For the full release decision use `--qualify`, the exact `--candidate-commit`, and all required platform reports. It refuses unimplemented, missing, failed or blocked cases, mismatched distributions, unsupported source binding and unexercised distributed artifacts.

## Journey design and efficiency

Use end-to-end journeys here too. The subject is a stateful execution system, so the meaningful transitions are cold request → warm reuse → relevant edit → unrelated edit → refusal → repair, plus competing requests and interruption. The expected products and witness ledgers come from the fixture, independently of the gate's planner.

The engine journeys share immutable executables and the Go compiler cache. Each owns its mutable repository/state; sequential phases reuse that warm state. Independent journeys run in parallel within the configured bound. Fresh state is reserved for a distinct isolation or native boundary, not allocated to every assertion.

The narrow policy journey executes the actual standard CLI against one warm tracked repository. Each mutation changes one rule, requires exactly that rule to reject it, then repairs the repository. Focused verifier controls are retained because the tracker itself must reject stale/missing/weakened evidence. They have a separate evidence schema and never count as gate runtime passes.

There is no recurring gate-versus-Cargo speed race, no blanket cache clearing, no fixture product build hidden inside every test, and no claim that a process-selection probe establishes zero actual Rust compiler invocations. Timing in the delivered results is the measured scope only; it excludes unexecuted native/hosted work.

## The code boundaries

| Directory | Purpose |
|---|---|
| `suite/` | Real current gate CLI journeys: entry, reuse, required outcomes, actual Go QA, recovery/queue/trim, and native Cargo when available |
| `controls/` | Real standard CLI single-rule journey and necessary evidence-verifier sensitivity checks |
| `transport/` | Real gate and Go QA with controlled external GitHub transport; protocol/zero-local-work proof only, never live hosted success |
| `target/` | Executable assertions for the single consolidated entry's plan, workflow generation and packaging/QA/publication contract; explicit operation bindings required |
| `catalogue/` | Immutable source records, semantic crosswalk, complete contracts and executable bindings |
| `tools/` | Coordinator, identity/inventory checks, catalogue composition and HTML builder |
| `evidence/` | Actual reports, command output, fixture witnesses, build provenance and mutation sensitivity evidence |

The target binding is a test-side adapter for command spelling and response paths. It must invoke the actual gate and downstream consumer; it must not implement a second planner, fabricate success or derive expected values from the gate's own result. Static plan discovery does not prove native product execution. A controlled GitHub response does not prove a hosted run. A tiny dry-run package does not qualify a DMG or Windows installer.

## Keep the requirement history intact

`manifest-lock.json` binds the source inventory, case inventory and executable suite. Deleting a required case or changing source without a reviewed new suite identity fails structural verification. The guard detects accidental or unreviewed drift; it is not a claim that a privileged author cannot change both code and policy.

To intentionally add a new regression or implement an existing control:

1. Preserve the original observation and add the precise independent positive/negative assertion to the appropriate warm journey.
2. Register the executable checkpoint with its file/function, expected reason and exact scope.
3. Run `python3 tools/refresh_catalogue.py` to compose the source catalogue and executable registries. Inspect the change.
4. Run `python3 tools/verify_pack.py --seal` to create the new reviewed suite identity.
5. Run the actual suite and rebuild the HTML with that report. Old results remain tied to the old suite digest.

Rebuild the standalone HTML from this directory:

```sh
python3 tools/build_tracker.py \
  --catalogue catalogue/requirements.json \
  --apps ../source-audit/Repository-Build-Matrix.json \
  --suite-digest THE_DIGEST_REPORTED_BY_VERIFY_PACK \
  --results /absolute/path/to/new-results/results.json \
  --out SSOT-Acceptance-Tracker.html
```

Do not automatically delete legacy assertions because a new journey has the same name. Retire them only after the corresponding observable positive and negative coverage is established. The tracker keeps requirements independent of whichever gate implementation happens to be under test.
