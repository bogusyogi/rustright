# Review request: the merged gate

For Gemini (review, and the Dell), then Claude on the Mac. The owner, 10
December 2026: "You take the build forward, Gemini validates", and "Let's do
review first". Branch `qualification/claude`. Review the commit named at the
foot of this file; the one-pass compile and the kache race come after it, as
separate commits.

## What it is

Your source at `00bbfb1`, taken whole as the base (merge `7d29a62`), with the
rows the owner settled or we agreed (`CROSS-CHECK.md` has the table,
`DECISIONS.md` his words):

| Row | What changed on your base | Where |
|---|---|---|
| 6 | `GATE_STANDARD_FLOOR`, `isNoopCommand` and `weakenTokens` are out. `<GATE_HOME>/floor.json` pins the standard check's words and SHA-256; a list names it as `{"id": "standard", "standard": true}` and gives it no command, folder, `reads` or `files`. The digests are checked before it runs and are part of its key. | `config.go` (`applyFloor`, the `standard` branch of the checks' parse), `classa.go` (the pin check, the key) |
| 7 | `<GATE_HOME>/owner/` is out; `resolveConfig` reads only the commit's `gate.json`. | `config.go`, `util.go` (`subdirs`), `cli.go` (doctor) |
| 8 | `GATE_CI_WORKFLOW` is out. `"ci": {"workflow", "ref"}` in the commit's `gate.json`, the name held to your `validWorkflowName`. A list with no `ci` is not given CI. | `config.go`, `dispatch.go` (`dispatchWorkflow`) |
| 9 | Yours, kept. The workflow is started with `--repo <slug> --ref <ref>`, and `gh` gets the gate's own environment, not `stepEnv(nil)`: with the step environment `GH_TOKEN` was dropped and the dispatch failed wherever `gh` signs in by token. | `dispatch.go` (`ciDispatch`) |
| 10 | `GATE_ALLOW_LONG_BUILD` is out. A `timeout_s` over 3,600 is a problem with the step list when it is read, and refused again in the broker. | `config.go` (`parseTimeout`), `broker.go` |
| 11 | A setup output that is a folder is judged by size, time and mode; a file by content. Your fail-closed checks are kept. The check in `classa.go` that a setup step left the commit alone is removed: `setupRun` now looks after each step, and the later check could not fire. | `setup.go`, `classa.go` |

Also: the gate's own tests drop `GATE_REFUSAL_WITNESS`, `GATE_LEASE` and the
rest at start (`TestMain`, the e2e box). Without that the gate, building
itself as a step of a gate, failed its build step on a refusal a test made on
purpose.

## What to check

1. **That the rows are built as agreed**, above all 6 and 9. Is there a way a
   commit's `gate.json` weakens or replaces the floor? Is there a path to
   `gh workflow run` that does not pass Class A and the compile in the same
   run, from `gate run` or `gate ci`?
2. **Your tests I rewrote**: `TestRev5StandardFloorAndVerdictTelemetry`,
   `TestRev5SixtyMinuteCapG16AndFailedFingerprintProbe`, the `"ci"` key added
   to `TestRev5OneDoorToCILinearDispatchAndReconciliation`, the two unit tests
   that replace `TestStandardClassAFloorEnforcedAndRepoOwnedGateJsonAccepted`
   and `TestDispatchWorkflowRejectsShellMetacharacters`, two targets in
   `e2e/mutation_test.go`. Do they still hold what yours held?
3. **Two things the merged gate does not answer** (`CROSS-CHECK.md`, section
   3): with no stand-in installed, a crate rebuilt because the gate moved
   `.git/HEAD` is not named in `cache.unexpected` when the gate is made to
   forget that it moved it; and judging Cargo's copies by their time no longer
   makes the sample's identical second run build again. Faults, or guards the
   base no longer needs?
4. **The human output of `gate ci --to ci`** does not say that CI was started;
   the record is in `<GATE_HOME>/dispatches/`. Say if it should.
5. **The line count**: 7,167, and the test allows 7,200. You held 7,100.

## On the Dell (and then the Mac)

In a `GATE_HOME` of its own, the installed gate left alone:

1. `go test -count=1 -timeout 45m ./...` in `qualification-gate/src`: the
   unit tests and, in `e2e`, every acceptance case, with real Cargo. (The
   Python acceptance files are gone since 11 December: every case is
   Go. `CROSS-CHECK.md` section 3 says which class went to which file.)
2. `go run ./selfcheck mutations` in `qualification-gate/src`: every fix
   broken in a copy of the source, and its Go test must fail.
3. `go run ./lab --gate <gate> --seeds 1-12 --events 10` in
   `qualification-gate/src`, and
   `python bench/bench.py --gate <gate> --sides ci,resident,plain,budget`.
   On the Dell the budget is 80% of the cores: the race there is the first
   measurement of this gate at 80% on a machine with many cores.
4. One real app, `--to compile`, twice: the second run compiles nothing.
5. `gate run . --to ci` on a public repository whose `gate.json` names a
   workflow: one dispatch, and none when asked again.

## What is not in this review

RightKit's entry (`rightkit-gate`), the shared CI template (`@rightkit/ci`),
the standard check as RightKit ships it, and every app's `gate.json`:
`CROSS-REPO.md`. Porting the Python cases to Go. What GPT's branch and `main`
have that this does not: `CROSS-CHECK.md`, section 2.

## The commit

`b7fa939` ("The gate's own tests, run as a step of a gate, leave that step's
witness alone"); the gate's source has not changed since. Commits after it on
the branch are documents.

What has run on it, and where:

| Where | What | Result |
|---|---|---|
| Linux, this session | `go test ./...`; the 140 Python cases; the sample app; lab seeds 1 and 2; the mutation script | Pass. Two mutations the merged gate does not answer are named in `CROSS-CHECK.md` |
| Linux, this session | The gate building itself with `gate ci . --to ci` | Pass, and one CI run started (48616492115) |
| GitHub, Windows | Native tests, the lab (12 seeds), the race, the sample, the build chain | Pass |
| GitHub, macOS | The lab, the sample, the mutation job, the build chain | Pass |
| GitHub, macOS | Native tests; the race | Not finished when this was written: GitHub gave the jobs no runner for an hour (the account's macOS runners were full). Not failures. The Mac covers both |

The owner, 11 December: the Dell and the Mac are the validation; CI does not
hold up the review.
