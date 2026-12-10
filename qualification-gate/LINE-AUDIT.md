# Line audit of the gate (`DECISIONS.md` G7)

Written 8 December 2026, at `e976010`; line numbers are at that commit. The cap
is 7,100 production lines (`TestScopeSize` in `src/scope_test.go`), counting every
line of every `src/*.go` that is not a test, comments and blank lines included.
Production is **7,086** lines after Class A went back to running once (`29be8e3`).

Rule applied: trim dead code and duplication, never working behaviour or a
safeguard, and do not game the count. Reformatting, joining lines, dropping
comments that carry information or shortening names are not counted as savings.

**9 December: the SAFE cuts S1 to S15 and the Windows PID-reuse fix (4b, low
case) are made; see section 6.** Line numbers below are still those of `e976010`.
The SAFE cuts were to be made when lines were needed, with the tests named. The JUDGEMENT cuts change something
visible and need the owner's say or a test or mutation change. The three pieces of
work in section 4 are costed only, not built.

**Summary.** No wholly dead function. 55 SAFE lines (duplicates, a redundant
branch, single-use wrappers with fixed arguments, a stale comment), 26 more by
judgement. RR-7 (c) costs about 12 to 60 lines, the Windows PID-reuse fix about 18
to 30, the item 3 glue 0 to about 3. The low and middle cases fit within the cap
on the SAFE cuts alone (the middle one exactly, after the `signs` pin); the high
case does not, even with every JUDGEMENT cut.
RR-7 (c) waits for measurement (R2.2, `DECISIONS.md` R1).

## 1. Files

| File | Lines | What it does |
|---|---:|---|
| cli.go | 853 | `gate` command: arg parsing, request/reply with the service, printing, status/wait/cancel/ci/doctor/standin/verdict-path/_inspect, dispatch |
| broker.go | 726 | Job execution in the runner (execute, runSteps), output storing, outcome/finishJob, runner lifecycle, settle/requeue, scheduler, broker loop |
| classa.go | 649 | Class A: check slots, fnmatch, planning (whole/per-file), classAPassed, check batching, running checks, edit detection |
| config.go | 556 | Step-list types, parsing/validation, digest, fingerprints/context, owner-only, cargoPolicy, resolveConfig |
| standin.go | 554 | gate-rustc stand-in, leases and caller-bound authorisation, Cargo config block/unblock, rebuild accounting, refusal logs |
| receipt.go | 429 | Canonical JSON, receipt key/enrolment, signing (provenance + publication claim), offline verify, enrol/verify-receipt |
| util.go | 392 | Home paths, ids, atomic JSON files, settled retries, log tail, core budget/memory admission, heartbeat, JSON helpers |
| pipeline.go | 367 | Workspace planning with validated reuse, target/output evidence, overlap holder, enqueue, Class A verdict write, pipelineRun |
| commit.go | 359 | Everything asked of git: toplevel/HEAD/rev, repoKey, object ids, ls-tree, gate-owned copy sync/diff/identity/linkGit |
| audit.go | 319 | Sync journal, cargo log parsing, unexpected-rebuild audit and alert log |
| run.go | 245 | Step environment scrub, refusal witness, runLogged (the one place a step ends), capture |
| proc_windows.go | 226 | Windows: procOf (Toolhelp32), Job Object ownership, shell, spawnDetached, OsLock |
| service.go | 185 | Gate service: request loop, per-repo lock, dispatchRequest |
| native.go | 128 | RR-7 native tool stand-ins: refusal, one token for the outermost tool, install |
| proc_unix.go | 117 | POSIX: procOf (/proc or ps), process groups, spawnDetached, flock OsLock |
| cache.go | 107 | Cache keys, pass records, whyMissed |
| setup.go | 94 | Setup steps: output evidence, intact check, cached run |
| sign.go | 92 | Owner step-list signature check |
| tokens_unix.go | 86 | Jobserver FIFO pool, takeToken |
| trim.go | 85 | `gate trim` |
| tokens_windows.go | 78 | Named-semaphore pool, takeToken |
| mem_darwin.go | 45 | memoryMB via sysctl/vm_stat |
| mem_linux.go | 32 | memoryMB via /proc/meminfo |
| lock.go | 30 | dirOf, lockHeld, acquireSoon |
| main.go | 26 | Entry: gate / gate-rustc / native tool by argv[0] |
| mem_windows.go | 26 | memoryMB via GlobalMemoryStatusEx |
| mem_other.go | 5 | memoryMB stub |

