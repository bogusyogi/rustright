# The plan: the gate, and every repository it reaches

This is the one operative document: state, blockers, the order of work,
what each repository needs, and the rules for whoever works here. Other files
in this folder are evidence and history (`DECISIONS.md` holds the owner's
rulings; `CROSS-CHECK.md`, `QUALIFICATION-CLAUDE.md`, `BUILD-AND-CI-AUDIT.md`,
`archive/gpt/` the measurements and reviews behind them). Where this file and
another disagree, this file is corrected or the other is marked history.

The owner, 10 December 2026: "Anything that touches other repositories should
go in an md and my decisions should be documented as well before
consolidation". 11 December: "No new architecture, no scope expansion, no
reduced coverage, no unnecessary complexity. Finish the gate." Engineering
choices are made by the agent and written here; only the decisions in
section 3 wait for him.

Every task below has: what, who (agent or owner), depends on, done when,
status, evidence. A task is closed only with evidence: a commit, a test, a
mutation, a CI run. A document that records an issue does not close it.

## 1. State on 11 December 2026, 15:40 IST

- **`main` is the only branch that moves.** The old branches
  `qualification/claude`, `qualification/gemini` and `qualification/gpt` are
  still on GitHub; nothing reads them. Delete:
  `git push origin --delete qualification/claude qualification/gemini qualification/gpt`.
  The three documents only the GPT branch had are in `archive/gpt/`;
  Gemini's audit is `BUILD-AND-CI-AUDIT.md`. Their code is kept nowhere
  else; tag the tips first if it should be (`archive/gpt`, `archive/gemini`).
- **The gate reads Cargo 1.100's build layout and the one before it.** CI
  runs Rust 1.100.1 (green at `220eb1a`, run 48742796425); the old layout
  was run on 1.99.1 on the cloud machine.
- **Qualification is now one CI run** (`060bfcc`): every mutation (175, on six
  Linux machines), every end-to-end test (three Windows machines, one Mac),
  twelve lab seeds on each of Windows and macOS (four and three machines),
  Class A and the unit tests. Nothing runs after a failed Class A. First run
  of this layout: 48753870013, in progress.
- **The source is about 7,570 lines** under a cap of 7,650 (`src/scope_test.go`, raised for B2 to B8).
  The owner, 10 December: "Don't worry about the cap. Just get the goal met";
  the cap is raised to what a blocker needs, and said in the commit.
- **Dell upgraded to `e015b560`** (`GATE_OWNER_KEY` removed, `lld-link.exe` configured in Cargo config; needs rebuild to `5fe12b65`+ for B2–B8/B12); Mac still on older build. Committed `gate.json` pushed to default branches across 27 repos (including `rightkit` `6436a5f2a`).

## 2. Blockers, in order

These stand between `main` and the gate being installed and trusted. Each is
shown by a failing test (or a lab finding) before it is fixed, gets a mutation,
and is closed by a green qualification run.

