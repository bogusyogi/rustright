# Cross-check of the gate branches (11 December 2026)

The owner lifted the rule against reading the other branches on 10 December
("You can absorb what you need to improve your own gate or raise conflicts.
[...] I will THEN run a blind consolidation with a neutral model"). This file
says what was read, what was taken, what was decided, and what is left for the
consolidation. Branches, all from the common start `58fb676`:

| Branch | Commits since | What it is |
|---|---:|---|
| `qualification/claude` (this) | 160 | The lab, the race, the app standard, cross-folder reuse, the three commands, the pinned standard check |
| `qualification/gemini` | 41 | Forked from this branch at `c562f5c`; a Go end-to-end harness in place of the Python suite; six fail-closed fixes from GPT; benchmarks on the Dell; an audit of other repositories |
| `qualification/gpt` | 128 | Many fail-closed fixes with a witness test for each; an independent compiler laboratory (`gate-lab/`); marks itself "NOT QUALIFIED" |
| `main` | 79 | Its own line of fixes: keys that name the repository, setup keyed on toolchain and environment, products checked by content, a Tauri sample app |

## 1. This branch and Gemini's, brought together

From this commit the gate's source is Gemini's (`00bbfb1`), with what the
owner's answers and the agreed rows put on it. The rows, as put to the owner:

| # | Question | This branch | Gemini | Built |
|---|---|---|---|---|
| 1 | A rebuild nothing accounts for | Stop the build and log (D15) | Log; the build goes on | Gemini's (owner) |
| 2 | The third command | `gate ci --to ci`, one process | `gate run --to ci`, through the service | Both, one `ciDispatch` |
| 3 | The second command's name | `--to package` | `--to compile` | Either (owner) |
| 4 | Tests | Python acceptance, mutations, lab, race | Go end-to-end | Go (owner); Python until each case is ported |
| 5 | Where a miss is noted | A comment on a rustright issue, by the gate | A file; a separate filer | The issue (owner) |
| 6 | The standard check | `floor.json` pins the program and its SHA-256; the list only names it | An environment variable names a check; no-op commands refused | This branch's |
| 7 | Step lists held on the machine | Removed | An optional unsigned override | Removed |
| 8 | Which workflow CI starts | `"ci"` in the commit's `gate.json` | An environment variable, default `ci.yml` | `gate.json`, the name held to Gemini's pattern |
| 9 | What CI is told | The commit | The request, the commit, its tree | Gemini's |
| 10 | Steps over 60 minutes | No check (the cap was 3 hours) | Refused unless an environment variable names the commit | Refused, with no override |
| 11 | A setup step's output, before reuse | Folders by size, time and mode; files by content | Everything by content | This branch's, with Gemini's fail-closed checks |

Also from this branch, already taken by Gemini in `00bbfb1`: every core in the
cloud; a private repository refused CI; Cargo's lock taken as a reader.

**What this branch's tests say of the result.** The 144 Python acceptance
cases were run against the merged gate. 139 passed. The five that did not:
three held the stop of row 1 (removed: Gemini's Go test
`TestCargoWarmReuseLeafEditUnexpectedRebuildAndNoRemoteBypass` holds the new
behaviour); one read a warning about the old broker, which is deleted (G9);
one read the old input of row 9. Gemini's Go tests (unit and end-to-end) pass.

**Before the merge, the other way.** GPT's witness tests, as Gemini carries
them, were run against this branch as it stood: seven failed. A chmod-only
commit changed no key; a failed tool probe keyed steps; a probe's children
outlived its timeout; an unreadable lane or queue counted as idle; a marker
without an identity freed its lane; a failed replacement lost the stored
outputs; a missing declared setup output passed. Those were real faults in
this branch, and their fixes came from GPT.

## 2. What GPT's branch and `main` have that the merged gate does not

Not ported. Each is a candidate for the consolidation, with the witness on its
own branch. Read from commit subjects and the code they name; not run here.

| From | What | Why it matters |
|---|---|---|
| `main` | Every key names its repository | Two repositories with the same files share a pass today. GPT has a witness for the same fault ("Reproduce cross-repository Class A pass reuse") |
| `main` | Every product a reused step relies on is checked by content before reuse | A product swapped for one of the same size and time is reused today |
| `main` | Class A stores no pass if a tool its key names changed while the checks ran | A toolchain update during a run |
| `main` | On Windows a step starts suspended and runs once its Job Object owns it | A child started before ownership escapes |
| `main` | Workspaces that name one target folder share it | Another answer to what `seed()` does here by copying; the two should be raced |
| `main` | A token whose holder was killed goes back to the pool | Lost compile places after a crash |
| `main` | A sample Tauri 2 app qualified through the gate | A more real fixture than the qualification app |
| GPT | A runner is bound to its broker attempt; an active claim is required before a runner starts; the runner lock is held during settlement | Races between broker and runner |
| GPT | Scope shrinkage and replay of an interrupted request are refused; cancellation by run id | The one-door run as one durable thing |
| GPT | Target evidence that is unreadable or not a regular file is refused | Fail closed |
| GPT | An independent compiler laboratory (strace on Linux) | Evidence that does not come from the gate's own counters |
| GPT | Shared-target and dependency-reuse measurements against native Cargo | Bears on the cache question |

## 3. Left open for the owner or the consolidation

- **The line cap.** Rev 5 keeps G7's 7,100. The gate is 7,321 lines after
  the fixes to the Dell review of 11 December and its test allows 7,450,
  raised on purpose with the reason beside it. The owner told this branch
  the cap does not apply to it; Gemini held 7,100 for the merge to `main`
  before those fixes existed. One number is needed (`CROSS-REPO.md`, Q7).
- **Rev 5 and row 1 disagree.** Rev 5 says D15 "still stops an unexpected
  cache miss". The owner's row 1 lets the build go on. Rev 5 needs the
  amendment before it is accepted as written.
- **Section 2** above: which of those the one gate takes.
- **The two mutations that were taken out, answered by Gemini's review.**
  `cargo-copies-stamped-sample`: not a fault of the gate. The sample's step
  list lost the redundant `cargo build --examples` in its tests, so the
  sample no longer makes Cargo copy an example again; the guard itself is
  held by `TestStandInAWarmRepeatCompilesNothingAfterCargoCopiesAnExampleAgain`
  and its mutation `cargo-copies-stamped`. `new-commit-not-expected`: a real
  fault, finding 3 below; the mutation is back and is caught.
- **Gemini's review of `b7fa939` (rustright#15, 11 December): three blocking
  findings, all fixed.** Each has a test and mutations that hold it
  (`src/review_b7fa939_test.go`, and the tests named).
  1. *A commit could run a command with the gate's own environment.* The
     ref a step list names for CI was held only to having no space, and a
     command that was to run without a shell was given to one when it was
     not plain words; `"ref": "a\"b;whoami"` ran `whoami` with `GH_TOKEN`
     in reach. Now the ref is a branch name (`^[A-Za-z0-9._/][A-Za-z0-9._/-]*$`,
     no `..`), `"ci"` takes no key but `workflow` and `ref`, and a command
     to run without a shell that is not plain words is not run at all (exit
     127). The last also covers the standard check and signing steps.
  2. *Row 11 was not what was built.* A setup folder's files were still
     read byte by byte, folders named as Cargo's own (`deps`, `tmp`,
     `build`) were left out of it, and an unreadable file was passed over.
     `setupOutputs` now has its own walk: a declared file by content and
     mode; a folder by the size, time and mode of everything in it, nothing
     left out and nothing opened; a link by where it points; anything else
     (a pipe), or a folder that cannot be walked, has no evidence.
  3. *The audit noted a rebuild that keeps happening only every other
     time.* After a rebuild it noted, it wiped its marks, a leftover from
     when a noted rebuild stopped the build, so the next run was a "first
     pass". A step that passed is now always the next run's comparison.
     This is why `new-commit-not-expected` had looked uncaught: the test
     looked only at the third commit. It now looks at every commit.

  Also from the review: a floor program whose bytes change after it is
  pinned fails Class A with exit 126 before it runs (a case added to
  `TestFloorRunsAsPinnedAndAChangedProgramFailsClassA`); a changed pin is
  given as why a stored pass was not used; the dispatch record carries the
  ref and is kept by it. From the Dell: the lab, the race and the chain
  measurement set an empty `RUSTC_WRAPPER`, Cargo's own "no wrapper", so
  plain Cargo is plain on a machine where `gate standin block` is in force;
  the qualification app's pinned toolchain names `rustfmt` and `clippy`;
  and `TestCoreTestsOutsideBrokerCancelAndTrim` has eight seconds where it
  had three. Issues #6 to #14 on this repository were opened by this
  branch's own tests before the merge kept Gemini's guard; they are closed
  as noise.
