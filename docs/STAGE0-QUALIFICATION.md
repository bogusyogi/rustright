# Gate & RightKit CI · Stage 0

## Baseline and targets frozen before implementation, 1 January 2027

Measure the same six packages on each host. Record warm-up, tree, toolchain,
job membership, queue seconds, work seconds, Gate steps, Cargo units and tests
separately. Do not infer a package cost by dividing a joint build by its size.

The 31 December Mac control used RightKit 9bdc809957e0 with published Gate
0.6.45. Unchanged used 29 stored steps (4 s). An empty commit repeated seven
tests (44 s). The unused root additions ran 22 more steps, 315 s first time
and 32 s on repeat with no compilation. A shared change ran 130 s (42 crates
compiled), return to base 28 s, a version rise 85 s (four compiled).
The Dell control failed twice, then the empty commit failed (597, 612, 591 s
respectively, zero queue, zero of six finished). All three recorded request
exhaustion. No successful matched Dell baseline exists. Do not infer a speedup
from a failure or use Mac times for Windows.

| Case | Required result on each host |
| --- | --- |
| Unused root declaration | Zero otherwise eligible build steps rerun with an intact warm target. Report eligible & excluded counts with reasons. Preserve revision-bound tests. |
| Inherited change | Invalidate every affected member, including host, target, build & dev dependencies. Zero misses for proven independent steps with identical inputs and warm targets. No false hit. |
| Version or lock change | All changes to the lock remain full inputs until resolved-graph equivalence is proven. Zero false hits. Record every conservative rerun. |
| Switch back | Zero misses for equivalent eligible inputs and matching target markers. Zero reuse of displaced target outputs or other-commit test verdicts. |
| Campaign | At most 590 s work per request. Each group queues anew. No priority jump, hidden failure, repeated admission without progress or deadline reset. Complete 39 and 94 packages on Mac & Dell using published Gate. |
| CI | Cover every outstanding crate before replacement. No cancellation of release work. Record delay separately and show safe fixture publish resumption. |

Separate eligibility and duration. Compare matched successful warm medians
against the same-machine control before claiming lower elapsed time. Complete
missing Windows controls before adoption. Keep dependency rollout held.
Gate self-qualification is hosted only. Never use private applications there.

## Candidate use after release

From the repository's normal clean checkout, use the full commit ID and a
`--workspace ID` pair per Cargo package. Example for a disposable fixture:

```text
gate campaign . --commit FULL_SHA --workspace a --workspace b
```

The coordinator starts ordinary Gate builds sequentially. Each child has a new
request, receipt, work limit & place in line. No ticket spans two requests.
A failed child ends the campaign. To resume, repeat the same command. Only
verified stored results for those inputs can remove work. A final read of the
full selection must pass before success. The group size is a forecast, never
an extension. One command or test taking longer than the cap must be fixed
separately. Keep CI dispatch, publishing and application builds separate.

## Scope of this candidate

* Forecasts use the largest observed sum of compile time and test time per
  package in one ledger entry. Do not add the same tests twice. The ledger
  samples the slowest crates & binaries, so an estimate can be low.
* The foreground coordinator owns no compile slot. Use status or cancel on
  the active build. Stopping the coordinator asks its child to stop & waits
  for it. Queue wait and total elapsed time across requests have no fixed cap.
* Only native locked build steps with a fully local, inspectable dependency
  closure can omit unused registry declarations. A registry macro, build
  script or incomplete path proof keeps the full manifest. This excludes
  external dependencies pending qualification of their source inputs.
  Cargo.lock stays whole. Root performance on RightKit remains unproven.
* No new release or dependency change follows from a passing fixture alone.

## Original requests checked against the published Gate dry-run plans

The Dell ledger records 39 Rust packages at RightKit 311e9a867c3f.
The 94-workspace request at ee942c7116fd contains 93 Rust packages & one
Node workspace, agent-ui-core. Keep its normal setup, build & tests in a
separate request. No packaging or publishing. Both historical checkouts use
parallel tests & resolver 3. Reading these plans establishes membership only.

A failed request stops the campaign. On explicit resume, a recorded cap
failure at this revision limits a new group to at most half the members of
that failed group. A single workspace cannot be divided. Its owner must
resolve an overlong individual command. No automatic retry or deadline reset.