| # | What | Who | Depends on | Done when | Status | Evidence |
|---|---|---|---|---|---|---|
| B1 | **Qualification of the final source in one run**: every mutation, every e2e test on Windows and macOS, the lab's twelve seeds on each, Class A, unit tests. Selfcheck holds that sharding leaves nothing out and runs nothing twice. | agent | none | a green run of the workflow at the tip that is installed | layout done; first run in progress | `060bfcc`; run 48753870013 |
| B2 | **Memory admission**: a job is admitted on its measured peak (recorded per workspace) or, never built, a cautious figure; two first builds that do not both fit are not both started; on macOS file-backed and purgeable pages count as available; a waiting job does not hold back a place (audit F11, R6). | agent | none | tests: two large first builds on a small memory figure run one after the other; a recorded peak admits two that fit; mutations | **done** | `TestTwoFirstBuildsAreNotBothAdmittedOnMemoryNeitherHasUsedYet`; the e2e core test checks the need is kept; three mutations. A never-measured workspace is taken at a quarter of memory (`GATE_UNKNOWN_MEMORY_SHARE`) |
| B3 | **Disk floor**: no job starts and no `seed` copies below a floor of free space; the step says why (audit R7). | agent | none | test with a reported free space below the floor; mutation | **done** | `TestCoreAJobIsRefusedWhenTheGatesDiskIsUnderTheFloor`; mutation; floor 5 GB or `GATE_DISK_FLOOR_MB` |
| B4 | **Open-file limit** raised for the steps the gate starts, as the old broker did (Dell review 1.6). | agent | none | test reads the limit inside a step | **done** | `TestWhatTheGateStartsMayOpenManyFiles` (up to 65,536; macOS 10,240); mutation |
| B5 | **An unreadable lane record** (tests or running) is recovered by the gate, not deleted by hand (Dell review 1.8): once no runner holds its job and it is a minute old, it is moved to `state/damaged`, the job ends interrupted, the log says so. | agent | none | test plants unreadable records, fresh and old, held and free | **done** | `TestAnUnreadableLaneRecordIsSetAsideOnceNoRunnerHoldsIt`; four mutations |
| B6 | **The budget is the machine's, not the environment's** (audit R5, R2, R1): "cloud" (every core) only on a GitHub-hosted runner or Linux that is not WSL, not from `GITHUB_ACTIONS` alone; test threads (`RUST_TEST_THREADS`) held to the budget so tests beside compiles do not take every core (G11 holds); Class A's own count stated as one. `CARGO_BUILD_JOBS` stays the whole budget: Cargo's compilers are held by the token pool, and lowering it would idle cores; whether build scripts' own tools (CMake) go over is measured first (O8). | agent | none | tests for each; `ARCHITECTURE.md` lines 246 and 280 made to agree on native tools | **done** for cloud and test threads; R3 left to measure (O8) | `TestEveryCoreIsOnlyForAHostedRunnerOrLinuxThatIsNotWSL`, `TestCoreTestsRunOnTheBudgetsThreadsNotEveryCore`; three mutations; `ARCHITECTURE.md` and `classa.go` now say what is counted |
| B7 | **`gate-standard` checks what `STANDARD.md` says**: the exact Rust release and `rustfmt`/`clippy` in `rust-toolchain.toml`; every workflow file, not only the named one, for push or pull-request triggers; a repository with no Rust (this one) is not failed for missing Cargo files; the page and the checker say the same about release tables. This is the floor every app passes (was Q1). | agent | none | a test per rule, each failing before | open | |
| B8 | **Which gate is installed is visible**: the commit it was built from (Go's build record, or `-ldflags -X main.commit=`) printed by `gate doctor` and `gate version`, answered by the service, and written in every `result.json`. Comparing it with `main` is a step of the install (B9). | agent | none | test; `gate version` output | **done** | `TestTheGateSaysWhichCommitItWasBuiltFrom`; mutation `result-does-not-name-the-gate` |
| B9 | **`INSTALL.md` rewritten** for the gate as it is: no signing, no owner lists; the elevated install and its check (`gate version` shows `main`'s commit and no "changes not committed"); on the Mac, Legion's dedupe guard refuses `go build` after `go test` on the same tree and has to be cleared by hand, which the guide says until Legion changes; recovery is fix-forward (G9): the previous qualified gate is kept beside the new one and put back with one command. Nothing says "unblock Cargo". | agent | B8 | each command in it run on a Windows and a macOS runner | open | |
| B10 | **A required check that belongs to the commit**: the workflow, started on `main`, posts a commit status on `expected_sha` after checking it out and verifying the tree; branch protection requires that status. Trial on a real pull request in this repository: a commit failing Class A cannot merge even if the workflow is started by hand. | agent, owner (branch protection) | B1 | the trial's pull request, failing and then passing | open | |
| B11 | **Independent read of `context` and `toolchainDir`** in `config.go`, the two places the Dell review found keys wrong in (rustright#15). | agent (a reviewer that did not write them) | none | findings answered with tests, or none found | **review posted**; 5 findings open | `rustright#15#issuecomment-7616615641` (resident `said` cache staleness, missing `quiet()` on `rustc -vV`, `checkContext()` only checks `"."`, `toolchainDir()` ignored `writeBytes` error & ancestor walk-up, ignored `repoKey()` error) |
| B12 | **A response file is read before the tool is chosen** (the Dell, 11 Dec, pulse on Windows: every workspace with doctests failed at `b` with `exec: "@...cargo-argfile..."`). The stand-in chose the program from the first word as given; Cargo hands a long line over as `@file`. Now the file's contents decide, for which program and for whether it compiles; the words as given are passed on. Found by the Dell agent, diagnosed by the Mac agent. | agent | none | test with real response files (CRLF); Windows CI; the Dell reruns pulse | **done**; Dell rerun pending | `TestAResponseFileIsReadBeforeTheToolIsChosen`; two mutations |

## 3. Decisions for the owner

Only these. Everything else is decided in this file and can be overruled.

| # | Decision | Recommended | Why it is his |
|---|---|---|---|
| D1 | **The gate's service runs under an account of its own on the Dell and the Mac**, which alone can write the gate's home (results, verdicts, the floor). Without it, a process running as the owner can write a passing `result.json` or remove `floor.json`, and E2 and E3 guard against accidents, not against an agent that sets out to get round them. | Yes. | A new account on his machines. G8 keeps his own accounts as the build accounts; this does not change that, the build still runs as him through the service. |
| D2 | **HeardRight**: may its patch be pushed and HeardRight built through the gate? Its own `AGENTS.md` asks for his express approval for both. | Yes, as the first app (phase P3). | Its rules say so. |
| D3 | **Which repositories are in the suite.** Named in the audits but in no plan: Zapfast, Photocraft, Gridcraft, Ember, SellRight; private: CodeRight, Pulse, ViewRight, MailRight, and any other. Each is fitted (phase P5) or its workflows are switched off and it is left out. | Ask per repository. | Only he knows which are kept. |

## 4. Rulings already made (not reopened without a new reason)

| Topic | Ruling | Where |
|---|---|---|
| Three commands | `--to check`, `--to compile`, `--to ci`; no manual step; no signing in build or CI | `DECISIONS.md`, 10 Dec 16:2x |
| No push starts CI | CI starts only by `gate ci --to ci`; a repository's dispatch path is proven before its push trigger goes | same |
| Cores | 80% rounded down on the Dell and the Mac; all cores on hosted cloud machines | `DECISIONS.md`, 10 Dec |
| Release profile | Cargo's default in every workspace of every app; no dev profile | `DECISIONS.md`, 10 Dec; `STANDARD.md` P1 |
| One cache | the gate's own; sccache dropped; nothing else behind it | `DECISIONS.md`, 10 Dec 22:50 |
| One pass (lint while compiling) | adopted behind a switch, per workspace. **Default on for each app fitted**, after a one-time check that a lint planted in each kind of target (lib, bin, test, example, bench) fails the build (task A7). | same; GPT's and Gemini's reviews |
| Rust release (was Q4) | 1.100.1 in every app, raised together; a new release is qualified (both CI systems, the lab, `TestOnce`) before any app moves | 11 Dec; this file |
| Dependencies (was Q5) | compatible updates (`cargo update`) in the commit that fits an app; each newer major version its own change after the app builds through the gate | owner 11 Dec "latest of every dependency"; reviews |
| A rebuild nothing accounts for | logged, noted on a `bogusyogi/rustright` issue, the build goes on (D15's stop superseded); the note may name a private repository | `DECISIONS.md`, 10 Dec 23:05; owner 11 Dec 14:07 |
| Recovery | fix forward; the old broker is gone (G9). Keeping the previous version of this gate is not the old broker. | `DECISIONS.md` G9 |
| RightKit's door | this lane's; apps reach the gate through `rightkit-gate`, Legion included | `DECISIONS.md`, 10 Dec 22:50 |
| Local block on compiling outside the gate | a guard against accidents (`RUSTC_WRAPPER` can be cleared). Enforcement is at merge (E1) and release (E2), not by stopping compilers in the operating system: that would be new architecture. | engineering, 11 Dec |
| Line cap | a stated figure, raised to what the work needs | `DECISIONS.md`, 10 Dec: "Don't worry about the cap" |
| Tests and tools | Go; no Python | `DECISIONS.md`, 10 Dec 23:05 |
| One writer | one agent works in this repository at a time | `DECISIONS.md`, 10 Dec |

## 5. The order of work

One order. A phase starts when the tasks it depends on are closed.

| Phase | What | Tasks | Depends on | Done when | Status |
|---|---|---|---|---|---|
| P0 | **Finish the gate** | B1 to B11 | none | every B closed | in progress |
| P0q | **Qualification time** (in parallel with P0; not a blocker) | Q1 to Q6 (section 6) | none | each with its measurement | in progress |
| P1 | **The Dell and the Mac run the gate from `main`** | H1, H2, H4; D1 if yes | P0, D1 | `gate doctor` clean and showing `main`'s commit on each; the gate passes on this repository on each; the race at 80% recorded | not started |
| P2 | **RightKit's door** | R1 to R6, R11 | P1 for R3 (the machines run the merged gate) | an app reaches all three commands through `rightkit-gate`; publishing needs a gate pass on the commit it publishes | not started |
| P3 | **HeardRight, the first app** | A1 to A7 for HeardRight | P1, P2, D2 | `gate-standard` met; cold build, same again (nothing runs), one edit, on both machines; one pass checked (A7); the installed app's own checks pass; packaging and signing on both systems unchanged | not started |
| P4 | **Enforcement for HeardRight** | E1, E2, E3, H3 | P3, B10, D1 | a commit failing Class A cannot merge (public) or be released (any) | not started |
| P5 | **Every other app**, one at a time, the same way | A1 to A7 per app (section 9); E1 to E3 for each | P4, D3 | the P3 and P4 checks for each | not started |
| P6 | **RightKit's clean-ups** | R7 to R10 | P2 | each has its own check | not started |
| P7 | **The rulings register in Orthic** | section 11 | none | the register carries them | not started |

## 6. Qualification time (P0q)

The owner, 11 December: the measure is the whole time from a change to a
fully qualified gate, not one job's minutes. No coverage is given up for time.

| # | What | Done when | Status | Evidence |
|---|---|---|---|---|
| Q1 | Split the e2e tests over machines by measured weight; the lab and the mutations too; prove nothing left out or doubled | selfcheck tests `TestEveryEndToEndTestIsInExactlyOnePart`, `TestEveryMutationIsInExactlyOnePart`; a green run | done; run pending | `060bfcc`; weights from a timed run on the cloud machine |
| Q2 | Queue time measured apart from running time | job `created_at` against `started_at` for every job of a run | done | run 48753870013: all 17 jobs started 2 to 4 s after they were created |
| Q3 | **The Windows lab gap** (run 48742796425: gate 795 s, plain Cargo 554 s) | cause found and each part either fixed or measured | cause found; one part fixed | see below |
| Q4 | The 45 e2e tests that run alone: 39 do not measure the machine (audit, section 5). Give each a core share of one place and run them with the others; keep alone only those that count compiles at once. Then put the slow ones into journeys where one box serves several | the e2e step under 5 minutes on a Windows runner, same tests, same mutations | done here; CI run pending | 11 Dec: six tests run alone, the ones that measure the machine; the sample's four cold builds are two journeys; a test that repeated five mutations is in the mutation list; the 20 s race loop is its three handover moments. The whole suite on the cloud machine (2 cores): 6 min 25 s to 3 min 19 s; unit 64 s to 17 s |
| Q5 | Mutations say what their failure must say (`expect`): 14 of 175 do, so an unrelated failure can count as a catch. Add it to the rest, then run unit mutations two or three at a time per machine | every mutation has `expect` | **done 11 Dec** | 11 Dec: a catch now needs a named test's failure; mutations run half the cores at once; each catch prints what its test said, from which `expect` is set |
| Q6 | Fixed time per request on Windows: 63 `git` starts for a two-workspace request, 22 of them asked again after a failure (audit G1 to G3); a 15 ms wait on every missing JSON file (G5) | the start trace on a Windows runner before and after | open | |

**Q3, the Windows lab gap.** Read from the lab's log, event by event: the gap
is on edits and cancels (2 to 8 s each); on no-op commits the gate is faster.
Two causes:

1. *The harness.* The lab counted, on the gate's side only, the repeat
   request it makes after each event to see that nothing runs, and Class A,
   which plain Cargo does not run. Fixed in the lab: the repeat is printed
   apart and not counted; Class A, time in steps and time in jobs are printed
   for each seed.
2. *The gate, on Windows.* Every compile's stand-in took a snapshot of every
   process for each step up the tree (fixed in `060bfcc`: one snapshot, as
   macOS reads `ps` once); every request starts about 60 `git` programs, and
   a Windows process start costs several times a macOS one (Q6).

The next run's lab lines say how much of the gap is left, and where.

## 7. Optimisations (after P0, not blockers)

From the audit of 11 December against the owner's contract ("maximum
parallelisation within the managed resources"); each needs a measurement
before and after.

| # | What | Why | Status |
|---|---|---|---|
| O1 | A repository's other workspaces start when the first build's first compile step has passed, not when its whole job has (audit F1); `seed` waits for Cargo's lock instead of skipping the folder | 10 to 40% of a first build's time with most cores idle | **done 11 Dec**: a job marks its first compile step; `seed` waits (2 min at most) for a gate job's Cargo; `TestOnceAFirstBuildGoesFirstAndTheRestReuseIt`, mutation |
| O2 | The broker starts every job that fits in one pass and does not wait for a runner inside the pass (F2); wakes when a token comes back instead of sleeping 100 ms (F4) | a late job start; places dealt to jobs not compiling | **done 11 Dec**: a runner's start is watched apart from the pass; a token given back wakes the broker |
| O3 | The broker stops globbing every build folder on every pass (F3) | 7% of a core idle, more on Windows | **done 11 Dec**: only when a first build asks |
| O4 | A step's "after" file list is the next step's "before" (F9) | hashing large bundles before every step | **done 11 Dec** |
| O5 | Class A's batches run under its slot count, not one after another; a second check copy when the first is busy (F5, F7) | Class A on large change sets; two agents on one repository | **batches done 11 Dec** (`TestAPerFileChecksBatchesRunAtOnce`, mutation). The second copy is open: requests for one repository share one lock, which has to be split first; it matters only with two agents on one repository at once |
| O6 | `seed` copies with a few workers (F8) | first builds of large apps | **done 11 Dec**: four |
| O7 | A request place is given back while `--to ci` waits for its jobs (F6) | eight waiting requests stop the service answering | **done 11 Dec** (`TestConsolidationRequestsWaitingOnCILeaveTheServiceAnswering`, mutation) |
| O8 | Measure what a build script's own tools run beside Cargo's (a CMake dependency in two workspaces; doctests under `cargo test --doc`) and a token lost to a killed compiler inside a running job; change only what goes over | the audit's R3, R8; the old branches' token fix | at the first real runs: a measurement on the Dell and the Mac |

## 8. The twelve fixes on the old branches

`CROSS-CHECK.md` section 2 listed them as not ported. Each, against the source
at `060bfcc`:

| From | Fix | Disposition |
|---|---|---|
| `main` (old) | Every key names its repository | **In.** `context()` in `config.go` (Dell review, 11 Dec) |
| `main` (old) | A reused product is checked by content | **In** for products outside Cargo's working folders (`fileStamp`, SHA-256); Cargo's own files are left to Cargo (G3 as narrowed, 10 Dec). Held by `review_b7fa939_test.go` "the same size and time, other content" |
| `main` (old) | Class A stores no pass if a tool changed during the run | **Not needed.** A tool is in the key, read before the checks run; a changed tool gives a different key next time. A pass stored under the old tool's key is the old tool's |
| `main` (old) | Windows: a step starts suspended and runs once its Job Object owns it | **In.** `proc_windows.go` (11 Dec) |
| `main` (old) | Workspaces that name one target folder share it | **Not taken.** One build folder per workspace with `seed` copying registry crates is the ruling (`DECISIONS.md`, 10 Dec); measured 14 s against 61 s for a second repository's first build |
| `main` (old) | A token whose holder was killed goes back to the pool | **Partly.** A job's places come back when the job ends; inside a running job, a token held by a killed compiler is lost until then. Kept as O8 if measured to matter |
| `main` (old) | A sample Tauri 2 app qualified | **Covered by P3**: HeardRight is a real Tauri app; the sample app has CodeRight's Tauri shape |
| GPT | A runner is bound to its broker attempt; claim before start; runner lock held while settling | **In.** `claim` in `broker.go`; boot and leader guard (11 Dec); `TestARunnerEndingWhileTheBrokerSettlesKeepsItsResult` |
| GPT | Scope shrinkage and replay of an interrupted request refused; cancel by run id | **Not needed.** A request is not replayed; jobs are cancelled by id (`gate cancel`) |
| GPT | Unreadable or non-regular target evidence refused | **In.** `fileEvidence` fails closed when content is read; `broker.go` handles a directory read as a regular file on Windows |
| GPT | A compiler lab using strace | **Superseded** by the Go lab, which judges by the files plain Cargo and the gate write, not by the gate's counters |
| GPT | Shared-target and reuse measurements | **Superseded** by the race (gate faster on 178 of 180 requests, `QUALIFICATION-CLAUDE.md`) |

## 9. Every repository

### Enforcement (E1 to E3)

The owner, 10 December, 23:53 IST: "enforced, not just by a file which can be
bypassed".

| # | Where | What | Holds against |
|---|---|---|---|
| E1 | GitHub, each public repository | The dispatch-only workflow runs Class A through the gate first; it posts a status on the commit it checked (B10); branch protection requires that status; no other workflow builds or publishes without it | a merge of a commit that failed Class A, whoever starts the workflow |
| E2 | `right-release`, every app | (Gate side done 12 Dec: each passing step with outputs names their SHA-256 in its job's result; a workspace answered from the store is named under `stored` in the reply with its folder and digests; `gate stored [path] --commit SHA --to package` reads them, with the commit's Class A, and fails unless every package step's outputs are kept.) It runs the package stage through the installed gate for the commit and publishes only the bytes whose SHA-256 the gate recorded for that commit. It does not read a `result.json` someone hands it. RightKit's exact-archive checks in `publish-direct.yml` stay; only the signed receipts go (R4) | a release of a commit that did not pass, or of other bytes. Against an agent that writes the gate's home: D1 |
| E3 | The Dell and the Mac | **Changed 12 Dec (the owner, option B): no elevated install.** The gate, `gate-standard` and `floor.json` live in folders the build account writes; installs need no one at the machine. The agents' hooks ask the owner before writing the gate's folder; `gate doctor` prints the installed gate's commit and SHA-256; the floor pins `gate-standard`'s SHA-256; on a machine that pins a floor, its absence is an error. Accepted: a program of the build account can replace them. Later, the owner's approval through Pulse/Prana (Touch ID) | replacing the gate, the floor or the standard check from an agent's shell |

### RightKit: the entry into the gate (`@rightkit/release`)

Apps reach the gate through `rightkit-gate` (`packages/release/bin/rightkit-gate.mjs`),
which sends a stage either to the Go gate (`gate/go-door.mjs`) or to the old
JavaScript gate (`gate/legacy-main.mjs`). The owner: "The entry into the gate
that's in rihhtkit is in your lane."

| # | Change | Why | Depends on |
|---|---|---|---|
| R1 | The door offers the three commands: `--to check`, `--to compile`, `--to ci`. Packaging is reached through `right-release` (E2), not a fourth command | The owner's three commands. The door's map today: check, compile, package, no `ci` | none |
| R2 | The door stops passing `--nonce` | the gate refuses it | none |
| R3 | Every stage goes to the Go gate: `SWITCHED_STAGES`, the unit route `UNIT_SWITCHED_STAGES` and `legacy-main.mjs` retired; the door waits on whole-repository requests, not only queued units (GPT read it waits only for some) | one door | R1; P1 |
| R4 | Signed receipts retired (`receipt-signature.mjs`, `gate-release-admission.mjs`, `app-acceptance-admission.mjs`, `qualification-verify.mjs`, `ci-compile-admission.mjs`, `clippy-route.mjs`, `pack-digest.mjs`, `scripts/ci/test-support/provenance-signer.mjs`, their use in `publish-direct.yml`). **The exact-archive checks stay**; admission is E2 | no signing; GPT: the archive checks are real protection | E2 |
| R5 | RightKit's own scans join the floor beside `gate-standard` (B7); each machine pins the floor (H3) | Rev 5, F3 | B7 |
| R6 | `publish-npm-owner.yml` publishes only a commit with a gate pass. Read again first: GPT found a main-green prerequisite and `@rightkit/release` excluded since the audit; main-green rests on push CI, which goes | 20 of 22 publishes were on commits whose Class A had failed (audit, 10 Dec) | P2 |
| R7 | Class A in `ci.yml` took a median 998 s from 8 December: measure each step | *(audit)*; *(Gemini)*: `hygiene` installs Rust, Zig and Go with `cache: false` | none |
| R8 | Checks that need no compile move into Class A (recipe hash, lockfile closure, version pin conflict, version already published) | found only after a full build | none |
| R9 | `publish-direct` stops retrying uploads that cannot succeed | 179 failed retries | none |
| R10 | `scripts/preflight.mjs` runs in local Class A | *(Gemini)* | R5 |
| R11 | CI templates (`@rightkit/ci`) and RightKit's own hand-written `ci.yml`: no sccache, no `RUSTC_WRAPPER`, no push trigger, started by `gate ci --to ci`, Class A and the build through the gate in every job, the gate's home and package stores cached | *(Gemini)*: `RUSTC_WRAPPER=sccache` in rightpass and playright | R1 |

### Each app

The standard is `STANDARD.md`; its check `gate-standard` (B7). For each app:

| # | Change |
|---|---|
| A1 | A committed `gate.json` that meets the standard: `reads` on every check, workspace and setup step, never `"."`; setup steps declare `outputs`; every compile `--release --locked`; Cargo's default release profile; no build script that watches the commit; the pinned toolchain |
| A2 | The standard check in `checks` (the floor entry) |
| A3 | Public repositories: `"ci"` in `gate.json` and one dispatch-only workflow taking `expected_sha`, `expected_tree`, `request_id`; proven live before the push trigger is removed |
| A4 | No step compiles twice: no `cargo check` beside clippy; no build in `b` and again in `build`; test steps `--lib --bins --tests`; with one pass on, no clippy step |
| A5 | Every workflow that builds or publishes goes through the gate (dev, extension, web, audit-artifact, release-candidate); no sccache; no `if [[ "true" == "true" ]]`; tools provisioned once and cached |
| A6 | Rust 1.100.1 in `rust-toolchain.toml` with `rustfmt` and `clippy`; `cargo update` in the same change; newer major versions each their own change after |
| A7 | One pass on, after a lint planted in each kind of target fails the build |

Per repository (findings from the audits; *verified* means GPT read the file
on 11 December, *reported* means only the audit says so):

| Repository | Known now | Status |
|---|---|---|
| HeardRight | `gate.json` exists; setup steps lack `outputs`; non-default release profiles; a locally patched Tauri dependency that must keep working under the standard's source rules; reaches the gate through `rightkit-host-gate` (*verified*). The patch of 10 December was never committed: written again from `STANDARD.md`. Dictation performance measured before and after the default profile | P3, waits on D2 |
| Legion | `reads: ["."]`; a 20-minute test suite inside Class A; `if [[ "true" == "true" ]]` in `ci.yml`; Class A tools installed again per system; sccache; no `cargo doc`; `linux-audit-artifact.yml` builds without Class A (*verified*). macOS published without installed qualification (*reported*). Keeps `rightkit-gate` (Gemini's advice to bypass it is against the ruling) | P5 |
| SwiftRight | default branch `master`; no Class A before compiling in `ci.yml` and `release-candidate.yml`; push and pull-request triggers; sccache; workspace crates not cached (*verified*); what `scripts/gate.sh` checks not read | P5 |
| RightPass | **has** `gate.json` on its default branch (*verified*; the audit's "none" is stale); `dev-build.yml` outside Class A; `scripts/dev-app.sh` builds twice then runs clippy; the hard-coded condition; sccache passed into the gate (*verified*); `push: [main]` on a `master` repository (*reported*) | P5 |
| PlayRight | build and sidecar staging duplicated; scans missing from Class A; doctests compiling in the test lane; NSIS packaging with no Windows-only filter; dev workflow outside Class A; sccache collision (all *reported*, files not reachable to GPT) | P5 |
| Zapfast, Photocraft, Gridcraft | push-triggered workflows; Zapfast compiles `cargo-audit` from source; Photocraft formats inside build and test; Gridcraft's checks behind a compiled `xtask` (*verified*) | D3 |
| Ember, SellRight | Ember: missing Class A and sccache (*reported*); SellRight: Dependabot for Actions failing weekly since `ci.yml` was removed (*reported*) | D3 |
| CodeRight, Pulse, ViewRight, MailRight, other private apps | no CI by rule; qualified on both machines locally; released only through E2 | D3 |
| rustright | dispatch-only workflow since 11 Dec; the stale lab workflows lived on the deleted branches | done |

### The Dell and the Mac

| # | Change | Depends on |
|---|---|---|
| H1 | Install the gate from `main` by the elevated install of `INSTALL.md` (B9); remove `GATE_OWNER_KEY`, `GATE_OWNER_ONLY`, the key folder and the owner lists from each launcher *(Dell: installed `e015b560`, `GATE_OWNER_KEY` removed, stale `pre-push` message fixed; re-install at P0 tip + Mac pending)* | P0 |
| H2 | `gh` signed in for the account the gate runs as | H1 |
| H3 | The floor pinned, once every app built on that machine names the standard check (a machine that pins it refuses every list that does not, this repository's included) | B7, R5, the apps on it fitted |
| H4 | Candidates, each measured on the machine before it stays *(Gemini)*: `lld-link` on the Dell **(**enabled in the Dell's user Cargo config on 11 Dec, before it was measured; `gate doctor` shows it configured**)**; the gate's home on a Dev Drive with Defender exclusions *(pending)*; `spctl developer-mode enable-terminal` on the Mac *(pending)* | H1 |

## 10. The reviews and audits of 11 December

Folded into the tasks above; kept here so their source is known.

- **GPT's and Gemini's reviews of this plan**: the floor pinned too early
  (now H3, last); the floor and results writable by the build account (E3,
  D1); the local block bypassable (section 4); the CI check not bound to the
  commit (B10); `gate-standard` weaker than the page (B7); memory admission
  (B2); one pass and dependencies (section 4); the installed gate not
  identifiable (B8); release-day recovery (B9); repositories missing (D3,
  section 9); the old branches' fixes (section 8); Class A after building the
  gate (the one exception, written in the workflow); a rebuild note naming a
  private repository (ruled: fine).
- **The audit against "maximum parallelisation within the managed
  resources"**: over-budget paths (B6), memory and disk (B2, B3), CI time
  (section 6), waits and serial work (section 7). Its report is not in the
  repository; its findings are here.
- **Gemini's audit of 10 December** (`BUILD-AND-CI-AUDIT.md`): carried into
  R7 to R11, A1 to A5 and section 9. Not taken: thin LTO and dev profiles
  (against P1), Legion bypassing RightKit's door (against the ruling), private
  CI runners (private repositories build locally), its failure rates (the
  denominators do not agree; recount before use), its `gate_run_id` (the
  input is `request_id`).

## 11. Orthic (the rulings register)

The register should carry: D10 (receipts trusted) superseded; D41 (80% of
the cores) for the Dell and the Mac only; G6 and the receipt parts of R1
superseded; G10 extended (no owner-held lists at all); D15's stop superseded
(`DECISIONS.md`, 10 December, 23:05 to 23:16): a rebuild nothing accounts for
is logged and noted, and the build goes on; the rulings of section 4.

## 12. How to check the gate

All from `qualification-gate/src`. CI runs all of it on every `gate ci . --to ci`.

| What | Command | Expect |
|---|---|---|
| Class A | `go run -buildvcs=false ./selfcheck` | three lines, each "pass" |
| Every test | `go test -count=1 -timeout 45m ./...` | about 6 minutes on two cores |
| One part of the e2e tests | `go test -run "$(go run -buildvcs=false ./selfcheck e2e-part 2/3)" ./e2e` | the part's tests pass |
| Every mutation | `go run ./selfcheck mutations` (or `--part k/n`) | "every fix and ruling is held by its test"; about 50 minutes on two cores alone |
| The lab | `go run ./lab --gate <gate> --seeds 1-12 --events 10` | "findings 0" |
| The race (ad hoc) | `go run ./bench --gate <gate> --sides ci,plain` | the gate faster on every request |

Build the gate with `go build -buildvcs=false -o <gate> .`. The e2e weights
(`e2e/weights.json`) come from `go test -json ./e2e`: a test's seconds, halved
for one that runs with the others; a new test without a weight gets the median.

## 13. Rules for whoever works here

- `rustright` is public: no private plans, no machine names, no credentials
  in a commit.
- Nothing changes in another repository before it is written here and the
  phase it belongs to has started.
- A fault is shown by a failing test or a lab finding before the gate is
  changed for it, and each fix gets a mutation in
  `src/selfcheck/mutations.json`.
- No push starts CI. CI is started only by `gate ci . --to ci`.
- The owner does not want the chat held by waiting. Start long runs in the
  background, do not sleep in the foreground, and tell him plainly what is
  and is not done.
- Tests and tools are Go. No Python.
- Engineering choices are made and written here; only real owner decisions
  go to section 3.

## 14. Things that cost time, so they do not cost it again

- The cloud machine could not reach `static.rust-lang.org` until 11
  December; Go's download host is still unreachable, so Go 1.27.5 is proven
  only in CI (the cloud machine has 1.24.7).
- `gh` there reaches only `bogusyogi/rustright`, and only through the REST
  API: `gh api ...`, not `gh issue comment`. Tag pushes are refused.
- Go's build cache grew to 16 GB and filled the disk; `go clean -cache`.
- A test that holds a lock file must open it close-on-exec, or another
  test's service inherits it (fixed in `proc_alive_unix_test.go`).
- The machine signs every commit; a test's repository turns that off
  (`newBox` in `harness_test.go`).
- Five Macs at once, and then four, were more than GitHub would place within
  fifteen minutes (run 48758701392 lost two); the workflow asks for three.

## 15. What the record says, and what holds each row now

The SSOT records the previous gate's work (`bogusyogi/rustright-archive`,
`docs/audits/loop-2026-11-10/SSOT.md`, section 5: 113 regression rows). On
11 December this gate repeated its central loop: three fixes in one day
(`f087bac` the doctest call, `5fe12b6` a response file, `f7d2e1a` the build
record), each for the one call shape the last real run met, while the
qualification had never taken a real app through. The rows say why.

**The loop, and the rule that ends it.** Cause C5 in the SSOT: a stage
claimed working without a real app reaching it (L29, L44, L46, L47, L48,
L59); cause C2: a release per fault (L30, L89, L92, L106, and L77 "what the
fuck are you building another gate for, when there are so many open
issues"). From 11 December:

1. **No gate goes onto the Dell or the Mac until real apps have run through
   it end to end, on both machines, at that commit**, and every failure of
   those runs is in one list (the Dell: Pulse; the Mac: Membrane; here:
   every app reachable on Linux).
2. **One fix commit per list**, not per fault; then one qualification run;
   then one install on both machines at once (L35: machines on different
   gates).
3. **The qualification has a fake app at the size of the largest real app**
   (crate count, dependencies per crate, doctests, build scripts, a
   Tauri-shaped cdylib and frontend), run on Windows and macOS in CI, so the
   shapes real apps make (long command lines put in a response file on
   Windows) appear in CI first. Its call shapes are checked against those
   recorded from real runs (the job logs of the Dell's and the Mac's runs).

**Rows about how the gate behaves, against this gate** (rows about agent
conduct, C1 and C3, are rules for whoever works here, section 13, and are
not listed one by one):

| Row | What went wrong in the old gate | In this gate |
|---|---|---|
| L1, L99 | The installed gate could not pass a replacement; no route to a first pack | No install-time check: a gate is a program copied in (B9). Not applicable |
| L11 | An agent redirected the cache by a variable; four runs cold | **Open**: `GATE_HOME` is a variable; a run with its own home has its own cache and budget (audit R5). Closed only with D1 and E3 |
| L19 | A killed run's lock blocked builds until reboot | OS locks, released when the holder dies: `TestKilledGateCIClosesOutWhatAKilledRunLeftAndThenRuns`, `TestARunnerEndingWhileTheBrokerSettlesKeepsItsResult` |
| L24, L27 | Two compiles of one crate side by side on one folder | Steps of a workspace in order, one job per workspace: `TestFive5WorkspacesBuildTogetherFromOnePoolAndAWorkspaceNeverOverlaps`, mutation `same-workspace-overlaps` |
| L25 | 545 `git` starts per run | **Open**: 63 for a two-workspace request (audit G1 to G3; Q6) |
| L26 | A key held values that change every run | `TestTheKeyHasNoGateVersionHostOrTimeInIt`; the per-request tool answers are now keyed on a sorted environment (B11, unpushed) |
| L42 | A run answered from the cache gave the package stage no target | `TestReuseAPackageOfOneCommitHoldsThatCommitsBinary` |
| L59 | The Mac kept no process record | Sessions on Unix, Job Objects on Windows; e2e tests on macOS CI |
| L66, L67, L74, L75 | A host lock held for a whole run; every job of a repository in a line; a second run refused | `TestSampleASecondCommitForABusyWorkspaceQueuesAndRunsAfter`, `TestFixesAQueuedJobIsNotRefusedBecauseAnotherCommitWasChecked`, `TestAnswerARequestMadeWhileAnotherIsInClassAWaitsAndQueues`, `TestSampleTestsHoldUpNoOtherCompileAndTheTwoWorkspacesBuildAtOnce` |
| L84, L86, L87 | Cache not warm; dev and QA builds compiled twice | One release profile (P1); `seed` gives a new build folder what another compiled (`TestOnce...`); **real-app warm repeats not yet measured on the machines** (rule 1) |
| L85 | Visible windows on the laptops | `TestEveryCommandTheGateOwnsOrQuietsOpensNoWindow` |
| L94 | A change of cache keys stopped runs store by store | Not applicable: a miss runs the step, it never stops a run (D15 superseded) |
| L96, L112 | Gaps between broker jobs; jobs of one target sent together waited behind a cold build | No gap guard. **Open**: other workspaces wait for a repository's whole first job (audit F1, O1) |
| L100 | A busy broker read as silent | Liveness by lock and alive files, not by a reply: `TestKilledGateCIStillRefusesAHomeInWhichARunnerIsAlive` |
| L101, L102 | Admission refused runs with no release; cross-target rows sent to Windows | Not applicable: no release admission in the gate; it builds for the machine it runs on |
| L105 | No zero-build check before a build | Class A first, nothing queued when it fails: `TestCoreTheFiveInvariantsAndGateVersionStability` |
| L111 | Unparseable records stopped a run | B5: `TestAnUnreadableLaneRecordIsSetAsideOnceNoRunnerHoldsIt` |
| L80 | macOS privacy blocks a launchd job from `/Volumes/D` | **Open**: the Mac's gate home on the internal disk (section 9, H1) |

**Orthic's fault list of 9 December** (`orthic`,
`reviews/2026-12-09-gate/FAULT-LIST.md`), its gate rows against this gate:
1 (a changed file reran every step) held by
`TestReuseAStepThatRewritesAnotherStepsOutputTakesAwayItsRecord`; 2
(timings, dSYM) by `TestStandInATimingsReportWrittenByTheTestsDoesNotRerunTheBuild`
and `TestALinkCargoMakesBesideDepsKeepsTheTargetIntact`; 3 (trim of a
workspace answered from cache) by `TestFixesTrimKeepsWhatIsAnsweredFromToday`;
4 (`.git/HEAD` by path) by
`TestRebuildsABuildScriptNamingDotGitHeadByPathRebuildsOnlyOnANewCommit`; 5
(a queued commit refused) by
`TestFixesAQueuedJobIsNotRefusedBecauseAnotherCommitWasChecked`; 6 (the
share above 80%; a native tool's token) by `coreShareOn` and native tools
taking no token; 7 (checks rerun one at a time) by mutation
`checks-run-again-to-name-the-editor`; 8 (tests keyed on package commands)
by `TestReuseTestsRunAgainWhenTheStepsThatBuildWhatTheyTestChange`; 10 (one
target per workspace) by `seed` and the ruling of 10 December; 12 (a new
gate reruns everything) by `TestFive4dChangingTheGateInvalidatesNothing`.
**Still open: 9** (a Tauri app's frontend outputs above `src-tauri`: setup
outputs may not leave the workspace) **and 11** (a step that writes a file
and then compiles): both are in the real-app batch (rule 1). Its app rows
(14 to 35) are each app's, re-read against the `gate.json` pushed to the
apps on 11 December when each is fitted.

## 16. The batch of 11 December (one list, one fix commit)

Everything found from the real-app runs and the review of the record, before
any fix is released. Fixed here means fixed in the working tree with a test
that failed first and a mutation; nothing of it is on `main` until the list
is complete and qualified together.

| # | Found by | What | Kind | State |
|---|---|---|---|---|
| K1 | HeardRight's Class A here, first run | Two checks under a pin not fully installed each had rustup download it at once; one failed. Any app's first run after a Rust bump, on any machine | gate | fixed: steps run with `RUSTUP_AUTO_INSTALL=0`; the gate installs a pinned file once per machine under a lock (`TestAPinnedToolchainIsInstalledOnceAndNoStepInstallsOne`, three mutations) |
| K2 | this machine's disk | The e2e harness left its 13 MB programs folder behind on every run (`os.Exit` skips the deferred removal): 775 folders, about 10 GB | gate tests | fixed in `harness_test.go` |
| K3 | B11 review (rustright#15) | Tool answers kept for the service's life; fingerprints checked at the root only; a toolchain copy or repository key that failed went silently into keys | gate | fixed (B11 tests and mutations). The three `TestFive` failures in one full run were the new disk floor refusing their jobs: this machine had 5 GB free. The floor was right; the tests' gates now refuse below 256 MB |
| K4 | the record (section 15) | No test made a command line as long as a real app's | gate tests | `TestScaleAWideCrateWithDoctestsBuildsThroughTheGate`: 260 dependencies and a doctest; on Windows the line goes into a response file |
| K5 | `gate-standard` on the step lists pushed on 11 Dec, no build | HeardRight 5 rules (setup outputs, release profile, `cargo check` beside a build), RightKit 19 (dev and test profiles, push-started CI), Orthic 1 (no toolchain pin) | apps | listed; each app's phase |
| K6 | RightKit `--to b` here, cold, frozen gate `f7d2e1a` | 432 crates checked through the stand-in in 284 s with no refusal and no anomaly, on RightKit's pinned 1.99.1 (old build layout); then `gdk-sys` failed: this machine has no GTK libraries and cannot install them. The cloud machine cannot build Tauri or GTK apps; those are covered by the Dell, the Mac and CI | machine | recorded |
| K8 | CI run 48758701392 | GitHub cancelled two of four Mac jobs it could not place | CI | fixed: three Macs |
| K7 | Pulse on the Dell, Membrane on the Mac, frozen gate `f7d2e1a` | Pulse root passes every step at `2bc7958d` (the Dell's own report, not checked here); it passed only because its inputs changed: see G5 | apps | recorded; no more machine runs until the app sweep below is clean |
| G1 | the app × gate matrix (cloud, desktop, GPT) | A build read what its `reads` did not name: path dependencies outside them, included files, watched files, a Tauri app's frontend and bundle (GenRight, CutRight, HeardRight qa-e2e, ViewRight, MailRight) | standard | `gate-standard` S1 follows the Cargo root, its members, path dependencies, `include_str!`/`include_bytes!`, watched paths and Tauri files (`TestWhatABuildReadsIsInItsReads`, mutations) |
| G2 | the matrix | A setup step could not keep a frontend above the workspace's folder (`..`): setup and the Tauri crate ran again on every commit | gate | fixed: a workspace's setup outputs may climb, never out of the repository (`TestSetupAFrontendAboveTheWorkspaceFolderIsKeptBetweenCommits`, `TestASetupOutputMayBeAboveItsFolderButNotOutsideTheRepository`, two mutations) |
| G3 | the matrix; the Dell and the Mac lack cargo-deny and ruff | A step whose program is missing failed only when its turn came | gate | fixed: the programs a request's steps name are looked up first and nothing runs if one is missing; `gate doctor <repo>` lists them (`TestConsolidationAProgramTheMachineLacksIsNamedBeforeAnythingRuns`, `TestTheProgramsAStepNames`, three mutations) |
| G4 | the matrix | `gate-standard` held a non-Rust repository to Cargo's rules, took any pin, read only the step list's manifests, and not Cargo's committed configuration or other workflows | standard | P2 exact 1.100.1 with rustfmt and clippy; R1/P2 only where there is Rust; P1/P5 in every manifest; new P6 (flags in `.cargo/config`) and C2 (other workflows that compile) (three tests, seven mutations) |
| G5 | the Dell, Pulse after lld-link | The machine's own Cargo configuration was not in the keys: a new linker kept old results | gate | fixed: every step's context carries it; the gate's own block is left out (`TestTheMachinesCargoConfigurationIsInTheKey`, two mutations) |
| G6 | the matrix; RightKit's and SwiftRight's workflows | `--to ci` ran Class A and every compile before finding the workflow could not be started | gate | fixed: refused before anything runs (`TestConsolidationACIWorkflowTheGateCannotStartIsRefusedBeforeAnythingRuns`, a mutation) |
| G7 | the matrix | No rule for a Tauri app's sidecars and frontend, undeclared build variables, the lint/test-compile/tests shape, a build script's side effects, `target/release` in scripts | standard | S3, S5, S6, B2 and new R3 checked (`TestABuildScriptsSideEffectsAndTheVariablesABuildReads`, `TestATauriAppsInputsTheStepsAndCargosOwnFolder`, mutations) |
| G9 | the third audit (desktop chat, 11 Dec) | A compiler call that names no program (rustdoc, a response file) was passed on once leased, without the release-only rule | gate | fixed (`TestStandInACallThatNamesNoCompilerCannotBuildAnotherProfile`, a mutation) |
| G10 | the third audit | A setup step with no outputs was taken as done on its mark alone | gate | fixed: held to digests of what it made (`TestSetupAStepWithNoOutputsIsHeldToWhatItMade`, a mutation) |

CI on the batch (`1dde047`, run 48778165816, 12 min 16 s): Windows and macOS labs and four of six mutation parts
green; three faults, fixed in the next commit. A compile into a folder not made yet, under macOS's linked `/var`
or a Windows short name, was taken for one outside the gate's target folder (`realPath` now resolves through the
folders above; `TestARealPathNotMadeYetResolvesThroughTheFoldersAboveIt`). The A26 fixture's red Class A request
asked for a compile, which G3 now refuses first on a runner without pnpm (it asks `--to check`). One standard
finding duplicated another, so its mutation could not be caught (removed).

**The lanes of 11 December** (the owner signed off the unified list, 18:34; Option B on the release profile,
18:41): this repository's items C1 to C10 (the checker's corrections C1 to C7 and the speed work O1 to O7 are in
the commit after `9324295`); RightKit's and the apps' items M1 to M14 and the per-app list go to the RightKit agent
on the Dell or the Mac. The owner holds the full list.

Not the gate's, and left to their phases. **R12 (the Dell, Pulse's Windows package job, setup step 3):** every
RightKit packaging command runs the app check, whose lint-waiver rule anchors on `merge-base <commit>
origin/main` (`app-check.mjs`, `waiverAnchor`); the gate's copy has the commit, its history and tags, and no
`origin/main`, so no app can package. Ruling: the gate does not carry `origin/main` or pass a base commit:
either makes a step's result depend on where `main` points, which is in neither the commit nor the key (the
fault G5 just closed). RightKit anchors on the commit's first parent when there is no trunk ref, as it does
already for a commit on `main`; whether a package command should repeat a Class A policy check at all is
RightKit's to answer. RightKit's `go-door.mjs` switches only `check` and names
workspaces that do not exist; `gate-release-admission.mjs` still expects the retired signed receipts; the
five web repositories run only JSON checks. G8 (a `rustc -vV` window) was false and is dropped.

The new `gate-standard` over the owned apps' clones here (no build): every app but Orthic breaks rules; the
findings agree with the matrix (sidecars and frontends no step makes in eight apps, path dependencies outside
`reads` in CutRight, HeardRight and GenRight, undeclared variables in Pulse, MailRight, CutRight and RightKit,
ViewRight's watched path, MailRight's download). This is the list the app sweep works from.