- **Two faults in the plain answer of the merged gate, fixed 11 December.**
  `gate ci` said "Class A: 0 checks, 0 cached, 0 ran, 0 failed" above the
  check it had run (`cli.go` read the counts as a map; inside `gate ci` they
  are still the `ClassACounts` value). And after `--to ci` neither `gate ci`
  nor `gate run` said whether CI was started or refused. Both now say it
  ("CI: dispatched  <workflow>", or "CI: refused" with the reason); the
  `--json` answers were right and are unchanged. Fourteen lines of `cli.go`,
  each held by a test and a mutation. These and the review's fixes above are
  the only changes to the gate's source since `b7fa939`.
- **One pass, behind a per-workspace switch (11 December).** The owner's
  ruling of 10 December ("1,2 as recommended"), built after the review's
  blocking findings were fixed: `"one_pass": true` on a workspace, nine
  lines of gate source (`config.go`, `broker.go`, `pipeline.go`), an
  end-to-end test with real Cargo and clippy
  (`TestStandInOnePassLintsWhileItCompiles`), three mutations, rule S8 in
  the standard, S7 in the standard's check for a clippy step beside it, and
  the race run a second time with the switch on. It is a separate commit
  after `86b063a`, so the second look at the review's fixes does not have
  to read it. The kache race is the one thing still parked.
