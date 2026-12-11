# Contract audit (handoff item 4)

> **11 December 2026: where the tests are now, and two rows that changed.**
> The Python files this page names are gone. Every case is a Go test in
> `src/e2e` under the same words; `CROSS-CHECK.md` section 3 has the table
> of which class went to which file (G to `letgo`, `outside`, `core` and
> others; F to `fixes`, `setup`, `once`, `native`; R to `regressions`), and
> `sample-app/qualify.py` is `src/e2e/qualify_test.go`. "Mutation" is now
> `go run ./selfcheck mutations` (`src/selfcheck/mutations.json`). Nothing
> runs on a push: CI is started by `gate ci . --to ci`. The row "No GitHub
> API, routing or workflow dispatch in the gate" no longer holds and is
> marked below: since 10 December the third command starts a repository's
> workflow through `gh` (`src/dispatch.go`), on the owner's ruling of that
> day. The row on an unexpected rebuild follows `HANDOFF.md` as amended: it
> is noted and the build goes on.

Each line of the handoff's "Binding behavior" and "Owner acceptance", mapped to
the tests that hold it. Test names are classes and methods in
`acceptance/test_gate.py` (G), `acceptance/test_fixes.py` (F),
`acceptance/test_review_regressions.py` (R), Go unit tests in `src/` (U), and
`sample-app/qualify.py` (S), which runs on every push on Linux, Windows and
macOS. "Mutation" means `acceptance/mutation-check.sh` breaks that behaviour in
a copy of the source and the named test catches it; that script runs on every
push. "Gap" means no executable evidence yet. Written 7 December 2026, at
`219a27a`; the test-lane and `--target` rows were closed by the commit that added this file.

> 11 December 2026: the G, F and R files are ported to Go and deleted. A name
> below marked G, F or R is now a Go test in `src/e2e/`; `CROSS-CHECK.md`
> section 3 has the table of which Python class went to which Go file. S is
> `src/e2e/qualify_test.go`, and the mutations are `src/selfcheck`.

## Binding behavior