Dead-function scan: every top-level func/type/var/const in production was counted across
production + test sources; none is referenced only by its own definition. So there is no
wholly dead function; the savings below are duplicates, redundant branches, single-use
wrappers with fixed arguments, and one stale comment.

## 2. Cut candidates

Mutation column: "none" means no `mutation-check.sh` sed expression targets that text
(checked against every `mutate` line in `acceptance/mutation-check.sh`). Unit = `src/*_test.go`, F/G/R = acceptance
`test_fixes.py` / `test_gate.py` / `test_review_regressions.py`.

### SAFE (dead or duplicate; behaviour unchanged)

| # | Where | What | Evidence it is safe | Freed | Tests | Mutation |
|---|---|---|---|---:|---|---|
| S1 | config.go:200, 235-239 | `isList` and the `\|\| isList(rawOut)` term | `truthy` (util.go:370-384) has no `[]any` case, so it returns true for any `[]any`; `isList(v)` true implies `truthy(v)` true. Only caller is config.go:200 (grep) | 5 | unit TestConfigReportsEveryProblem, TestConfigDefaults; F Integrity.* (outputs) | none |
| S2 | commit.go:17-20 (+60,69,194,307); config.go:110-113 (+526,531,534,543,549) | `GitError` and `NoConfig` error types | grep: never type-asserted or `errors.As`'d anywhere (prod or tests); only `*ConfigError` is asserted (broker.go:145, pipeline.go:268, units_test.go:56). Replace with `fmt.Errorf(...)` / pass `err` through; `Error()` strings identical | 8 | unit TestOwnerListsOnlyUnlessSwitchedOff, TestASignedOwnerListIsRequiredOnceAKeyIsInstalled, TestALostOwnerKeyNeverTurnsTheCheckOff, TestIdsComeFromGitAndAMissingPathIsAbsent; F test_a_step_list_in_the_commit_is_not_accepted_by_default | none (commit.go mutations hit 315/319 only, config.go 222/462 only) |
| S3 | standin.go:230-236, import `bytes` (19) | `tomlString` re-implements `encodeJSON` (util.go:133-140) | Same encoder with SetEscapeHTML(false); encodeJSON's SetIndent has no effect on a bare string; both trimmed. Body becomes `return strings.TrimSpace(string(encodeJSON(s)))`; `bytes` only used at 231 | 7 | unit TestCargoConfigIsEditedOnlyWhereItIsSafe; G test_blocking_works_through_cargo_config_alone_and_can_be_undone | none |
| S4 | standin.go:294-305 | setBlocking's MkdirAll + WriteFile(tmp) + Rename | Exactly `writeBytes` (util.go:145-158): MkdirAll of the dir, 0o644 temp, rename (plus `settled` retry on Windows and temp cleanup on error). 12 lines -> 5 | 7 | G test_blocking_works_through_cargo_config_alone_and_can_be_undone | none |
| S5 | standin.go:545-552 | `lastLines` slices by hand | `lastN` (cli.go:136-141) does the same slice. Becomes 2-line body: `return len(lines), lastN(lines, last)` | 4 | G (status) `unexpected rebuilds recorded: 1` (test_gate.py:1402) | none |
| S6 | standin.go:313 | `os.MkdirAll(p("leases"))` in newLease | The next line's `writeJSON` -> `writeBytes` already does `MkdirAll(filepath.Dir(path))` | 1 | unit TestTheLeaseCarriesWhatMayRebuildAndRefusalsAreReadOnce, TestALeaseIsBoundToItsStepsProcessTreeAndOperation | none |
| S7 | standin.go:164-173 and native.go:60-69, import `os/exec` (native.go:11) | Two copies of "run the real program with our stdio, pass its exit code through" | Identical code; only the error prefix differs (`gate-rustc:` vs `gate: <name>:`), kept as a label argument to one `passThrough(label, prog, args)` in standin.go. `defer give()` in nativeMain still runs after the tool exits. 20 lines -> 2 calls + 14-line helper; native.go drops `os/exec` | 5 | F test_the_stand_in_refuses_whatever_is_not_a_question, NativeBuildTools.* (both); unit TestTheStandInTreatsOnlyQuestionsAsQuestions | none (native.go mutations are at 43 and 51; standin.go at 154/159 stay untouched) |
| S8 | util.go:257-267 | `envNumber`, single caller `coreShare` with fixed args ("GATE_CORE_SHARE", 0.8) | grep: one caller (util.go:266). Inline the ParseFloat with default 0.8 into coreShare; same clamp. Scope test still sees the `"GATE_CORE_SHARE"` literal | 4 | unit TestTheBudgetIsAShareOfTheCoresAndNothingIsMeasured, TestJobsAreEightyPercentOfTheCores | none |
| S9 | util.go:317 | `cores := cpuCount()` local used once | Inline into the map literal | 1 | unit TestTheBudgetIsAShareOfTheCoresAndNothingIsMeasured | none |
| S10 | util.go:221-253 | `tail(path, lines, maxBytes)` whose only caller is `logTail` with fixed 30, 64000 | grep `tail(`: only util.go:253. Rename to logTail, constants inline, delete the wrapper line and its blank | 2 | unit TestAFailureReportLeavesOutCargoBookkeeping | none |
| S11 | run.go:221-226 | `captureShell`, single caller config.go:430 | One-line wrapper over `capture(shellCommand(cmd), timeout)`. Keep its return-value sentence by adding it to capture's comment (+1). `Process.Kill()` count in run.go (scope test) unchanged | 5 | G test_declared_toolchain_and_environment_are_in_the_key | none |
| S12 | lock.go:3-9 | `dirOf` = `filepath.Dir` | Callers only proc_unix.go:97, proc_windows.go:205. Use `filepath.Dir` there (+1 import line each); lock.go's import block collapses to `import "time"` (-3) and loses dirOf + blank (-2) | 3 | unit TestABusyServiceIsNotReadAsDown, TestAJobIsOverOnlyWhenItsRunnerHasLetGo (any OsLock use); Windows CI build | none |
| S13 | broker.go:122 | `// execute runs one job's commands in order. Called inside the runner.` | Stale duplicate: sits on `testingPath`; `execute` has its real doc at 126-127 | 1 | - | none |
| S14 | blueprint.go:184-187 | (obsolete: blueprint.go left the gate on 9 December 2026) cleanAt's `gitRun(... "rev-parse", "HEAD")` + TrimSpace | Same as `headOf` (commit.go:89, trims). `if head, err := headOf(dir); err != nil \|\| head != sha` | 1 | G Consolidation.test_blueprint_reads_the_gates_copy_when_the_folder_has_unsaved_edits and the other two blueprint tests | none (blueprint.go mutations at 127/135/271) |
| S15 | config.go:412-418, 434-437 | Anonymous struct `{at time.Time; value string}` written out twice | Name it once (`fingerprintEntry`); 11 lines -> 10 | 1 | G test_declared_toolchain_and_environment_are_in_the_key | none |