- **Green on Windows and macOS after the review's fixes (11 December).** CI
  run 48662060973 at `86b063a`, started by `gate ci . --to ci` after Class A,
  the compile and every test had passed on the cloud machine: on each system
  the gate's own Class A (`go run ./selfcheck`), its compile and all its
  tests through the gate, the lab (12 seeds, no findings) and the race with
  `gate-standard` pinned as the floor all passed, and the Linux job caught
  its sample of the mutations. All 157 mutations were caught on the cloud
  machine at the same source. The race's times are in
  `QUALIFICATION-CLAUDE.md` (run 48655379652, the same gate source): the
  gate is faster than plain Cargo on every request on both systems.
- **CI asks for one Windows machine and one Mac (11 December).** The
  workflow had five jobs a system. On run 48640115112 GitHub placed one of
  the five Mac jobs and cancelled the other four after fifteen minutes
  ("not acquired by Runner", "capacity constraints" on macOS arm64), as on
  the run before. It is now one job a system that does the parts in turn
  (the gate's own Class A, compile and tests through the gate; the sample;
  the lab; the standard's tests; the race), each part reported even if an
  earlier one failed, and one Linux job for a sample of the mutations. The
  build-chain measurement job is out of the workflow: its numbers are in
  `QUALIFICATION-CLAUDE.md`.
  That same run is where the ported tests first met Windows: 145 of the
  149 end-to-end tests passed there (791 s), and the four that failed were
  the test's own writing of a signing step (a Windows path with doubled
  backslashes, which a shell takes and the gate's reading of plain words
  rightly does not). The gate was right; the test is fixed. On macOS the
  whole suite passed inside the gate's build step.
