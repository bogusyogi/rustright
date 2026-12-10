#!/bin/sh
# Show that the tests for the fixes have teeth: break each fix in a copy of
# the source, build it, and expect that fix's test to fail.
# Needs Go, Python 3 and git. Run from anywhere:  sh acceptance/mutation-check.sh
set -u
ROOT=$(cd "$(dirname "$0")/.." && pwd)
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
export GOFLAGS=-buildvcs=false
(cd "$ROOT/src" && go build -o "$WORK/gate-alt" -ldflags "-X main.version=9.9.9" .) || exit 2
REPO=$(git -C "$ROOT" rev-parse --show-toplevel) && HEAD=$(git -C "$ROOT" rev-parse HEAD) || exit 2
bad=0
run_tests() { # name, test names, test file; or "sample" for the sample workspace at HEAD; or "unit" for Go tests by name
  if [ "${3:-}" = sample ]; then python3 sample-app/qualify.py "$WORK/gate-$1" "$REPO" "$HEAD"
  elif [ "${3:-}" = unit ]; then (cd "$WORK/src" && go test -count=1 -run "^($2)\$" .)
  else GATE_BIN="$WORK/gate-$1" GATE_BIN_ALT="$WORK/gate-alt" python3 "acceptance/${3:-test_fixes.py}" $2; fi
}
end_tree() { # a process and everything under it
  for child in $(pgrep -P "$1" 2>/dev/null); do end_tree "$child"; done
  kill -KILL "$1" 2>/dev/null
}
end_mutant() { # what a mutant left running: a mutant that deadlocks by design leaves its runner waiting
  for pid in $(pgrep -f "^$WORK/gate-$1( |\$)" 2>/dev/null); do end_tree "$pid"; done
}
mutate() { # name, file, sed expression, test names, test file (test_fixes.py unless given)
  rm -rf "$WORK/src" && cp -r "$ROOT/src" "$WORK/src" && sed -i.bak "$3" "$WORK/src/$2"
  if cmp -s "$WORK/src/$2" "$ROOT/src/$2"; then echo "NOT APPLIED  $1 (the source moved; update this script)"; bad=1; return; fi
  if ! (cd "$WORK/src" && go build -o "$WORK/gate-$1" . 2>"$WORK/build.log"); then echo "NO BUILD     $1"; bad=1; return; fi
  (cd "$ROOT" && run_tests "$1" "$4" "${5:-}" >"$WORK/test.log" 2>&1); passed=$?
  end_mutant "$1"
  if [ "$passed" = 0 ]; then
    echo "NOT CAUGHT   $1"; bad=1
  elif [ "${5:-}" = sample ] && ! grep -q "^FAILED: .*$4" "$WORK/test.log"; then
    echo "NOT CAUGHT   $1 (the sample failed, but not with: $4)"; bad=1
  elif grep -q "^OK (skipped" "$WORK/test.log"; then
    echo "SKIPPED      $1 (cargo is needed for this one)"
  else
    echo "caught       $1"
  fi
}
mutate per-file-key classa.go 's/item.slot = cacheKey("files", check.ID, check.Cmd, item.others, item.extra)/item.slot = cacheKey("files", check.ID, check.Cmd, nil, item.extra)/' Fixes.test_a_changed_policy_file_is_not_answered_with_a_stale_pass
mutate per-file-versions classa.go 's/done, known := readFileRecord(item.slot)/done, known := readFileRecord(item.slot); done.Passed = map[string][]string{}/' Fixes.test_a_queued_job_is_not_refused_because_another_commit_was_checked
mutate environment run.go 's/if ownEnv\[upper\] || !keep\[upper\] {/if ownEnv[upper] \&\& false {/' Fixes.test_steps_do_not_inherit_compiler_settings_unless_declared
mutate check-edits classa.go 's/if changed := differs(); len(changed) > 0 {/if changed := differs(); false \&\& len(changed) > 0 {/' "Fixes.test_a_check_that_edits_a_tracked_file_fails_and_no_check_is_run_twice Fixes.test_a_single_check_that_edits_a_tracked_file_fails"
mutate checks-run-again-to-name-the-editor classa.go 's/^\t\t\t\tedited\[item.check.ID\] = changed$/\t\t\t\tedited[item.check.ID], outcomes[0] = changed, runCheck(src, item, logDir, env)/' Fixes.test_a_check_that_edits_a_tracked_file_fails_and_no_check_is_run_twice
mutate owner-lists config.go 's/case "0", "false", "no", "off":/case "0", "false", "no", "off", "":/' Fixes.test_a_step_list_in_the_commit_is_not_accepted_by_default
mutate stand-in standin.go 's/return crate, !probe || (crate != "" \&\& crate != "___")/return crate, crate != "" \&\& crate != "___" \&\& !probe/' Fixes.test_the_stand_in_refuses_whatever_is_not_a_question
# The three rulings of 5 December 2026.
# The testing marker is what hands the broker back: without it the job still counts as building.
mutate tests-hold-the-broker broker.go 's/^\t\tif writeJSON(testingPath(id), marker) == nil {$/\t\tif false \&\& writeJSON(testingPath(id), marker) == nil {/;s/^\t\t\t_ = writeJSON(testingPath(id), marker)$/\t\t\t_ = marker/' TestsOutsideTheBroker.test_another_repository_builds_while_the_tests_run
mutate tests-may-compile broker.go 's/^\t\tdelete(testEnv, "GATE_LEASE")$/\t\t_ = testEnv/' TestsOutsideTheBroker.test_another_repository_builds_while_the_tests_run
# The test lane gets no lease. The broker also clears every lease once no job is running, which can happen
# while tests run: with the lease kept, that clear alone refuses some compiles and not others, so both go.
mutate tests-may-compile-rust broker.go 's/^\t\tdelete(testEnv, "GATE_LEASE")$/\t\t_ = testEnv/; s/^\t\tclearLeases()$/\t\t_ = 0/' StandInWithRealCargo.test_a_test_step_that_compiles_rust_is_refused test_gate.py
mutate named-target-not-release standin.go 's/if parts\[0\] == "release" || (len(parts) > 1 \&\& parts\[1\] == "release") {/if parts[0] == "release" {/' StandInWithRealCargo.test_a_build_for_a_named_target_goes_through_and_rebuilds_only_what_changed test_gate.py
# The owner's decisions G3 to G6 in DECISIONS.md.
mutate products-checked-by-stamp-only pipeline.go 's/return stamp, !slices.Contains/return stamp, false \&\& !slices.Contains/' ReviewRegressions.test_a_product_changed_with_its_size_time_and_mode_kept_is_not_reused test_review_regressions.py
mutate trim-while-a-job-waits trim.go 's/len(namesIn(p("requests"), ".req.json")) > 0 {/len(namesIn(p("requests"), ".req.json")) < 0 {/' Fixes.test_trim_removes_only_what_is_old_and_never_while_a_job_waits
mutate key-folder-the-gate-can-write receipt.go 's/if f, err := os.CreateTemp(keyDir, ".probe"); err == nil {/if f, err := os.CreateTemp(keyDir, ".probe"); false \&\& err == nil {/' TestAKeyFolderTheGateCanWriteIsNotSignedFrom unit
mutate key-folder-not-enrolled receipt.go 's/return keyDir != "" || exists(enrolledPath())/return exists(enrolledPath())/' TestAKeyFolderTheGateCanWriteIsNotSignedFrom unit
mutate receipt-names-the-rewritten-verdict receipt.go 's/verdict := p("verdicts", str(job, "repo_key"), str(job, "commit"), digest+".json")/verdict := p("verdicts", str(job, "repo_key"), str(job, "commit")+".json")/' SignedReceipts.test_a_receipt_still_verifies_after_another_request_and_a_trim
mutate trim-removes-a-kept-receipts-verdict trim.go 's/older(path) \&\& !named\[filepath.Clean(path)\] \&\&/older(path) \&\&/' SignedReceipts.test_a_receipt_still_verifies_after_another_request_and_a_trim
mutate overlap-is-queued pipeline.go 's/return job != nil \&\& str(job, "repo_key") == rkey/return false \&\& job != nil \&\& str(job, "repo_key") == rkey/' MoreBehaviour.test_a_second_overlapping_run_is_refused_and_names_the_first test_gate.py
mutate rebuild-not-stopped standin.go 's/if why := unaccounted(args); why != "" {/if why := unaccounted(args); false \&\& why != "" {/' StandInWithRealCargo.test_a_rebuild_nothing_accounts_for_is_stopped_before_it_compiles test_gate.py
mutate generated-source-rebuild-not-stopped standin.go 's/if why := unaccounted(args); why != "" {/if why := unaccounted(args); false \&\& why != "" {/' GeneratedSources.test_a_step_that_rewrites_a_source_file_is_stopped_as_an_unexpected_rebuild
mutate rebuild-only-noted broker.go 's/^\t\t\tif surprise != "" {$/\t\t\tif false \&\& surprise != "" {/' RealCargo.test_without_the_stand_in_an_unexpected_rebuild_still_fails_the_step test_gate.py
# Held by a unit test: whether the compiler leaves the metadata file untouched depends on the toolchain and the
# machine (on the hosted Linux runner it does not), so the acceptance test of the same case cannot be the witness everywhere.
mutate same-output-dependency standin.go 's/ok \&\& (!found || when.After(latest)) {/ok \&\& false \&\& (!found || when.After(latest)) {/' TestACrateRecompiledToTheSameBytesStillCountsAsRebuilt unit
mutate manifest-change-refused audit.go 's/name == "Cargo.lock" || name == "Cargo.toml" ||/name == "Cargo.lock" ||/' StandInWithRealCargo.test_a_changed_feature_list_is_not_called_unexpected test_gate.py
mutate failed-compile-keeps-its-mark audit.go 's/^\tif delete(marks, ident); passed {$/\tif passed {/' TestTheAuditLetsTheNextRunThroughAfterAFailureOrASurprise unit
mutate surprise-keeps-the-other-marks audit.go 's/_ = writeJSON(marksPath, M{})/delete(marks, ident); _ = writeJSON(marksPath, marks)/' StandInWithRealCargo.test_a_rebuild_nothing_accounts_for_is_stopped_before_it_compiles test_gate.py
mutate cancel-ignored run.go 's/^\t\t\tif cancelAsked() {$/\t\t\tif false \&\& cancelAsked() {/' CancelByName.test_a_running_job_is_cancelled_by_name_and_the_next_one_runs
mutate no-shared-pool broker.go 's/^\t\tenv\["CARGO_MAKEFLAGS"\] = "--jobserver-auth=" + tokens$/\t\t_ = tokens/' SharedTokenPool.test_two_real_builds_share_one_pool_of_compile_tokens test_gate.py
mutate one-job-at-a-time broker.go 's/^\t\troom, _ = roomForAnother(len(running))$/\t\troom = false/' TheFiveTests.test_5_workspaces_build_together_from_one_pool_and_a_workspace_never_overlaps test_gate.py
mutate same-workspace-overlaps broker.go 's/^\t\tbusy\[held(job)\] = true$/\t\t_ = job/' TheFiveTests.test_5_workspaces_build_together_from_one_pool_and_a_workspace_never_overlaps test_gate.py
mutate changed-output-served pipeline.go 's/return len(want) > 0 \&\& err == nil \&\& reflect.DeepEqual(want, got)/_, _, _, _ = want, got, err, reflect.DeepEqual; return true/' Integrity.test_a_stored_output_that_was_changed_is_rebuilt_not_served
mutate step-may-edit-the-commit broker.go 's/^\t\t\tcase len(edited) > 0:$/\t\t\tcase false \&\& len(edited) > 0:/' Integrity.test_a_build_step_that_changes_the_commits_files_fails
# The consolidation of 5 December 2026: guarantees ported from GPT's and Gemini's gates.
mutate copy-has-no-git commit.go 's/^\tlinkGit(repo, sha, dest, indexFile)$/\t_ = linkGit/' Consolidation.test_the_gates_copy_answers_git_questions_about_the_commit test_gate.py
# The review of the consolidated candidate.
mutate head-may-move broker.go 's/^\t\t\tcase moved != "":$/\t\t\tcase false \&\& moved != "":/' Integrity.test_a_step_that_moves_head_to_another_commit_with_the_same_files_fails
mutate script-builds-another-profile standin.go 's/"target")); why != "" {/"target")); false \&\& why != "" {/' StandInWithRealCargo.test_a_script_cannot_build_another_profile test_gate.py
mutate older-commit-served-from-store pipeline.go 's/str(lastBuilt, fmt.Sprintf("%s:%d", class, n+1)) == k/str(lastBuilt, fmt.Sprintf("%s:%d", class, n+1)) != "never"/' ReportedDefects.test_asking_for_an_older_commit_rebuilds_its_output test_gate.py
mutate identical-request-runs-cargo pipeline.go 's/str(lastBuilt, fmt.Sprintf("%s:%d", class, n+1)) == k/str(lastBuilt, fmt.Sprintf("%s:%d", class, n+1)) == "never"/' ReportedDefects.test_an_identical_request_runs_nothing test_gate.py
# 6 December 2026, found by the sample workspace on Windows: a job is over when its runner has let go.
mutate ci-answers-before-the-runner-lets-go cli.go 's/result != nil \&\& over(id) \&\& /result != nil \&\& /' OverWhenTheRunnerHasLetGo.test_gate_ci_answers_only_when_its_runner_has_let_go
mutate wait-answers-before-the-runner-lets-go cli.go 's/ || (s != "unknown" \&\& !over(id)) {/ {/' OverWhenTheRunnerHasLetGo.test_gate_wait_answers_only_when_the_runner_has_let_go
# 6 December 2026, the gaps listed after item 1: a live runner is never settled as a dead one, and gate ci closes out what a killed run left.
# A build script that names .git/HEAD by path watched nothing in the gate's copy, whose .git was a link file.
mutate copy-git-a-link-file commit.go 's/^\tgitDir := filepath.Join(dest, ".git") \/\/ .*$/\tgitDir := dest + ".gitdir"; defer os.WriteFile(filepath.Join(dest, ".git"), []byte("gitdir: "+gitDir+"\\n"), 0o644)/;s/^\tgitDir := filepath.Join(dest, ".git")$/\tgitDir := dest + ".gitdir"/' RebuildsTheGateCauses.test_a_build_script_naming_dot_git_head_by_path_rebuilds_only_on_a_new_commit
# The same, seen by the sample: tools_g's build script names .git/HEAD literally.
mutate copy-git-a-link-file-sample commit.go 's/^\tgitDir := filepath.Join(dest, ".git") \/\/ .*$/\tgitDir := dest + ".gitdir"; defer os.WriteFile(filepath.Join(dest, ".git"), []byte("gitdir: "+gitDir+"\\n"), 0o644)/;s/^\tgitDir := filepath.Join(dest, ".git")$/\tgitDir := dest + ".gitdir"/' "the cold run did not pass" sample
# D41: the share of the machine is never above 80%, whatever GATE_CORE_SHARE says.
mutate core-share-above-eighty util.go 's/return math.Min(0.8, math.Max(0.05, v))/return math.Min(1.0, math.Max(0.05, v))/' TestTheBudgetIsAShareOfTheCoresAndNothingIsMeasured unit
# D.1: after three cancellations the pool is still whole.
mutate killed-holders-token-kept-thrice broker.go 's/^\treclaimTokens()$//' NativeBuildTools.test_three_cancelled_native_tools_leave_the_pool_whole
# C.1: a variable no step gets is in no key.
mutate every-variable-keyed config.go 's/^\treturn ctx$/\tctx.Env = append(ctx.Env, []any{"all", os.Environ()}); return ctx/' Fixes.test_steps_do_not_inherit_compiler_settings_unless_declared
# C.3: a setup step's key changes with its toolchain.
mutate toolchain-not-in-the-context config.go 's/for _, cmd := range c.Fingerprints {/for _, cmd := range c.Fingerprints[:0] {/' SetupSteps.test_setup_runs_again_when_its_environment_changes test_gate.py
# G.4: a build script watching the tags, with a tag added later.
mutate copy-git-a-link-file-tags commit.go 's/^\tgitDir := filepath.Join(dest, ".git") \/\/ .*$/\tgitDir := dest + ".gitdir"; defer os.WriteFile(filepath.Join(dest, ".git"), []byte("gitdir: "+gitDir+"\\n"), 0o644)/;s/^\tgitDir := filepath.Join(dest, ".git")$/\tgitDir := dest + ".gitdir"/' RebuildsTheGateCauses.test_a_tag_added_later_compiles_nothing
# A clone has .git/refs/tags; a build script that watches it saw nothing in the copy, and ran on every build.
mutate copy-git-without-a-tags-folder commit.go 's/filepath.Join(gitDir, "refs", "tags")} {/filepath.Join(gitDir, "refs")} {/' RebuildsTheGateCauses.test_a_tag_added_later_compiles_nothing
mutate copy-git-without-a-tags-folder-sample commit.go 's/filepath.Join(gitDir, "refs", "tags")} {/filepath.Join(gitDir, "refs")} {/' "the cold run did not pass" sample
# H.2: cancelling a step ends what the step started, not only the step. On Linux two
# things end a child: the group, and the sweep of what was handed to the runner. Both go.
mutate cancel-ends-only-the-step proc_unix.go 's/^func (t \*procTree) close() { endEscapees() }$/func (t *procTree) close() {}/;s/^func (t \*procTree) endAll(c \*exec.Cmd, finished bool) { endGroup(c.Process.Pid) }$/func (t *procTree) endAll(c *exec.Cmd, finished bool) { _ = c.Process.Kill() }/' CancelByName.test_a_running_job_is_cancelled_by_name_and_the_next_one_runs
# Trim judged by write time: a pass in daily use, answered from the store, was removed.
mutate reuse-not-a-use cache.go 's/ \&\& touch(cachePath(k), p("artifacts", k), sumsFile(k))$//' Fixes.test_trim_keeps_what_was_reused_lately_however_old_it_was_written
mutate target-reuse-not-a-use pipeline.go 's/^\t\ttouch(marker) \/\/ .*$//' Fixes.test_trim_keeps_what_was_reused_lately_however_old_it_was_written
# Trim raced admission: it found the gate idle, then removed what a request that arrived meanwhile used.
mutate request-ignores-trim pipeline.go 's/} else if lockHeld(trimLock()) {/} else if false \&\& lockHeld(trimLock()) {/' TestTrimAndARequestNeverRunTogether unit
mutate trim-ignores-requests trim.go 's/+len(namesIn(p("requests"), ".req.json"))//' TestTrimAndARequestNeverRunTogether unit
# A dead runner's process group was killed by number alone; after a restart the number can be anyone's.
mutate group-killed-on-any-boot broker.go 's/pid > 0 \&\& str(state, "boot") == bootID() \&\& groupAlive/pid > 0 \&\& groupAlive/' TestAGroupNumberFromAnotherBootIsNeverKilled unit
mutate group-killed-when-its-number-is-reused broker.go 's/return at == "" || at == str(state, "leader_start")/_ = at; return true/' TestAGroupNumberReusedOnTheSameBootIsNeverKilled unit
mutate exited-leaders-group-left-running broker.go 's/return at == "" || at == str(state, "leader_start")/return at == str(state, "leader_start")/' TestAGroupNumberReusedOnTheSameBootIsNeverKilled unit
# A process that left its step's group (setsid) outlived the step.
mutate escapees-outlive-the-step proc_unix.go 's/^func (t \*procTree) close() { endEscapees() }$/func (t *procTree) close() {}/' TestAProcessThatLeavesItsStepsGroupEndsWithTheStep unit
mutate runner-helpers-ended-too proc_linux.go 's/ \&\& f\[3\] != self\[3\]//' TestAProcessThatLeavesItsStepsGroupEndsWithTheStep unit
# A step got every variable but a few, and only declared ones were keyed.
mutate undeclared-env-passed run.go 's/if ownEnv\[upper\] || !keep\[upper\] {/if ownEnv[upper] {/' Fixes.test_steps_do_not_inherit_compiler_settings_unless_declared
mutate system-env-not-keyed config.go 's/range append(append(\[\]string{}, passEnv...), c.Env...)/range c.Env/' Fixes.test_steps_do_not_inherit_compiler_settings_unless_declared
# A setup step's key held only its command and reads.
mutate setup-key-without-context setup.go 's/return owner + "@" + digestOf(c.context(dir))/return owner/' SetupSteps.test_setup_runs_again_when_its_environment_changes test_gate.py
# Keys held no repository: two repositories with the same files shared passes.
mutate keys-without-repository config.go 's/Env: \[\]\[\]any{}, Repo: c.Repo}/Env: [][]any{}}/' Fixes.test_two_repositories_with_the_same_tree_share_no_result
# Fingerprints ran in the service's own folder, not in the toolchain the step runs.
mutate fingerprint-in-the-services-folder config.go 's/\tc.Dir, c.Env = where, env$/\tc.Env = env/' Fixes.test_a_fingerprint_is_taken_in_the_toolchain_the_step_runs
# A native tool killed with its step kept its token: the pool shrank while other jobs ran.
mutate killed-holders-token-kept broker.go 's/^\treclaimTokens()$//' NativeBuildTools.test_a_cancelled_native_tool_gives_its_token_back
# Each cargo compiled once outside the pool: two jobs ran the pool plus two.
mutate cargo-takes-no-token main.go 's/if isNativeTool(name) || name == "cargo" {/if isNativeTool(name) {/' NativeBuildTools.test_cargo_holds_a_token_for_its_own_compile
# A declared output left in the target by an earlier commit was handed on as this one's.
mutate output-of-an-earlier-commit-stored broker.go 's/return err == nil \&\& info.ModTime().Before(/return err == nil \&\& info == nil \&\& info.ModTime().Before(/' ReuseHoldsTheCommitsOwnBuild.test_an_output_left_by_an_earlier_commit_is_never_handed_on
mutate unchanged-own-product-refused broker.go 's/ \&\& !products()\[productName(path)\]//' ReuseHoldsTheCommitsOwnBuild.test_an_output_left_by_an_earlier_commit_is_never_handed_on
# A queued job was refused once a later commit's checks had moved the check copy on.
mutate queued-job-judged-by-the-copy classa.go 's/repoKey(repo); there \&\& (err != nil/repoKey(repo); (err != nil/' MoreBehaviour.test_a_queued_job_still_runs_after_a_later_commit_is_checked test_gate.py
# G3: an intermediate edited in place, same size and time, was reused.
mutate intermediates-by-stamp-only pipeline.go 's/return stamp, !slices.Contains/return stamp, false \&\& !slices.Contains/' TestAnIntermediateEditedInPlaceVoidsItsStep unit
# G3: a copy beside deps needed only be there, whatever it held.
mutate copy-need-only-be-there pipeline.go 's/now != "a copy Cargo makes" || slices.Contains(digests(copyOf(path)), digests(\[\]string{path})\[0\])/true/' TestAnIntermediateEditedInPlaceVoidsItsStep unit
# G3: the changed product was left for Cargo, which trusts its time and kept it.
mutate changed-product-left-for-cargo pipeline.go 's/^\t\t\t\t_ = os.Remove(path)$/\t\t\t\t_ = path/' RealCargo.test_an_intermediate_edited_in_place_is_never_reused test_gate.py
# G3: the service answered from reuse having checked by stamp only.
mutate service-reuse-by-stamp pipeline.go 's/if content || len(toRun) > 0 || nonce != ""/if true/' RealCargo.test_an_intermediate_edited_in_place_is_never_reused test_gate.py
# G3: sums were kept from one request to the next.
mutate sums-kept-across-requests service.go 's/^\tsums.Range(func(k, _ any) bool { sums.Delete(k); return true })/\t_ = sums.Delete/' RealCargo.test_an_intermediate_edited_in_place_is_never_reused test_gate.py
# G3: the stand-in refused the rebuild of a product the gate removed.
mutate standin-refuses-gate-removal standin.go 's/line.extra != "" \&\& strings.Contains(f, line.crate+line.extra)/false \&\& f != ""/' StandInWithRealCargo.test_an_intermediate_edited_in_place_is_never_reused test_gate.py
# 9 December 2026: a fingerprint was kept past its request, so a tool changed between two requests went unseen.
mutate fingerprint-kept-across-requests service.go 's/^\tfingerprintCache.Range(.*\/\/ and takes fingerprints afresh$/\t_ = 0/' Fixes.test_a_tool_changed_between_two_requests_is_seen_by_the_second
# A tool swapped while the checks ran must not have their passes stored under the old tool's key.
mutate tool-swapped-mid-check-stored classa.go 's/if digestOf(cfg.context(".")) != digestOf(todo\[0\].extra.Context) {/if false {/' Fixes.test_a_tool_changed_while_the_checks_ran_stores_no_pass
mutate tools-not-asked-again-after-checks classa.go 's/^\t\tfingerprintCache.Range(.*\/\/ the tools are asked again$/\t\t_ = 0/' Fixes.test_a_tool_changed_while_the_checks_ran_stores_no_pass
# 9 December 2026: the service keyed with its own environment, not the one steps run with.
mutate service-keys-with-its-own-env service.go 's/environ = either(len(broker) > 0, func() \[\]string { return broker }, os.Environ)/environ = os.Environ/' Fixes.test_a_broker_started_with_other_values_is_not_answered_from_the_services
# ACCEPTANCE J, 9 December 2026: each pass names the gate that made it, and keeps being reused across gates.
mutate pass-names-no-gate cache.go 's/"gate": runtimeDigest(),/"gate": "",/' SignedReceipts.test_a_reused_step_names_the_gate_that_passed_it_after_the_gate_changed
mutate reused-step-named-with-this-gate broker.go 's/str(stored, "job"), str(stored, "gate")/str(stored, "job"), runtimeDigest()/' SignedReceipts.test_a_reused_step_names_the_gate_that_passed_it_after_the_gate_changed
mutate live-runner-read-as-dead broker.go 's/^\t\tif isFile(p("jobs", jobID, "result.json")) || exists(testingPath(jobID)) {$/\t\tif isFile(p("jobs", jobID, "result.json")) {/' AStateFileThatCouldNotBeRemoved.test_a_state_file_left_behind_by_a_live_runner_is_not_a_dead_runner
mutate dying-runner-read-as-handed-back broker.go 's/if isFile(p("jobs", jobID, "result.json")) || exists(testingPath(jobID)) {/if isFile(p("jobs", jobID, "result.json")) || (lockHeld(testsLock(jobID)) \&\& !lockHeld(runLock(jobID))) {/' TestALiveRunnerIsNeverSettledAsADeadOne unit
mutate result-read-before-the-lock broker.go 's/^\t\tstarted, _ := num(state, "started")$/\t\tif isFile(p("jobs", jobID, "result.json")) || exists(testingPath(jobID)) { remove(runningFile(jobID)); continue }\n\t\tstarted, _ := num(state, "started")/;s/^\t\tif isFile(p("jobs", jobID, "result.json")) || exists(testingPath(jobID)) {$/\t\tif false {/' TestARunnerEndingWhileTheBrokerSettlesKeepsItsResult unit
mutate ci-refuses-what-a-killed-run-left cli.go 's/^\talive := settle()$/\talive := runningJobs()/' AfterAKilledRun.test_gate_ci_closes_out_what_a_killed_run_left_and_then_runs
mutate ci-leaves-the-queue-of-a-killed-run cli.go 's/cancelQueued(id, "left in the queue by/_ = (id + "left in the queue by/' AfterAKilledRun.test_gate_ci_closes_out_what_a_killed_run_left_and_then_runs
mutate ids-made-in-one-clock-tick util.go 's/if last := lastStamp.Load(); stamp <= last {/if last := lastStamp.Load(); false \&\& stamp <= last {/' TestIdsSortInTheOrderTheyWereMade unit
# Found on Windows runners: a state file that could not be read for an instant was a job that did not exist.
mutate one-failed-read-is-a-missing-file util.go 's/if settled(func() (err error) { b, err = os.ReadFile(path); return }) != nil {/var err error; if b, err = os.ReadFile(path); err != nil {/' TestOneFailedReadIsNotAMissingFile unit
mutate a-started-job-read-as-unknown cli.go 's/if state\["status"\] == "unknown" \&\& isDir(p("jobs", jobID)) {/if false \&\& isDir(p("jobs", jobID)) {/' TestAStartedJobIsNeverUnknown unit
mutate queue-file-removed-without-a-running-file broker.go 's/^\tif writeJSON(runningFile(jobID), state) != nil {$/\tif writeJSON(runningFile(jobID), state) != nil \&\& false {/' TestAJobIsNeverLeftWithoutAFileThatSaysWhereItIs unit
mutate running-file-removed-without-a-result broker.go 's/^\tif !finishJob(job, result, state\["started"\]) {$/\tif !finishJob(job, result, state["started"]) \&\& false {/' TestAJobIsNeverLeftWithoutAFileThatSaysWhereItIs unit
# Item 2: signed receipts and remembered enrolment.
mutate nonce-not-compared receipt.go 's/{"nonce", text(\([a-z]*\), "nonce"), nonce}/{"nonce", nonce, nonce}/g' SignedReceipts.test_a_job_asked_for_with_a_nonce_gives_a_receipt_that_verifies
mutate receipt-pins-not-compared receipt.go 's/if text(payload, "host") != pin.host {/if false {/' SignedReceipts.test_a_job_asked_for_with_a_nonce_gives_a_receipt_that_verifies
mutate receipt-signature-not-checked receipt.go 's/len(sig) != 64 || !ecdsa.Verify(/len(sig) != 64 || false \&\& !ecdsa.Verify(/' SignedReceipts.test_a_job_asked_for_with_a_nonce_gives_a_receipt_that_verifies
mutate reused-request-gets-no-receipt pipeline.go 's/if len(toRun) == 0 \&\& nonce == "" {/if len(toRun) == 0 {/' SignedReceipts.test_the_same_request_again_still_gets_its_own_receipt
mutate unsigned-when-a-receipt-was-asked broker.go 's/if _, err := signingKey(); err != nil \&\& (enrolled()/if _, err := signingKey(); false \&\& err != nil \&\& (enrolled()/' SignedReceipts.test_without_enrolment_a_result_is_unsigned_and_a_receipt_cannot_be_had
mutate lost-key-falls-back-to-unsigned receipt.go 's/^\tif !enrolled() {$/\tif _, err := loadReceiptKey(); err != nil {/' TestAnEnrolledMachineWithoutItsKeyRefuses unit
mutate claim-in-the-receipts-domain receipt.go 's/key.envelope(publicationSchema, publicationDomain, claim)/key.envelope(publicationSchema, provenanceDomain, claim)/' TestASignedReceiptVerifiesAndEveryChangeIsRefused unit
mutate canonical-bytes-changed receipt.go 's/sort.Strings(keys)/_ = sort.Strings/' TestTheOldSignedVectorsVerifyUnderTheseCanonicalBytes unit
mutate lost-owner-key-turns-signing-off sign.go 's/ \&\& !exists(ownerKeySeen()) {/ {/' TestASignedOwnerListIsRequiredOnceAKeyIsInstalled unit
mutate ci-json-answers-before-the-jobs-end cli.go 's/^\tif !a.flag\["json"\] {\n\t\tprintRun(reply)/X/;s/^\t\tprintRun(reply)$/\t\tprintRun(reply)\n\t}\n\tif a.flag["json"] {\n\t\tprintJSON(reply)/' OneAnswer.test_gate_ci_json_is_one_answer_given_when_every_job_has_ended
mutate refused-list-problems-not-printed service.go 's/^\tout, _ := v.(\[\]string) .*$/\tvar out []string/' OneAnswer.test_plain_gate_ci_says_what_is_wrong_with_a_refused_list
mutate timed-out-request-cannot-be-observed cli.go 's/if exists(p("requests", a.pos\[0\]+".req.json")) {/if false {/' OneAnswer.test_a_request_that_outlasts_its_asker_is_observed_not_asked_again
mutate reuse-decided-before-setup-is-looked-at pipeline.go 's/hit := passed \&\& setupOK/hit := passed/' WhatSetupLeftIsChecked.test_a_removed_setup_output_stops_the_whole_request_being_reused
mutate setup-output-known-by-size-only setup.go 's/found\[rel\] = sha256Hex(raw)/found[rel] = len(raw)/' WhatSetupLeftIsChecked.test_a_setup_output_with_other_content_is_not_what_was_left
mutate checks-reused-without-their-setup classa.go 's/there \&\& (err != nil || !setupIntact(/there \&\& (err != nil \&\& !setupIntact(/' WhatSetupLeftIsChecked.test_a_removed_output_of_the_checks_setup_runs_the_checks_again
# RR-3: caller-bound authority.
mutate lease-not-bound-to-the-callers-tree standin.go 's/^\tcase !inTree(int(root), false):$/\tcase false \&\& !inTree(int(root), false):/' CallerBoundAuthority.test_a_lease_copied_out_of_a_running_step_is_refused
mutate any-step-may-sign standin.go 's/"ops": \[\]string{either(len(step.Signs) > 0, "sign", "compile")}}/"ops": []string{"sign", "compile"}}/' CallerBoundAuthority.test_each_step_may_do_its_own_operation_and_no_other
mutate signer-not-checked-before-it-runs broker.go 's/if got := sha256Hex(raw); err != nil || got != step.Signs\[i+1\] {/if got := sha256Hex(raw); err != nil \&\& got != step.Signs[i+1] {/' CallerBoundAuthority.test_a_signing_program_that_is_not_the_sealed_one_does_not_run
mutate interpreter-not-checked broker.go 's/for i := 0; i+1 < len(step.Signs); i += 2 {/for i := len(step.Signs) - 2; i+1 < len(step.Signs); i += 2 {/' CallerBoundAuthority.test_an_interpreter_that_is_not_the_pinned_one_does_not_run
mutate any-descendant-of-the-signer-may-sign standin.go 's/case op == "sign" \&\& os.Getppid() != int(root):/case false \&\& op == "sign" \&\& os.Getppid() != int(root):/' CallerBoundAuthority.test_each_step_may_do_its_own_operation_and_no_other
mutate signing-step-run-by-a-shell run.go 's/if w := words(cmd); direct \&\& w != nil {/if w := words(cmd); false \&\& direct \&\& w != nil {/' CallerBoundAuthority.test_each_step_may_do_its_own_operation_and_no_other
mutate signing-step-may-be-any-command config.go 's/} else if w == nil || len(w) <= n || w\[n\] != program {/} else if false \&\& w == nil {/' CallerBoundAuthority.test_a_signing_step_is_plain_words_naming_the_sealed_program
mutate interpreter-may-be-unpinned config.go 's/} else if w == nil || len(w) <= n || w\[n\] != program {/} else if w == nil || !strings.Contains(step.Cmd, program) {/' CallerBoundAuthority.test_an_interpreter_that_is_not_pinned_is_refused
mutate ancestry-not-walked standin.go 's/^\t\tpid = parent$/\t\tpid, _ = 0, parent/' TestALeaseIsBoundToItsStepsProcessTreeAndOperation unit
mutate a-job-that-never-ran-is-interrupted broker.go 's/if state\["runner_started"\] == false \&\& !truthy(state\["requeued"\]) \&\& /if false \&\& /' TestAJobWhoseRunnerNeverStartedIsQueuedAgainOnce unit
mutate a-job-that-never-ran-is-queued-for-ever broker.go 's/if state\["runner_started"\] == false \&\& !truthy(state\["requeued"\]) \&\& /if state["runner_started"] == false \&\& /' TestAJobWhoseRunnerNeverStartedIsQueuedAgainOnce unit
# Item 3 of 7 December: what the receipt contract's consumers compare.
mutate receipt-in-the-gates-own-words receipt.go 's/"pass": "SUCCEEDED"/"pass": "pass"/' SignedReceipts.test_a_job_asked_for_with_a_nonce_gives_a_receipt_that_verifies
mutate snapshot-said-unchanged-after-an-edit receipt.go 's/unchanged = unchanged \&\& str(step, "reason") != "edited-the-commit"/unchanged = true/' SignedReceipts.test_a_step_that_edits_the_commit_is_signed_as_having_changed_it
mutate class-a-verdict-not-bound receipt.go 's/"classA": verdict, "classASha256": digest}/"classA": verdict, "classASha256": sha256Hex(nil)}/' SignedReceipts.test_a_job_asked_for_with_a_nonce_gives_a_receipt_that_verifies
# RR-7 (a) and (b): native build tools.
mutate native-tool-without-a-lease native.go 's/^\t\tif why != "" \&\& !cargo {$/\t\tif false \&\& why != "" \&\& !cargo {/' NativeBuildTools.test_a_native_tool_is_refused_outside_a_step_that_may_compile
mutate native-stand-ins-not-first-on-the-path run.go 's/if strings.EqualFold(name, "PATH") \&\& isDir(nativeDir()) {/if false \&\& strings.EqualFold(name, "PATH") \&\& isDir(nativeDir()) {/' NativeBuildTools.test_a_native_tool_is_refused_outside_a_step_that_may_compile
mutate native-tool-not-counted native.go 's/if why == "" \&\& os.Getenv("CARGO_PKG_NAME") == "" \&\& !inTree(int(root), true) {/if false \&\& root == 0 {/' NativeBuildTools.test_native_tools_of_two_jobs_share_the_one_allowance
mutate native-tool-counted-twice native.go 's/if why == "" \&\& os.Getenv("CARGO_PKG_NAME") == "" \&\& !inTree(int(root), true) {/if why == "" \&\& os.Getenv("CARGO_PKG_NAME") == "" \&\& root == root {/' NativeBuildTools.test_native_tools_of_two_jobs_share_the_one_allowance
mutate native-stand-ins-call-each-other native.go 's/ \&\& !isFile(standins) {/ \&\& standins != "" {/' TestNativeStandInsOfTwoHomesDoNotCallEachOther unit
mutate response-files-not-read standin.go 's/^\targs = expanded(args)$/\t_ = expanded/' TestTheStandInReadsResponseFiles unit
# The gate's copy is the commit, and the rebuilds the gate itself causes are expected.
mutate copy-made-sparse commit.go 's/"-c", "core.sparseCheckout=false", //' TestTheCopyIsTheWholeCommitWithItsTagsAndItsGitFilesStayPut unit
mutate copy-without-tags commit.go 's/^\twrite(filepath.Join(gitDir, "packed-refs"), tags)$/\t_ = tags/' TestTheCopyIsTheWholeCommitWithItsTagsAndItsGitFilesStayPut unit
mutate copy-git-files-rewritten commit.go 's/^\t\tif readText(path) != text {$/\t\tif true {/' TestTheCopyIsTheWholeCommitWithItsTagsAndItsGitFilesStayPut unit
mutate untracked-files-survive-a-move commit.go 's|if strings.TrimSpace(readText(filepath.Join(dest, ".git", "HEAD"))) != sha {|if false \&\& strings.TrimSpace(readText(filepath.Join(dest, ".git", "HEAD"))) != sha {|' TestAMoveToAnotherCommitTakesAwayWhatTheCommitDoesNotHave unit
mutate setup-products-above-the-workspace-lost setup.go 's|"-z", "--", ":/")|"-z")|' SetupAboveTheWorkspace.test_what_a_setup_made_above_its_workspace_is_kept
mutate setup-products-not-kept setup.go 's/if err == nil \&\& mark != nil \&\& str(mark, "key") == keys\[n\] {/if false \&\& err == nil \&\& mark != nil \&\& str(mark, "key") == keys[n] {/' SetupSteps.test_setup_reruns_only_when_what_it_reads_changes test_gate.py
mutate submodule-read-as-empty commit.go 's/parts\[1\] == "commit" {/parts[1] == "no-such-type" {/' TestReadsThatTakeInASubmoduleAreRefused unit
mutate new-commit-not-expected broker.go 's/^\t\trewritten = append(rewritten, ".git\/HEAD", "GATE_COMMIT")$/\t\t_ = rewritten/' RebuildsTheGateCauses.test_without_the_stand_in_the_audit_after_the_step_lets_it_through_too
mutate changed-variable-not-read standin.go 's/ || strings.Contains(text, "# env-dep:"+f+"=") {/ {/' RebuildsTheGateCauses.test_a_crate_reading_gate_commit_rebuilds_on_each_commit_and_is_let_through
mutate cargo-scratch-stamped pipeline.go 's/(rel == "tmp" || rel == "cargo-timings")/(rel == "none" || rel == "cargo-timings")/' "did not answer pass" sample
mutate setup-may-change-the-commit classa.go 's/if changed := differs(); len(changed) > 0 ||/if changed := differs(); false \&\& len(changed) > 0 ||/' TheCopyIsTheCommit.test_a_setup_step_that_changes_a_committed_file_fails_class_a
# Reuse only what the target holds for this commit's step.
mutate stored-outputs-reused-from-another-build pipeline.go 's/hit = hit \&\& str(lastBuilt, fmt.Sprintf("%s:%d", class, n+1)) == k \&\& (len(step.Outputs) == 0 ||/hit = hit \&\& (len(step.Outputs) > 0 || str(lastBuilt, fmt.Sprintf("%s:%d", class, n+1)) == k) \&\& (len(step.Outputs) == 0 ||/' ReuseHoldsTheCommitsOwnBuild.test_a_package_of_one_commit_holds_that_commits_binary
mutate any-build-of-the-step-reused pipeline.go 's/hit = hit \&\& str(lastBuilt, fmt.Sprintf("%s:%d", class, n+1)) == k \&\&/hit = hit \&\& truthy(lastBuilt[fmt.Sprintf("%s:%d", class, n+1)]) \&\&/' ReuseHoldsTheCommitsOwnBuild.test_a_class_b_record_is_replaced_when_another_commit_builds
mutate tests-blind-to-build-commands pipeline.go 's/^\t\t\textra.Builds = digestOf(builds)$/\t\t\t_ = builds/' ReuseHoldsTheCommitsOwnBuild.test_tests_run_again_when_the_steps_that_build_what_they_test_change
mutate rewritten-output-keeps-its-record broker.go 's/^\t\t\t\t\t\t\t\tdelete(last, other.Name)$/\t\t\t\t\t\t\t\t_ = v/' ReuseHoldsTheCommitsOwnBuild.test_a_step_that_rewrites_another_steps_output_takes_away_its_record
mutate stored-output-mode-ignored pipeline.go 's/value, hash = ":"+info.Mode().String(), true/value, hash = "", true/' TestAStoredOutputThatLostItsModeIsNotReused unit
mutate output-links-dropped broker.go 's/^\t\t\t\terr = os.Symlink(link, target)$/\t\t\t\terr = copyFile(path, target+link[:0])/' TestLinksInAStoredOutputStayLinks unit
mutate per-file-check-skipped-after-setup classa.go 's/^\t\t\t\titem.todo = append(item.todo, pair\[0\])$/\t\t\t\t_ = pair/' WhatSetupLeftIsChecked.test_a_per_file_check_runs_on_every_file_again_when_its_setup_runs_again
mutate verdict-read-at-completion receipt.go 's|^\tdigest := str(job, "class_a_sha256")$|\tdigest := sha256Hex([]byte(readText(p("verdicts", str(job, "repo_key"), str(job, "commit")+".json"))))|' SignedReceipts.test_a_receipt_names_the_class_a_verdict_its_job_was_admitted_on
mutate receipt-signed-without-its-tree receipt.go 's/^\t\treturn fmt.Errorf("the commit.s tree cannot be read: %v", err)$/\t\t_ = err/' TestAReceiptIsNotSignedWithoutItsTreeOrItsVerdict unit
mutate receipt-signed-without-its-verdict receipt.go 's/err != nil || digest == "" || sha256Hex(raw) != digest {/false \&\& (err != nil || digest == "" || sha256Hex(raw) != digest) {/' TestAReceiptIsNotSignedWithoutItsTreeOrItsVerdict unit
mutate cancelled-job-still-started broker.go 's/^\t} else if !remove(path) {$/\t} else if remove(path) \&\& false {/' TestAJobCancelledAsItIsChosenIsNotStarted unit
mutate second-request-refused-during-class-a service.go 's/^\t\tlock.Lock()$/\t\tif !lock.TryLock() { return M{"status": "busy"} }/' WaitingNotRefusing.test_a_request_made_while_another_is_in_class_a_waits_and_queues
mutate empty-pool-on-a-budget-of-one broker.go 's/s.pool.fresh(max(budgetNow()-1, 1))/s.pool.fresh(budgetNow()-1)/' NativeBuildTools.test_a_native_tool_runs_on_a_budget_of_one
mutate unqueued-job-given-an-id pipeline.go 's/return either(err == nil, id, ""), err/_ = err; return id, nil/' TestAJobThatCannotBeQueuedIsNotGivenAnID unit
mutate dead-test-runner-settled-only-with-room broker.go 's/^\ttestsRunning() \/\/ settles/\t\/\/ settles/' TestADeadTestRunnerIsSettledWhileTheMachineIsFull unit
mutate renamed-by-a-rebuilt-dependency-refused standin.go 's/^\t\tlast = since$/\t\tlast = time.Now()/' TestTheStandInAccountsForARebuildOrRefusesIt unit
mutate late-audit-ignores-the-stand-in audit.go 's/^\t\tif !judged\[pkg\] {$/\t\tif true || !judged[pkg] {/' RebuildsTheGateCauses.test_a_build_script_added_to_a_dependency_is_let_through
mutate setup-steps-not-policy-checked config.go 's/^\tcase "setup":$/\tcase "setup-never":/' TestOnlyTheReleaseProfileIsBuilt unit
mutate cargo-global-flags-unread config.go 's/^\t} else if strings.HasPrefix(words\[1\], "-") {$/\t} else if false \&\& strings.HasPrefix(words[1], "-") {/' TestOnlyTheReleaseProfileIsBuilt unit
mutate step-sets-its-own-target config.go 's/"CARGO_TARGET_DIR", "CARGO_BUILD_", "CARGO_PROFILE", "CARGO_HOME", "RUSTUP_TOOLCHAIN"/"NONE"/' TestOnlyTheReleaseProfileIsBuilt unit
mutate stand-in-reads-the-steps-target standin.go 's/^\tout := readCompileLine(args).outDir$/\tout, target := readCompileLine(args).outDir, os.Getenv("CARGO_TARGET_DIR")/' TestTheStandInHoldsEveryCompileToTheReleaseProfileAndTheGatesTarget unit
# The sample workspace: a gate that rewrites every file of its copy, and says so, makes cargo rebuild every crate.
mutate sample-rebuilds-every-crate commit.go 's/^\trewritten, known = copyDiffers(repo, sha, dest, indexFile, false)$/\trewritten, known = copyDiffers(repo, sha, dest, indexFile, false); _ = os.Remove(indexFile); known = false/' "rebuilt more than the edit affects" sample
mutate recovery-discards-state broker.go 's/if finishJob(state, M{"status": "interrupted", "steps": \[\]M{}, "reason": reason}, state\["started"\]) {/if finishJob(state, M{"status": "interrupted", "steps": []M{}, "reason": reason}, state["started"]) || true {/' TestRecoveryRetainsStateUntilResultIsWritten unit
mutate runner-leftovers-not-ended broker.go 's/^\t\t\tendGroup(pid)$/\t\t\t_ = pid/' OwnershipAndRecovery.test_a_killed_runner_is_cleaned_up_and_the_next_job_runs test_gate.py
# G10: the owner key governs only the owner lists there are.
mutate owner-key-turns-commit-lists-off config.go 's/ownerOnly() || exists(signedOnce) ||/ownerOnly() || exists(ownerKeyPath()) || exists(signedOnce) ||/' TestTheOwnerKeyGovernsOwnerListsAndLeavesGateJsonToTheRest unit
mutate signed-list-removed-falls-back config.go 's/ownerOnly() || exists(signedOnce) ||/ownerOnly() || false ||/' TestTheOwnerKeyGovernsOwnerListsAndLeavesGateJsonToTheRest unit
mutate missing-named-key-falls-back config.go 's/|| (key != "" \&\& !isFile(key)) {/|| (key == "never") {/' ReviewRegressions.test_configured_owner_key_prevents_unsigned_commit_fallback test_review_regressions.py
# G12: a second job for a busy workspace queues.
mutate second-commit-refused pipeline.go 's/ \&\& str(job, "to") == to \&\& str(job, "commit") == sha$/ \&\& str(job, "to") == to/' MoreBehaviour.test_a_second_job_for_a_busy_workspace_queues_and_runs_after_the_first test_gate.py
# orthic #31: a check, workspace or step may name its systems.
mutate other-system-kept config.go 's/^\treturn !mine$/\treturn false/' TestAStepListLeavesOutWhatIsForAnotherSystem unit
mutate any-systems-taken config.go 's/^\tif given \&\& (!ok || len(names) == 0) {$/\tif false \&\& given {/' TestAStepListLeavesOutWhatIsForAnotherSystem unit
# rustright#5: Cargo's copies of what is in deps are Cargo's.
mutate removed-product-path-unmatched-on-windows audit.go 's/, strings.ReplaceAll(name, "\\\\", "\/"))/, name)/' TestAuditNamesOnlyTheRebuildsNothingAccountsFor unit
mutate unhashed-example-read-as-copy pipeline.go 's/either(deps || len(from) > 0, append(from, ""), nil)/append(from, "")/' TestAnExampleCargoDidNotHashIsAProductNotACopy unit
mutate example-copy-of-any-example pipeline.go 's/ \&\& n\[:len(n)-17\]+name\[len(n):\] == base//'
mutate example-copy-of-another-kind pipeline.go 's/n\[:len(n)-17\]+name\[len(n):\] == base/n[:len(n)-17] == stem/' TestAnExampleCargoDidNotHashIsAProductNotACopy unit
mutate cargo-copies-stamped pipeline.go 's/if from := copyOf(path); from != nil {/if from := copyOf(path); false \&\& from != nil {/' StandInWithRealCargo.test_a_warm_repeat_compiles_nothing_after_cargo_copies_an_example_again test_gate.py
mutate cargo-copies-stamped-sample pipeline.go 's/if from := copyOf(path); from != nil {/if from := copyOf(path); false \&\& from != nil {/' "the identical second run did not answer pass" sample
mutate cargo-links-unread pipeline.go 's/if "link to "+link == stamp {/if "link to "+link != stamp {/' TestALinkCargoMakesBesideDepsKeepsTheTargetIntact unit
mutate swiftpm-not-stood-in native.go 's/, "swift", "swiftc"}/}/' NativeBuildTools.test_swiftpm_is_a_native_build_tool_too
mutate one-product-voids-every-step pipeline.go 's/all, changed = all || str(owners, rel) == "", /all, changed = true, /' EachStepItsOwn.test_a_changed_product_reruns_only_the_step_that_made_it
mutate package-commands-key-the-tests pipeline.go 's/for _, class := range classes\[:2\] {/for _, class := range classes[:3] {/' EachStepItsOwn.test_a_package_command_changed_does_not_rerun_the_tests
mutate a-steps-reads-ignored pipeline.go 's/return either(len(s.Reads) > 0, s.Reads, ws.Reads)/return either(false, s.Reads, ws.Reads)/' EachStepItsOwn.test_a_file_one_step_does_not_read_does_not_rerun_it
mutate tests-not-keyed-on-what-built-them pipeline.go 's/if class == "test" \&\& !slices.Contains(reads, path) {/if false \&\& !slices.Contains(reads, path) {/' EachStepItsOwn.test_a_file_one_step_does_not_read_does_not_rerun_it
# coderight job 01796761994642236000-61ee92: a restart deleted a waiting request.
mutate startup-drops-waiting-requests service.go 's/^\tpruneRequests(time.Hour)$/\tpruneRequests(0)/' MoreBehaviour.test_a_request_waiting_when_the_service_restarts_is_still_answered test_gate.py
# Doctests compile inside rustdoc: it is held to the lease like the compiler.
mutate rustdoc-not-behind-standin broker.go 's/^\t\tenv\["RUSTC_WRAPPER"\], env\["RUSTDOC"\] = wrapper, wrapper$/\t\tenv["RUSTC_WRAPPER"] = wrapper/' StandInWithRealCargo.test_a_doctest_compiles_only_where_compiling_is_allowed test_gate.py
mutate rustdoc-needs-no-lease standin.go 's/compile \&\& !leased() {$/compile \&\& false {/' StandInWithRealCargo.test_a_doctest_compiles_only_where_compiling_is_allowed test_gate.py
# Cargo's own reports and notes in the target are not products (G3).
mutate timings-report-stamped pipeline.go 's/(rel == "tmp" || rel == "cargo-timings")/(rel == "tmp")/' StandInWithRealCargo.test_a_timings_report_written_by_the_tests_does_not_rerun_the_build test_gate.py
mutate compiler-note-stamped pipeline.go 's/ || rel == ".rustc_info.json"))/))/' StandInWithRealCargo.test_clippy_as_the_last_compile_step_does_not_rerun_the_build test_gate.py
mutate windows-reasons-unread audit.go 's|strings.ReplaceAll(reason, "\\\\", "/")|reason|' TestAuditNamesOnlyTheRebuildsNothingAccountsFor unit
# SSOT D10: a reused step names the job that passed it, for admission to follow.
mutate reused-step-names-no-job receipt.go 's/^\t\t\tsteps\[len(steps)-1\].(M)\["passedIn"\], steps\[len(steps)-1\].(M)\["passedBy"\] = in, /\t\t\t_, steps[len(steps)-1].(M)["passedBy"] = in, /' SignedReceipts.test_a_receipt_names_the_job_that_passed_each_step_it_reused
# Workspaces that name one target folder share it, each recording only what its own steps wrote.
mutate shared-folder-ignored pipeline.go 's/return either(w.Target == "", p("builds", rkey, "target", w.ID), p("builds", rkey, "shared", w.Target))/return p("builds", rkey, "target", w.ID)/' SharedBuildFolder.test_the_second_workspace_compiles_only_its_own_crate
mutate shared-records-one-file pipeline.go 's/either(w.Target == "", "", "."+w.ID)/""/' SharedBuildFolder.test_the_second_workspace_compiles_only_its_own_crate
mutate shared-record-takes-others-files broker.go 's/case pre != nil \&\& reflect.DeepEqual(pre\[rel\], v) \&\& before\[rel\] == nil:/case false \&\& reflect.DeepEqual(pre[rel], v):/' SharedBuildFolder.test_a_build_in_one_workspace_never_voids_another
mutate shared-folder-not-held broker.go 's/^\tfor !held.acquire() {$/\tfor false {/' SharedBuildFolder.test_workspaces_that_share_a_folder_build_in_it_one_at_a_time
mutate shared-folder-trimmed-while-in-use trim.go 's/func(r string) bool { return !older(r) })/func(r string) bool { return r == \"\" })/' SharedBuildFolder.test_trim_keeps_a_shared_folder_while_any_workspace_that_shares_it_builds_there
mutate shared-folder-any-toolchain pipeline.go 's/return ws.Target != "" \&\& o.Target == ws.Target \&\& !reflect.DeepEqual/return false \&\& !reflect.DeepEqual/' SharedBuildFolder.test_workspaces_whose_toolchains_differ_may_not_share_a_folder
mutate shared-crate-changed-linked pipeline.go 's/record != marker \&\& len(theirs) > 0 {/false \&\& len(theirs) > 0 {/' SharedBuildFolder.test_a_shared_crate_that_is_changed_is_refused_never_linked
mutate shared-folder-name-unchecked config.go 's/(badPath(t) || filepath.Base(t) != t)/false/' SharedBuildFolder.test_a_folder_name_that_is_a_path_is_refused
[ "$bad" = 0 ] && echo "every fix and ruling is held by its test" || { echo "PROBLEM: see above"; exit 1; }