**SAFE total: 55 lines.**

### JUDGEMENT (changes something visible, or needs a test/mutation edit)

| # | Where | What | Why JUDGEMENT | Freed | Tests / mutation |
|---|---|---|---|---:|---|
| J1 | config.go:338-341 | `parseSteps(item["b"])` is parsed twice (once into `ignored` just to count) | Parse once before the literal and reuse. Same problems, but B's problems would then be listed before reads/timeout/setup problems: order of the `bad-config` list changes | 2 | unit TestClassAAndClassBAreNotOptional, TestConfigReportsEveryProblem |
| J2 | cli.go:295-309 and 534-546 | `cmdRun` and `cmdCI` parse the same five options, `--to` and `--timeout` separately | A shared helper saves ~6, but cmdCI today exits 2 silently on a bad `--to`/`--timeout` while cmdRun prints why; unifying changes cmdCI's stderr | 6 | F OneAnswer.*, AfterAKilledRun.*; no mutation targets lines 295-309/534-546 (cli.go mutations are at 352, 402, 461, 562, 564, 587-588, 614) |
| J3 | standin.go:47-54 and native.go:76-90 | Two separate parent-PID walks (`inTree`, `underNativeTool`) | One `ancestors()` walker saves ~3 and is where 4b would go, but mutation `ancestry-not-walked` seds standin.go:48 text `pid, hops = parentOf(pid), hops+1 {`; it must be re-pointed | 3 | unit TestALeaseIsBoundToItsStepsProcessTreeAndOperation; F NativeBuildTools.*; mutations `ancestry-not-walked`, `lease-not-bound-to-the-callers-tree`, `native-tool-counted-twice`, `native-tool-not-counted` |
| J4 | pipeline.go:164-170 | `outputSums` wrapper over `fileEvidence(root, true)` | Inlining saves ~3 but rewrites pipeline.go:188, the exact text mutation `changed-output-served` seds | 3 | F Integrity.test_a_stored_output_that_was_changed_is_rebuilt_not_served |
| J5 | util.go:288-291 | `checkSlots()` = `budgetNow()` | Its comment carries a ruling ("no fixed reserve"), and units_test.go:121 calls it; removing needs a test edit | 4 | unit TestTheBudgetIsAShareOfTheCoresAndNothingIsMeasured |
| J6 | cli.go:662-668 and 727-733 | doctor and `standin status` print the stand-in path and block state separately | A shared printer saves ~3 but the two texts differ today ("not installed (gate standin install)" vs "not installed") | 3 | G doctor/standin output assertions |
| J7 | service.go:133-137 | Startup loop removing every request | `pruneRequests(0)` does the same in one line but with `os.Remove` instead of the Windows-retrying `remove()` | 3 | - |
| J8 | commit.go:199-205 | Three-way branch in objectIDs | Can be two-way (-2) only by changing what a one-field `missing`-less line yields | 2 | unit TestIdsComeFromGitAndAMissingPathIsAbsent |