- **The acceptance tests are Go (11 December).** `acceptance/test_gate.py`,
  `test_fixes.py` and `test_review_regressions.py` are ported whole and
  deleted: every case that held on the merged gate passes in Go against
  it, on real Cargo where it did before (the three tests of the stop that
  row 1 replaced were removed with it). There are now 80 unit tests in
  `src` and 149 end-to-end tests in `src/e2e`, and every one of the 148
  mutations (`src/selfcheck/mutations.json`) names a Go test. One command runs the tests: `go test -count=1 -timeout 45m ./...`
  in `src` (about six minutes on a two-core cloud machine). Where each
  class went, in `src/e2e/`:

  | Python class | Go file |
  |---|---|
  | `test_review_regressions.py` | `regressions_test.go` |
  | `TheStandardCheckFloor`, `TheCommitsStepList` (of `test_gate.py`) | `floor_test.go` |
  | `OneAnswer`, `WaitingNotRefusing` | `answers_test.go` |
  | `EachStepItsOwn` | `steps_test.go` |
  | `Integrity` | `integrity_test.go` |
  | `LoopCauses` | `loops_test.go` |
  | `WhatSetupLeftIsChecked`, `TheCopyIsTheCommit` | `setup_test.go` |
  | `AfterAKilledRun`, two cases of `TestsOutsideTheBroker` | `killed_test.go` |
  | `OverWhenTheRunnerHasLetGo`, `AStateFileThatCouldNotBeRemoved` | `letgo_test.go` |
  | last case of `TestsOutsideTheBroker`, `CancelByName`, `AStepThatNeverEnds` | `outside_test.go` |
  | `Fixes` | `fixes_test.go` |
  | `CallerBoundAuthority` | `authority_test.go` |
  | `NativeBuildTools` | `native_test.go` |
  | `CompiledOnceForTheMachine` | `once_test.go` |
  | `ReuseHoldsTheCommitsOwnBuild`, `RebuildsTheGateCauses` | `reuse_test.go` |
  | `TheFiveTests` (of `test_gate.py`) | `five_test.go` |
  | `MoreBehaviour` (of `test_gate.py`) | `more_test.go` |
  | `ReportedDefects`, `PerFileChecks`, `SetupSteps` (of `test_gate.py`) | `defects_test.go` |
  | `OwnershipAndRecovery`, `RealCargo` (of `test_gate.py`) | `recovery_test.go` |
  | `StandInWithRealCargo`, `HundredCrates` (of `test_gate.py`) | `standin_test.go` |
  | `Consolidation`, `SharedTokenPool` (of `test_gate.py`) | `consolidation_test.go` |
  | `TheSampleWorkspaces` (of `test_gate.py`) | `sample_test.go` |

  Four cases that Python skipped below three cores (two jobs on a budget of
  two) now run on a two-core cloud machine, where the share is 100%; so do
  the three mutations that could only be seen caught on macOS in CI.

  What changed in the porting, for the review: the test programs are one Go
  helper (`src/e2e/testdata/teststep`) under several names instead of
  Python scripts written into each repository; the Blueprint provider and
  the native tools (cmake, clang, swift) are that helper under those names;
  a "changed tool" for Blueprint is a version file beside the provider, since
  appending to a signed macOS binary stops it running; and where Python
  asserted that `cache-alerts.log` was empty, Go asserts that it and
  `cache-anomalies.jsonl` both are. No assertion was dropped.
- **The app standard's check is Go (11 December).** `standard/check.py` and
  its Python test are replaced by `src/standard` (built as `gate-standard`):
  the same rules, held by Go tests, and the two named the same rules on the
  qualification app and on every repository tried before the Python one was
  deleted. It is what a machine pins as its floor, so an app's machine needs
  no Python for it. The qualification app now names the floor entry in its
  own list, as the standard says an app does, and the race pins the Go
  program for it.
- **This repository's own Class A, the mutations and the sample qualifier
  are Go (11 December).** `src/selfcheck` replaces `checks/class_a.py` and
  `acceptance/mutation-check.sh`: `go run ./selfcheck` is Class A (one
  command on every system; the Windows entry that called `python` is gone),
  and `go run ./selfcheck mutations` breaks each fix and expects its test
  to fail. The 148 sed expressions became exact line replacements in
  `mutations.json`; each was checked to give the same mutated file as its
  sed expression did, on the source where all 148 had just been caught in
  one pass. `src/e2e/qualify_test.go` replaces `sample-app/qualify.py`
  (cold, the same again, six edits, checked against the disk); the one
  mutation that named the sample is caught by it, with the words it must
  fail with.