| Clause | Evidence | Gap |
| --- | --- | --- |
| Class A first; a failure prevents B and build | G `TheFiveTests.test_1_broker_refuses_a_job_whose_class_a_has_not_passed`, `test_1b_a_forged_job_runs_only_what_the_commit_declares`, `test_1c_nothing_runs_when_the_gate_service_is_down`, `test_2_class_a_first_and_every_failure_reported`; R `test_tampered_verdict_is_refused_even_with_cached_checks` | |
| Class A does not compile | G `StandInWithRealCargo.test_a_class_a_check_that_compiles_is_refused`; R `test_swallowed_compiler_refusal_blocks_class_a`; F `NativeBuildTools.test_a_native_tool_is_refused_outside_a_step_that_may_compile` (native tools) | |
| Class A is deterministic | Pinned tools on the exact files of the commit, run once per request (`DECISIONS.md` G2): the checkout rows below (exact commit, tracked files only); G `TheFiveTests.test_4_…`, `PerFileChecks` (same inputs answered from the cache, not run again) | |
| B and compilation share one machine allowance | G `SharedTokenPool.test_two_real_builds_share_one_pool_of_compile_tokens` (real cargo, measured overlap), `TheFiveTests.test_5_workspaces_build_together_from_one_pool_and_a_workspace_never_overlaps`; F `NativeBuildTools.test_native_tools_of_two_jobs_share_the_one_allowance` (RR-7 (b)) | |
| Test binaries are compiled under the allowance and run without compile capacity; no compiling in noncompiling lanes | F `TestsOutsideTheBroker.test_another_repository_builds_while_the_tests_run`, `test_a_failing_test_fails_the_job_and_is_not_stored`; F `NativeBuildTools` (a test step's native build is refused); G `StandInWithRealCargo.test_a_test_step_that_compiles_rust_is_refused` (real cargo; mutation `tests-may-compile-rust`) | |
| Packaging when requested | G `MoreBehaviour.test_package_reruns_the_build_it_needs_and_stores_its_output`; F `CallerBoundAuthority` (package steps that sign) | |
| No fixed workspace count or fraction; about 80% of the cores; memory headroom | U `TestJobsAreEightyPercentOfTheCores`, `TestTheBudgetIsAShareOfTheCoresAndNothingIsMeasured` (admission is by what is free) | Utilisation and memory headroom are not measured on real hosts. That is item 5 |
| Independent workspaces overlap; one active job per workspace, including its target during tests | G `TheFiveTests.test_5_…`; F `TestsOutsideTheBroker.test_another_repository_builds_while_the_tests_run` | |
| One scheduler | Structural: `scheduler` in `broker.go` is the only dispatcher | |
| Class A cached by relevant inputs | G `TheFiveTests.test_2b_…`, `test_4b_…`, `test_4c_…`, `PerFileChecks` (three tests), `ReportedDefects.test_changing_where_a_check_runs_reruns_it`, `test_declared_toolchain_and_environment_are_in_the_key`; F `Fixes.test_a_changed_policy_file_is_not_answered_with_a_stale_pass` | |
| B inputs and outputs validated; reuse only if required outputs are valid | R `test_deleted_target_is_not_an_identical_pass`, `test_deleted_output_is_built_again`, `test_same_size_target_replacement_is_not_reused`, `test_deleted_native_executable_is_restored`; F `Integrity.test_a_stored_output_that_was_changed_is_rebuilt_not_served`, `WhatSetupLeftIsChecked` (three tests, RR-5); R `test_a_product_changed_with_its_size_time_and_mode_kept_is_not_reused` (mutation `products-checked-by-stamp-only`). Build products are checked by SHA-256 as well as size, time and mode (owner ruling, 7 December); Cargo's working files (`deps`, `build`, `incremental`, `.fingerprint`) by size, time and mode, as Cargo owns their freshness. Package outputs by digest | |
| Permanent target per workspace; cargo owns freshness | G `RealCargo.test_cargo_rebuilds_only_the_crate_that_changed`, `HundredCrates.test_100_crates_two_roots_changed_twenty_rebuild`; S (leaf, build-script and feature edits rebuild exactly the crates they affect) | |
| An unexpected rebuild is stopped before it compiles and fails as infrastructure; the next requested run is let through once; repeats are recorded for the owner | G `StandInWithRealCargo.test_a_rebuild_nothing_accounts_for_is_stopped_before_it_compiles` (stop, outcome, alert log, then one recovery run), `test_a_changed_machine_setting_is_stopped_at_the_first_crate`, `test_what_should_rebuild_does_and_is_never_refused`, `RealCargo.test_without_the_stand_in_an_unexpected_rebuild_still_fails_the_step` | |
| Unit identities, not only counts | G `HundredCrates` (names of the twenty), `StandInWithRealCargo.test_a_rebuild_…` (crate named); U `TestAuditNamesOnlyTheRebuildsNothingAccountsFor` | |
| No automatic retry | F `LoopCauses.test_an_interrupted_job_is_simply_run_again` (a new request, not a retry) | One exception, confirmed by the owner (`DECISIONS.md` G5): a job whose runner never started (nothing of it ran) is queued again once (U `TestAJobWhoseRunnerNeverStartedIsQueuedAgainOnce`). It retries no work |
| No gate-version-driven invalidation | G `TheFiveTests.test_4d_changing_the_gate_invalidates_nothing`; U `TestTheKeyHasNoGateVersionHostOrTimeInIt` | |
| An identical in-flight request is refused as busy, naming the job | G `MoreBehaviour.test_a_second_overlapping_run_is_refused_and_names_the_first` | |
| Cancel by name, including a started job | F `CancelByName.test_a_running_job_is_cancelled_by_name_and_the_next_one_runs` | |
| A completed identical request reuses the result | G `ReportedDefects.test_an_identical_request_runs_nothing`; S (the second `gate ci` queues and compiles nothing) | |
| No automatic cancellation, preemption or resubmission on polling | F `OneAnswer.test_a_request_that_outlasts_its_asker_is_observed_not_asked_again` (RR-6) | One exception, confirmed by the owner (`DECISIONS.md` G5): `gate ci` closes out queued jobs a killed `gate ci` run left behind (F `AfterAKilledRun`). It cancels only jobs that never started, of a run that no longer exists |
| Release profile only | U `TestOnlyTheReleaseProfileIsBuilt`, `TestTheStandInHoldsEveryCompileToTheReleaseProfileAndTheGatesTarget`; G `StandInWithRealCargo.test_a_script_cannot_build_another_profile`, `test_a_build_for_a_named_target_goes_through_and_rebuilds_only_what_changed` (`--target <host triple>`; mutation `named-target-not-release`) | Only the host triple is built in CI. A cross target needs its standard library installed on the runner |
| Exact commit in a persistent checkout, only affected files rewritten, no dirty input | G `MoreBehaviour.test_the_working_tree_is_never_read`, `test_checks_never_write_the_developers_repository`, `test_an_older_commit_can_be_run_by_name`; U `TestOnlyChangedFilesAreRewrittenAndTheRepoIsUntouched`; F `Integrity.test_a_build_step_that_changes_the_commits_files_fails`, `test_a_step_that_moves_head_to_another_commit_with_the_same_files_fails`, `Fixes.test_a_check_that_edits_a_tracked_file_fails_and_no_check_is_run_twice` | |
| No needless process starts, snapshots or repeated work | U `TestPlanningDoesNotStartAGitProcessPerCheck`; S (warm run compiles nothing) | |
| Local `gate run`; hosted `gate ci`, same implementation, no resident daemons | R `test_direct_ci_does_not_start_services`; G `Consolidation.test_gate_ci_runs_one_request_to_its_end_with_a_gate_of_its_own`; F `OneAnswer.test_gate_ci_json_is_one_answer_given_when_every_job_has_ended` (RR-4) | |
| Protected merge and release consume verified evidence | F `SignedReceipts` (five tests), `AcceptedByRightKit` (RightKit's own verifier on a real receipt) | Consumption is RightKit's (the separate migration). Nothing is protected before item 6 |
| ~~No GitHub API, routing or workflow dispatch in the gate~~ Superseded 10 December: `gate ci --to ci` starts the repository's own workflow through `gh` (`src/dispatch.go`; `TestRev5…` and `TestConsolidation…` in `src/e2e`). No other GitHub call. | Was: structural: no such call in `src/` (searched 7 December); U `TestScopeNoDependencies` (standard library only) | |
| Line cap | U `TestScopeSize` (7,100) | |

## Owner acceptance: the five failure conditions

| Condition | Evidence | Gap |
| --- | --- | --- |
| 1. A build bypasses the gate | G `StandInWithRealCargo.test_direct_compiles_are_refused_and_questions_still_work`, `test_blocking_works_through_cargo_config_alone_and_can_be_undone`; F `NativeBuildTools` (RR-7 (a)), `CallerBoundAuthority.test_a_lease_copied_out_of_a_running_step_is_refused` | Not a wall, by design and documented: `RUSTC_WRAPPER=` set empty skips the Rust stand-in, and a native tool started by its full path is not seen. Independent protection is item 6 |
| 2. Compilation or Class B before Class A passes on the exact inputs | As "Class A first" above; F `Fixes.test_a_queued_job_is_not_refused_because_another_commit_was_checked`; G `ReportedDefects.test_a_job_is_refused_if_the_step_list_changed_after_it_was_queued` | |
| 3. Valid work repeated, or an invalid pass reused | As the cache rows above; S (warm run and exact rebuild sets) | |
| 4. Resources wasted by needless serialisation or fixed fractions; noncompiling tests holding compile capacity | G `SharedTokenPool`, `TheFiveTests.test_5_…`; F `TestsOutsideTheBroker`, `NativeBuildTools` | Real-host measurement (item 5). Parallelism inside one native tool is not counted (RR-7 (c), only if measurement asks) |
| 5. Wrong commit, dirty inputs, or the whole snapshot copied | As the checkout rows above; U `TestOnlyChangedFilesAreRewrittenAndTheRepoIsUntouched`; S | |

## Contracts that still describe the previous gate

In this repository, the previous broker's contract (`docs/BROKER-CONTRACT.md`)
is only in history at `ca84ba6`. `HANDOFF.md` refers to it for item 3.

In RightKit (read at `ad21508f`, qualification branch `qualification/release-gate-r22`),
these live documents still describe the previous gate or broker:
`docs/GATE-CONTRACT.md`, `docs/BUILD.md`, `docs/CI.md`, `docs/PIPELINE-ARCHITECTURE.md`,
`docs/RIGHTKIT-THIN-BUILD-CONTROL.md`, `docs/STAGE-SIDECAR.md`, `docs/PLATFORM-MATRIX.md`,
`AGENTS.md`, `README.md` and `STATUS.md`. Dated audits and plans that name it are history, not contracts.
They belong to the RightKit migration and are not changed from here. The receipt consumers
that still expect the previous broker's job model are listed in `RECEIPTS.md`.

## Closed on the owner's decisions (`DECISIONS.md`)

- Class A runs once per request; deterministic means pinned tools on exact inputs (G2). The run-twice code of 7 December is removed.
- Reused build products are checked by SHA-256 as well as size, time and mode (G3).
- RR-8: `gate trim [--days N]` (F `Fixes.test_trim_removes_only_what_is_old_and_never_while_a_job_waits`, mutation `trim-while-a-job-waits`), and both exceptions above (G5).

## What item 4 still waits on

The gate's own part of item 4 is closed: every clause above has its evidence on
this branch. The integrated part, the same clauses shown through RightKit's
reference apps (`desktop-app-template`, `e2e-app`) calling the gate, waits on
item 3: those apps reach the gate only once RightKit's migration (R2.2) has
moved their calls to it. It is checked then, in item 5.