JUDGEMENT total if all taken: 26.

### Not candidates (checked, recorded so nobody tries them)

- broker.go `settle` and `testsRunning` both do "if step_pid group alive, endGroup": merging is blocked by `TestScopeOnlyTheTimeCapStopsAStep` (expects exactly 2 `endGroup(` in broker.go).
- classa.go:284 `gitRun(... sha+"^{tree}")` duplicates `treeOf`, but saves 0 lines and line 288 (`strings.TrimSpace(tree)`) is mutation `blueprint-outlives-its-configuration`'s target text.
- pipeline.go:77 `fmt.Sprintf("%s:%d", class, n+1)` duplicates `stepName` (163): 0 lines, worth doing for consistency only.
- dispatchJob's two finishJob+remove blocks: a closure costs as many lines as it saves.
- tokens_windows.go / mem_windows.go re-open kernel32 instead of using proc_windows.go's `k32`: 0-1 lines.
- 0-line fixes (stale or misplaced comments, an unused parameter): classa.go:254-256 (classAPassed's doc sits above blueprintItem), config.go:476-477 (resolveConfig's doc sits above cargoPolicy), run.go:118-127 (runLogged's doc is separated from runLogged by `cancelFile`), proc_windows.go:21 (says `parentOf`, function is `procOf`), cache.go:9-13 (says schema 3; check/files/blueprint/setup/test keys use 4, cache.go:35-37), `procTree.endAll`'s `finished` parameter is unused on both platforms.

## 3. SAFE total

**55 lines** (S1-S15). With all JUDGEMENT items too: 81.

## 4. Costings (not implemented)

### 4a. RR-7(c) finer native scheduling: **low ~12, high ~60**

Today: native.go:51-58, the outermost native tool takes one token (`takeToken(CARGO_MAKEFLAGS)`), nested tools and tools under cargo take none.

- Low (~12): pass the shared jobserver on for make-family builds. In nativeMain, give `cmake` (and whatever make/ninja it starts) `MAKEFLAGS=-j <CARGO_MAKEFLAGS auth>` in the child env (MAKEFLAGS is otherwise dropped, run.go `dropEnv`), so make/ninja (1.13+) draw extra tokens from the pool and the tool's own token is the implicit one. native.go ~8, plus an env parameter on the S7 `passThrough` helper ~2-4. Nested clang already takes none (`underNativeTool`).
- High (~60): tools that are not jobserver clients take k tokens and are told k. tokens_unix.go: `takeTokens(flags, k)`, first read blocking, the rest non-blocking on a dup'd O_NONBLOCK fd, one give-back for all (~15). tokens_windows.go: `WaitForSingleObject(h, 0)` loop and `ReleaseSemaphore(h, k)` (~12). native.go: k = min(GATE_JOBS, what was free), inject `xcodebuild -jobs k`, `gradle --max-workers=k`, `msbuild -m:k`, `cmake --build --parallel k`, leaving a user's own flag alone or refusing it like cargoPolicy does (~20), wiring + comments (~10). Per R2.2 (10) and R3 (2) this waits for measurement.

### 4b. Windows PID-reuse fix: **pick creation-time ordering in `procOf`; low ~18, high ~30**

Recommended: in proc_windows.go `procOf`, after finding pid's entry, read the creation time of pid and of its ParentProcessID (`OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION=0x1000)` + `syscall.GetProcessTimes`, both already in Go's `syscall`) and return parent 0 when the parent cannot be opened or was created after the child (its PID was reused). Helper `created(pid) (int64, bool)` ~12 + check in procOf ~6 = **~18**, all in proc_windows.go. It fixes both walks at once (`inTree` and `underNativeTool` both go through `procOf`/`parentOf`), changes no signature, and fails closed (a broken chain ends the walk: refusal / a token taken, never a false "inside"). It is no stricter than today in practice: an exited parent is already absent from the snapshot and ends the walk.
- High (~30): also bind the root's identity, since the lease's `root` PID can itself be reused between steps/after the root exits: record `root_created` when the step starts (broker.go runSteps onStart +1), compare it in `liveLease` (standin.go +3), a Unix `created` from `/proc/<pid>/stat` field 22 or `ps -o lstart` (+8; Unix needs no ordering check since orphans are re-parented).
- Not chosen, IsProcessInJob with a named job: answers only "is the asker in the step's job" (fixes `inTree`, not `underNativeTool`, which needs ancestor names and would still need the creation-time check), needs named Job Objects (name passed through `ownTree`/`newJob`, which is the test seam in proc_windows_test.go), and a same-user process can open a named job and assign itself. ~25-35 lines on top of the ~18 above.