- **The lab is Go since 11 December** (`src/lab`: `lab.go`, `world.go`,
  `events.go`, with `shim.rs`; `go run ./lab --gate <gate>`). Every one of
  the twenty events ran in the first 24 seeds. Seed 5 found a fault the
  Python lab's seeds had not reached: a declared variable changed on a
  commit the copy had to move to, the gate removed what a setup step had
  left before running it again, and Cargo compiled a crate plain Cargo left
  alone. Fixed in `setup.go` (what a step left goes on a move only when the
  step's inputs differ), with a test and two mutations. The world's
  frontend step is a script for each shell now, named by `systems`, in
  place of a Python script.
- **The review of `9c854ca` on the Dell (11 December, a static read by a
  new model), checked finding by finding against the source.** It was right
  on almost all of it. Each fix has a test that failed first and a
  mutation, except where said.

  | Finding | Checked | What was done |
  |---|---|---|
  | 1.1 Keys do not name the repository | True: a second repository with the same files was given the first's Class A pass | The repository's key is in every key's context (as on `main` and `qualification/gpt`). `TestIdentityASecondRepositoryWithTheSameFilesRunsItsOwnChecks` |
  | 1.2 The toolchain is not in the keys; tool commands asked in the wrong folder | True, and the most serious: a changed compiler or a changed `rust-toolchain.toml` (which no workspace's `reads` named) ran nothing again | The context holds the commit's toolchain file nearest the step's folder and what `rustc -vV` says in a folder that holds that file, with the step's environment. Declared tool commands are asked there too. Two tests |
  | 1.2b A recorded process group is ended by number | True on Linux and macOS | Ended only if recorded on this boot and still led by the process that started then (ported from `main`). `TestADeadRunnersGroupIsEndedOnlyWhileItIsStillTheGatesOwn` |
  | 1.3 Windows: a child can start before the step is in its Job Object | True | Started suspended and resumed once the job owns it (ported from `main`). No test of its own: every Windows step now goes through it in CI |
  | 1.4 `gate trim` can remove a starting job's build folder | True | A job waits for trim's lock before it touches its build folder. `TestIdentityAJobWaitsWhileGateTrimHoldsTheBuildFolders` |
  | 1.5 Per-file records are not marked as used | True | Marked when read. `TestIdentityAPerFileRecordThatIsUsedIsNotTrimmed` |
  | 1.7 The test lane keeps its place if the record cannot be written | True as read; the fix asked for is not made | Giving the place back without the record would leave the job in no lane while its tests run, and another job could take the workspace. Kept, with the reason in the code |
  | 1.9 `gate ci` watches for an interrupt only after Class A | True | Watched from the start; a check it has running is ended with its tree. `TestInterruptGateCIEndsTheCheckItHasRunning` |
  | 1.10 Dead code | True | The `unexpected-rebuild` outcome and `clearLeases` are removed |
  | 2 Five documents contradict the source | All five true | `HANDOFF.md`, `CONTRACT-AUDIT.md`, `INSTALL.md`, `DECISIONS.md` and `QUALIFICATION-CLAUDE.md` amended |

  After these fixes: CI run 48705674670 at `bc616c8` is green on Windows
  and macOS in 12 minutes, and all 170 mutations are caught (157 in one
  pass that was stopped, the last 13 after it; one of the 157 had failed
  for the machine's commit signer being down, and the tests' repositories
  no longer sign).

  Left for the owner to place (`CROSS-REPO.md`): 1.6, admission on measured
  memory, a floor of free disk and a raised open-file limit for builds, as
  the old broker had, before large builds on the Dell and the Mac; 1.8, a
  way to recover from an unreadable test record without deleting it by
  hand; the 180 s Class A budget, recorded and not enforced. Not taken as
  defects: the path a copied registry crate may embed (unproven either
  way), and a whole request refused while one of its workspaces is busy
  (intended).
- **The inefficiencies the owner named on 11 December, and what was done.**
  He asked why a CI run takes an hour, why the tests run one after another,
  whether the comparison with plain Cargo is permanent, and whether
  everything is on its latest version.
  - *The tests ran one at a time for no good reason*: they were ported one
    for one from a Python suite that did. Each already has a folder, a gate
    home and services of its own. They now run at once, as many as the
    machine has cores, except the 32 that measure the machine itself (real
    Cargo with every core, or a count of compiles on a budget set from the
    number of cores). `GATE_E2E_ALONE=1` runs them the old way.
  - *The race is out of CI.* It established that the gate is faster and
    is kept as a tool for ad hoc runs (`go run ./bench`), the Dell at 80%
    among them. Its sides now take each request in turn (`--blocks` for
    the old order); that order was run on Linux and not yet on the runners.
  - *The lab stays*: plain Cargo there is the referee that says what should
    have been compiled, and it runs only when the gate's own source
    changes. On Windows it is halved between two machines.
  - *CI is six machines at once* (tests, lab 1-6 and lab 7-12 on each of
    Windows and macOS; five until 11 December, when the macOS lab on one
    machine was the longest job at 20 to 24 minutes), where it was one machine a system doing everything
    in turn for 45 to 65 minutes. The first green run on that layout,
    48702356674 at `82d7005` (Rust 1.99.1, Go 1.27.5, the tests at once),
    took 18 minutes: Windows tests 14, the two Windows labs 11 and 13,
    macOS tests 7, macOS lab 18.
  - *Versions*: the workflow pins the latest released Go (1.27.5, was
    1.24.4), actions/checkout (v7.0.1) and actions/setup-go (v7.1.0), and
    Rust 1.99.1 (was 1.98.0). The gate has no dependencies. The
    qualification app's six crates are on their newest major versions and
    resolve to the newest release on each run. The cloud machine that asks
    builds with Rust 1.99.1 (uploaded by the owner) and Go 1.24.7 (it
    cannot download 1.27.5, which CI proves).
  - **Rust 1.100.1, the latest, is what CI runs since 11 December; the
    gate reads Cargo 1.100's build layout and the one before it.** How it
    was found: CI run 48700153262 was the first on 1.100.1. Cargo 1.100
    keeps what it compiles in a new layout: each unit under
    `build/<package>/<hash>/{fingerprint,out,run}`, with no `deps` and no
    `.fingerprint` folder. Every job still built and passed, but the gate
    found the registry crates another build folder holds by the old
    layout, so they were compiled again for each workspace (two `TestOnce`
    tests on Windows and macOS; 68 findings in 12 lab seeds on macOS,
    none on 1.99.1). CI went back to 1.99.1 for a day. The change, in
    three places: `seed()` in `broker.go` copies a registry package's
    whole folder `build/<package>` where a folder has no `.fingerprint`;
    `hasCompiled()` reads a folder as Cargo's by its fingerprints in
    either place; `cargoFolder()` in `pipeline.go` knows a profile folder
    by Cargo's lock file where there is no `deps`. Two unit tests and
    five mutations hold the new layout; the old one keeps its own. The
    lab reads both. Checked on the cloud machine on both releases: every
    test, and the lab on 4 seeds of 8 events with no finding (the gate
    from before the change: 16 findings in 2 seeds of 6 on 1.100.1).
    One thing Cargo 1.100 itself changed for the better: two builds of a
    cdylib with different features no longer write one file, so
    CodeRight's step list from before `928dc407` passes on 1.100 where it
    is refused on 1.99; its test holds each. Cargo's changelog says the
    layout "is not a stable interface": a later Cargo may move it again,
    and the two `TestOnce` tests and the lab are what will say so.
- **All 162 mutations caught in one pass** (11 December, on the cloud
  machine, gate source as at `2a384c6`: after one pass and the setup fix).
  `go run ./selfcheck mutations`, exit 0, "every fix and ruling is held by
  its test". Each mutation breaks one fix in a copy of the source and the
  test named for it must fail.
- **No Python is left** (11 December). The race is Go (`src/bench`:
  `bench.go`, `qualapp.go`, the app's sources in `app/`; `go run ./bench
  --gate <gate>`). The Go writer's app was compared with the Python
  writer's at three weights: every source file the same byte for byte, and
  the step list the same but for the frontend's step, which is a script for
  each shell in place of a Python script. The Go race ran end to end on
  Linux (both races, every side). `bench/chain.py` and `bench/profiles.py`
  (one-off measurements, their numbers in `QUALIFICATION-CLAUDE.md`) and
  `sample-app/generate.py` (wrote the committed sample; nothing ran it) are
  removed, not ported: they are in the history up to `1d51d93`. The kache
  measurement behind the gate ran once from that commit (CI run
  48678133060); its step is out of the workflow.
