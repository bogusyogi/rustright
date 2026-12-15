# Four-route journey with controlled GitHub transport

This is **one stateful journey with eight positive/negative pairs (16 checkpoints)**. It runs the actual current gate executable, an actual producer, actual app test process, and an actual `go test` binary. Only the external GitHub API transport is controlled. It makes **no network request and no remote mutation**.

The small Go observer is compiled once. Copies named `gh` and `go` are placed on the fixture's PATH. `gh` records the actual gate's API arguments and returns the selected controlled API response. `go` records the invocation and delegates to the explicitly supplied real Go compiler; it does not manufacture Go results. The real Go test writes its own external witness before passing or failing.

```sh
python transport/run_transport.py \
  --gate /absolute/path/to/candidate-gate \
  --go /absolute/path/to/real-go \
  --candidate-commit EXACT_SOURCE_COMMIT \
  --out evidence/four-routes
```

The output directory must not already exist. With no `--go`, the runner writes 16 blocked results and exits nonzero; it does not replace Go with a stand-in or omit these requirements. The measured candidate digest is authoritative for binary identity. The commit argument is separately labeled caller-asserted unless the outer build procedure binds it.

## Assertions

| Pair | Valid control | Deliberate fault / required safe response |
|---|---|---|
| Cold `ci-only` | Preflight performs no production and contacts no GitHub; `ci-only` dispatches with zero local producer/app-test/Go QA calls | Failed preflight refuses before all local production and remote calls |
| Warm `ci-only` | Real compile first proves the producer and Go test work; warm `ci-only` still invokes neither | Private `ci-only` refuses without local work or remote mutation |
| Local `ci` | Actual local producer/app tests finish before the first remote mutation | Only the real Go test fails; no dispatch follows and its specific diagnostic survives |
| Public/private guard | Public dispatch succeeds at the transport boundary | Private `ci` must refuse before expensive local work |
| Source binding | Actual dispatch fields and binding commit contain the selected commit/tree/request | A different remote commit response must refuse before expensive local work |
| Duplicate request | Repeated request reuses the same dispatch identity with no additional POST | Ambiguous transport outcome remains pending and is not dispatched again |
| Run/attempt identity | Binding records the returned run ID and attempt 1 | Missing returned run ID remains pending; repeat cannot turn it green or redispatch |
| Whole repository | Unscoped CI binds the intended full repository | Scoped CI refuses rather than silently widening its scope |

Every negative requires its equivalent valid control to have passed. Controlled transport modes are restored in `finally`, including after a genuine product assertion failure, so one red control cannot make later requests accidentally private or unavailable. The warm fixture and actual Go build caches are reused throughout.

The dispatch oracle checks exact `expected_sha`, `expected_tree`, `request_id`, `ref`, run ID, run attempt, and the create-only binding ref. It also counts actual POSTs independently of the gate's reply. The local-work oracle counts actual producer/app-test starts, real Go test witnesses, and Go workload invocations. Absence of a test-body witness alone is insufficient because compilation can fail before the body runs.

## Honest scope

Results use `scope: transport-contract`, `transport_mocked: true`, `gate_mocked: false`, and `full_qualification: false`. A successful controlled dispatch is reported as **dispatched**, never a hosted pass. These tests do not prove live GitHub permissions, runner placement, hosted compilation, cross-runner cache restoration, final hosted conclusions, interactive Windows behavior, or the future consolidated packaged launcher.

The pinned floor in this isolated process fixture is a known real fixture checker. This journey verifies route ordering and effects; it does not replace the separate tests of actual `gate-standard` policy content.

## Defects exposed during development

The development run reached 14 passing assertions and two failing negative controls on the staged candidate:

1. Private `ci` performed local production, app tests and Go QA before eventually refusing the private repository.
2. A source commit absent from the remote performed local Go QA before eventually refusing dispatch.

These remain red deliberately. The source's early `ciStartable` check validates workflow shape and origin syntax; actual visibility and remote commit checks occur later in `ciDispatch`. Moving those startability checks before local work is required by the accepted route contract.

That development report was correctly invalidated for qualification because other pack source files changed concurrently. Use the final coordinated run for candidate/suite-bound counts. The observations identify real reached assertion failures; they do not grant qualification to the earlier changing suite.