### 4c. Item 3 glue: **low 0, high ~3**

- Stage names: the shadow consumer at `bcb050c89` compares the claim's `command` with the retained `to` (RECEIPTS.md cross-check: "Matches"). The old words (`clippy`, `test`, `build`, `check`, `doc`) have no 1:1 map from `b`/`build`/`package`, and R2.2 says "no old-style receipt is made up from a new job". 0.
- One job per request vs per command, per-job `contractJobNonce`: both "Matches" in the cross-check (consumer side). 0.
- Class A path: fixed on the producer side (`9aeb601`, G4); the one remaining change (path check ending `/<commit>/<classASha256>.json`) is RightKit's. 0.
- Non-success endings: the gate already signs all five; the consumer does not read them yet. 0.
- Per-output digests: RECEIPTS.md as read does **not** list these as open (outputs are validated by SHA-256 sums at reuse, and each step signs its `inputs` key only). If the owner wants them signed: add `"outputs": readJSON(sumsFile(str(step, "key")))` to the step object in receipt.go:255 (canonical() already handles `M` of strings; nil gives `null`) ~1-3 lines plus an acceptance assertion. Payload grows, verifiers unaffected (they hash whatever payload is signed).
- HANDOFF item 3 is gated on the owner's strip-down audit of `@rightkit/release`, whose "what the old gate does that the Go gate does not" list is not available; anything on it is uncosted here.

## 5. Does the SAFE total cover it?

Room before cuts: 7,100 - 7,086 = 14. The `signs` pin of 8 December (13 lines,
`config.go` and `broker.go`; see `HANDOFF.md`) took 13 of them: production is
7,099, leaving **1**. After the SAFE cuts: 1 + 55 = **56**.

| Case | 4a | 4b | 4c | Need | Left (56 - need) |
|---|---:|---:|---:|---:|---:|
| Low | 12 | 18 | 0 | 30 | +26 |
| Mid (4a jobserver pass-through + k tokens on one platform ~35, 4b ~18, 4c 3) | 35 | 18 | 3 | 56 | 0 |
| High | 60 | 30 | 3 | 93 | **-37** |

With every JUDGEMENT cut too (56 + 26 = 82): the high case is still 11 over. So
the low case fits on the SAFE cuts alone and the middle case exactly; the full
high case (finer scheduling for all native tools on both platforms, plus binding
the step's root process) does not, even with the JUDGEMENT cuts. The cap is not
raised (G7), so the high case would need about 11 to 37 more lines found, or a
smaller RR-7 (c) once measurement says what it must do.

## 6. Done on 9 December 2026

On the orchestrator's instruction of 9 December ("Make the safe cuts from
LINE-AUDIT.md, then the Windows PID-reuse fix, within the 7,100 cap"):

- S1 to S15, as listed, behaviour unchanged: 7,099 to **7,043** lines (56; the table
  counted 55). Two details differ from the
  table. S2's `errors.New` would cost an import line, so the message goes
  through `fmt.Errorf("%s", msg)`. S10 also uses `lastN` for the last 30 lines.
- 4b, low case: `olderParent` and `started` in `proc_windows.go`. A parent id
  from the snapshot is followed only if that process still runs and was
  started before the child, by creation time (`OpenProcess` with
  `PROCESS_QUERY_LIMITED_INFORMATION`, `GetProcessTimes`). Otherwise the walk
  ends, which fails closed. The stale comment at proc_windows.go:21 is
  corrected. Test `TestAParentIdTakenByALaterProcessIsNotFollowed`
  (Windows): a process started later, and one that has ended, are not taken
  as the parent; the real parent still is. The mutation check runs on Linux
  only, so this Windows-only code is held by the Windows test job, not by a
  mutation. +23 lines: **7,066**, leaving 34.
- Not from this audit: G10's owner key governing owner lists only (`config.go`,
  `resolveConfig`), with its two safeguards kept (a repository once under the
  key does not fall back; a named key that is missing refuses `gate.json`):
  +7 lines, **7,073**, leaving 27.
- Not from this audit, 9 December, the orchestrator's second message:
  - orthic #31, `"systems"` on a check, a workspace or a step (`config.go`,
    `otherSystem`): +27 lines. Costed against the other way, one step list
    per machine: about 10 lines to pick `gate.<system>.json` before
    `gate.json`. That is cheaper, but each app would then keep two or three
    lists that drift apart, and a crate shared by both machines would be
    written twice. The field was chosen.
  - G12, a second commit for a busy workspace queues (`pipeline.go`,
    `holder`): +1.
  - Saved: the workspace loop no longer reads `b` twice to see whether it is
    empty (-1).
  - Production Go is **7,100**, at the cap. RR-7 (c), the high case of 4b and
    anything else now need lines found first (section 2, JUDGEMENT), or a
    decision from the owner.
- 10 December: on Windows and macOS an example's program has no hashed
  build beside it, and was read as a copy that matched nothing, so every
  identical repeat voided the step that built it (first seen on CI's Windows
  sample). `copyOf` now counts a file in `examples` as a copy only of the file of the
  same name with Cargo's hash in it (a check build's hashed `.d` and `.rmeta`
  beside an unhashed program are not its original): 0 net lines. Production Go stays **7,100**.
- 10 December: the audit matched Cargo's reason for a rebuild, with its
  backslashes made slashes, against the gate's own note of what it removed,
  which on Windows kept its backslashes; a product the gate removed (G3)
  never accounted for its rebuild there. Both sides are now made slashes on
  the same line: 0 net lines.
- rustright#5, 9 December: Cargo's copies (beside `deps`, in `examples`) are
  checked only to be there (`pipeline.go`, `fileStamp`): +5 lines. Found from
  the JUDGEMENT list:
  - J7: the gate service's startup loop is `pruneRequests(0)`, and
    `pruneRequests` now uses the Windows-retrying `remove` (-3).
  - J5: `checkSlots` is gone. `takeSlot` uses `budgetNow()`, and the ruling it
    carried (no fixed reserve) moved to `takeSlot`'s comment (-3 net). Its
    unit assertion `checkSlots() != budgetNow()` went with it, since the limit
    is now `budgetNow()` by construction.
  - Production Go is **7,099**. Not built: comparing each copy with the
    hashed original it came from (G3 at full strength for top-level copies),
    about 15 lines. It needs J2 (6), J3 (3) and J4 (3) as well, and that is
    still short.
- The one-hour hang on the Mac (coderight job `01796761994642236000-61ee92`),
  9 December: a started service deleted every request it found, a waiting one
  included, so its asker waited out its whole time-out and `gate status`
  said unknown. Now it removes only requests older than an hour, and answers
  the rest (`service.go`, `serve`): +1 line, a comment. Test
  `MoreBehaviour.test_a_request_waiting_when_the_service_restarts_is_still_answered`,
  mutation `startup-drops-waiting-requests`. Production Go is **7,100**, at
  the cap.
- Not built: the high case of 4b (binding the lease's root by creation time),
  RR-7 (c) (waits for measurement), the JUDGEMENT cuts.
- rustright#2 also asked for `serve` and `broker` to fail fast when macOS holds
  `open()` on an external volume. That is not built. A watchdog on the home costs
  about 8 lines, but it would not cover the repositories, which are on the same
  volume, and no hosted runner can reproduce the hold to test it. The grant is an
  install step instead (`INSTALL.md`, Phase 2 step 8).
- 9 December, two stand-in defects, each with a unit test that failed first and
  a mutation:
  - Two gate homes' native stand-ins on one PATH started each other without
    end: `realTool` skipped only its own file. It now skips any folder beside a
    gate's `gate-rustc` (`native.go`): +1 (the comment; the test sits in the
    existing condition). Test `TestNativeStandInsOfTwoHomesDoNotCallEachOther`,
    mutation `native-stand-ins-call-each-other`.
  - A compiler line in a response file (`@file`) was not read, so the
    release-only rule and the rebuild audit saw no output folder and no
    dependencies (`standin.go`, `expanded`): +13. Test
    `TestTheStandInReadsResponseFiles`, mutation `response-files-not-read`.
  - Found from the JUDGEMENT list: J3, one parent walk (`inTree`, with
    `native`) in place of `inTree` and `underNativeTool`, `parentOf` gone; the
    four mutations on them re-pointed (-11 net). J8, `objectIDs` (-3).
  - Production Go is **7,100**. Of the JUDGEMENT list, J2 (6), J4 (3) and J6 (3)
    are left (J1 went with the `b` change above).
- 9 December, later: the batch that took the graph adapter out of the gate
  (-354) and fixed what the review found was 12 lines over the cap. The cap was
  not raised (G7: audit first). Cuts, no behaviour dropped:
  - J2: `gate run` and `gate ci` read their options in one place (`runArgs`),
    and doctor prints git and cargo with one loop (-11). `gate ci` now says
    why it refuses a bad `--to` or `--timeout`, as `gate run` does.
  - Three functions with one caller each, written where they are called:
    `lastBuiltFile` (`pipeline.go`), `blockText` (`standin.go`) and
    `commitExists` (`commit.go`, used in `broker.go`) (-14).
  - Checked and not taken: `ownerPath` (a unit test calls it), `stepName`
    (four mutations name its text), `giveSlot` (only by packing three
    statements onto one line), the broker's three fail-and-continue blocks
    (one shape moves the sealed-signer check ahead of the marker
    invalidation, which changes what a refused step leaves), J4 and J6 (as
    above).
  - Production Go is **7,098**. J4 (3) and J6 (3) are left.
- 10 December: a dead runner's step is now ended by its process group number
  only while that group is still the step's. On the same boot the number is
  free again once the group has ended, and a new process can lead a group under
  it. The gate records the leader's start time (from `ps`) with the number; a
  live leader with another start time is someone else's, and is left alone.
  Once the leader has exited, what it left in its group is still ended. +8
  (`stepGroup`, `leaderStart`, broker.go). Test
  `TestAGroupNumberReusedOnTheSameBootIsNeverKilled`; mutations
  `group-killed-when-its-number-is-reused` and `exited-leaders-group-left-running`.
  `ps` gives the start time to the second, so a reuse inside the same second is
  not told apart.
  - Paid for by J4: `outputSums` turned a read error into nil for its two
    callers, which now read `fileEvidence` and its error themselves (-7). The
    mutation `changed-output-served` is re-pointed to the new line.
  - Production Go is **7,099**. J6 (3) is left.
- 10 December, later: what a setup step makes is kept when the copy moves to a
  commit that leaves the setup's inputs alone, wherever in the copy the setup
  made it. Before, only what it made inside the workspace folder was recorded.
  A Tauri app's setup, run in `hub/src-tauri`, writes `../dist`. That was
  removed on the move while the setup still answered cached, and the build
  then failed. `untracked` now lists the whole copy, named from the workspace
  folder (+1, a comment line). Test
  `SetupAboveTheWorkspace.test_what_a_setup_made_above_its_workspace_is_kept`;
  mutation `setup-products-above-the-workspace-lost`.
  - Paid for by `refuseRebuild` (`standin.go`), which had one caller and is
    now written there (-4).
  - Production Go is **7,096**. J6 (3) is left.
- 10 December, later: a Class A pass is stored only if the tools its key names
  are the same after the checks as before them. Fingerprints were taken once,
  before the checks, so a tool swapped while they ran had its pass stored under
  the old tool's key. The gate now asks every fingerprint command again after
  the checks and, if any answer changed, stores no pass and reports why (+4,
  `classARun`). Test `Fixes.test_a_tool_changed_while_the_checks_ran_stores_no_pass`;
  mutations `tool-swapped-mid-check-stored` and `tools-not-asked-again-after-checks`.
  - Paid for by the fingerprint cache, now a `sync.Map` as the file-hash cache
    already is, in place of a map and its own mutex (-10). The mutation
    `fingerprint-kept-across-requests` is re-pointed to the new line.
  - Production Go is **7,090**. J6 (3) is left.
- 10 December, later: workspaces that name one target folder share it. Each
  workspace had its own Cargo target folder, so separate Cargo workspaces of
  one repository compiled the same registry packages once each. A workspace
  may now name a folder with `"target"`. Jobs in a shared folder build one at
  a time; each workspace records only what its own steps wrote, so a build of
  one never voids another; trim keeps the folder while any sharer uses it (+34:
  `folder` and `record`, the name check, the snapshot and filter in
  `runSteps`, the folder lock, trim). Tests `SharedBuildFolder` (six cases);
  mutations `shared-folder-ignored`, `shared-records-one-file`,
  `shared-record-takes-others-files`, `shared-folder-not-held`,
  `shared-folder-trimmed-while-in-use`, `shared-folder-name-unchecked`.
  - Paid for by three counters and locks written with the standard library's
    own types: the Class A slot count is an `atomic.Int64` and `giveSlot` is
    gone (-14); the per-repository request locks are a `sync.Map` (-7); and
    `auditAlerts`, with one caller, is written there (-2). Plus 1 comment line.
  - Production Go is **7,100**. J6 (3) is left.
- 10 December, the shared folder's three conditions.
  - Workspaces whose toolchain fingerprints differ may not share a folder:
    a request for either is refused before anything is built (+5). Test
    `SharedBuildFolder.test_workspaces_whose_toolchains_differ_may_not_share_a_folder`,
    with the same two in their own folders building; mutation
    `shared-folder-any-toolchain`.
  - A file another workspace built in the folder that is gone or changed:
    a job is refused, naming that workspace to build first. It never links
    the file, and no two workspaces rebuild it back and forth (+6). The
    folder is now held before the job plans, not after, so no job reads a
    record while another builds there (0). Tests
    `SharedBuildFolder.test_a_shared_crate_that_is_removed_is_refused_until_its_builder_rebuilds_it`
    and `..._that_is_changed_is_refused_never_linked`; mutation
    `shared-crate-changed-linked`.
  - Setup `outputs`: the message names the workspace folder for a setup step (0).
  - Paid for by: the two loops over a step's files in `runSteps` made one
    (-2); `stepName`, with one caller, written there, and its four mutations
    re-pointed (-1); four empty-map defaults written with `either` (-8).
  - Production Go is **7,100**.
