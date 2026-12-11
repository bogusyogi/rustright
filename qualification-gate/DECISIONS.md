# The owner's decisions that bind the gate

Each entry quotes the owner, with the date. Code comments, tests and the other
documents point here by entry (for example `DECISIONS.md` G3) instead of
repeating a ruling. The owner's own record, across all the projects, is
`OWNER-DECISIONS.md` in the owner's private coordination repository; the G numbers are
the same there. A note by an agent that "the owner ruled" is not a source: only
the owner's own words are.

## 8 December 2026

Sent to this repository's agent on 8 December 2026 as "My decisions, 8 December
2026". They replace the rulings of 7 December on the same subjects; each entry
says which.

### G2. Class A runs once per request

> 1. Class A runs once per request. Remove the run-twice code, its test and its
> mutation. "Deterministic" means pinned tools on exact inputs, not a second run.

Replaces the ruling of 7 December ("run Class A twice and compare the
results"). Each check that is not already satisfied runs once on the exact files
of the commit, with the tools the step list pins. The run-twice code, its test
(`test_a_check_that_answers_differently_on_the_same_files_fails`) and its
mutation (`class-a-answers-not-compared`) are removed in commit `29be8e3`.

### G3. Reused build products are checked by SHA-256

> 2. Reused build products are checked by SHA-256 as well as size, time and
> mode. Keep it.

Confirms the ruling of 7 December ("validate reused outputs by content
digest"), built in `04a7e46`. A build's own products, outside Cargo's working
folders, are reused only if size, modification time, mode and SHA-256 all match.
Test `test_a_product_changed_with_its_size_time_and_mode_kept_is_not_reused`,
mutation `products-checked-by-stamp-only`.

9 December (rustright#5). Cargo's copies of what it built are now treated as
Cargo's: the files directly beside `deps` (`release/app`) and those in
`examples`. They are checked only to be there. Any later cargo command, a fresh
one in the test lane included, copies its own variant of an example there
again. The stamp therefore broke after every such build, and a warm repeat ran
every step again on a real workspace (RightKit run 48146691818: 1,162 steps).
That breaks the owner's rule that unchanged work is never repeated. The hashed
originals in `deps` keep their size, time and mode, as before. Declared outputs,
which the gate hands on, keep their SHA-256 check in its own store. What is
narrower: a top-level copy replaced by hand is no longer caught, whatever it
holds. A stricter check would compare each copy with the hashed original it came
from, about 15 more lines (`LINE-AUDIT.md`, section 6), and the cap has 1 left.
On Windows (MSVC) Cargo keeps one variant of an executable in `deps`, so a
second variant is compiled, never just copied: there the build steps must leave
the variant the test lane needs, or the lane is refused for compiling. Test
`StandInWithRealCargo.test_a_warm_repeat_compiles_nothing_after_cargo_copies_an_example_again`,
mutation `cargo-copies-stamped`.

### G4. The verdict a receipt names is written once

> 3. The verdict a receipt names is written once at a path keyed by its digest,
> and gate trim keeps any verdict that a kept receipt names. Keep 9aeb601.

Confirms the ruling of 7 December, built in `9aeb601`. A receipt names
`verdicts/<repoKey>/<commit>/<classASha256>.json`, written once and never
rewritten. Test
`SignedReceipts.test_a_receipt_still_verifies_after_another_request_and_a_trim`,
mutations `receipt-names-the-rewritten-verdict` and
`trim-removes-a-kept-receipts-verdict`. `RECEIPTS.md` has the contract.

### G5. Keep `gate trim` and both exceptions

> 4. Keep gate trim and both exceptions.

Confirms the rulings of 7 December ("both exceptions confirmed (re-queue once a
job whose runner never started; gate ci closes queued jobs left by a killed
run)" and "RR-8 is approved, including its command"). `gate trim [--days N]`
removes what is older than N days (14 by default) and is refused while any job
is queued, running or testing. A job whose runner never started is queued again
once. `gate ci` closes out queued jobs that a killed `gate ci` run left behind.

### G6. The receipt key lives where only an administrator can write

> 5. The receipt key and the enrolment mark live in a folder set at install
> that only an administrator can write. I run gate enrol once per machine,
> elevated.

Confirms the ruling of 7 December (the second option in `PROTECTION.md`: "a
key path set at install time, outside the gate's home, writable only by an
administrator"). Built in `04a7e46`: `-ldflags "-X main.keyDir=<folder>"`. With
it set, the machine always counts as enrolled, and the gate does not sign while
it can write that folder. Test
`SignedReceipts.test_a_key_folder_set_at_install_is_used_only_when_the_gate_cannot_write_it`,
unit test `TestAKeyFolderTheGateCanWriteIsNotSignedFrom`. `INSTALL.md` and
`PROTECTION.md` section 4 say how it is installed.

### G7. The 7,100-line cap stays

> 6. The 7,100-line cap stays. Before adding any lines, write LINE-AUDIT.md:
> each production file, its line count, and what can be cut. Then cost RR-7(c),
> the Windows PID-reuse fix and the item 3 glue against the lines the audit
> frees. Don't raise the cap.

The cap is held by `TestScopeSize` in `src/scope_test.go`. `LINE-AUDIT.md` is
the audit and the costing.

### Also recorded by the owner on 8 December, and relied on here

From the owner's record (entries G1, G8 and G9 there), as they bear on `INSTALL.md`:

- G1: "I need to take it live right now. The old gate is not working and needs
  to be deleted."
- G8, sent to the Dell agent: "The owner private key stays on each machine, in
  a folder only administrators can open. Signing takes a UAC click or my sudo
  password." and that the owner's own accounts "stay as the build accounts even though
  they're administrators, as long as UAC prompts on the Dell and sudo asks for a
  password on the Mac (no NOPASSWD)."
- G9: "My decision, 8 December 2026: the old broker is deleted now, with no
  archive and no rollback to it. Its code is in RustRight's git history, and if
  the new gate breaks, we fix forward."

## 9 December 2026

### G10. App step lists live in each repository, unsigned

The owner chose "B. Lists live in each repo (recommended)": "B". Before that:

> The only thing that should be built with the key is the gate. No other app
> builds require my key. I'm not going to put commands for every time the
> fucking agents have to build.

(9 December 2026, 02:34 to 02:37 ICT, in the orchestration chat. Recorded as G10
in the owner's record.) It replaces R1's "The owner signs step lists by hand at
first" below.

App builds need no signature from the owner. Each repository carries its step
list as `gate.json` in the commit, so the list is in that repository's git
history. The gate reads it in its existing mode with owner-only switched off.
A commit's `gate.json` is read when the services are started with
`GATE_OWNER_ONLY=0` and the repository has no list in `<GATE_HOME>/owner`
(`src/config.go`, `resolveConfig`). An owner list always wins, and with an
owner key installed it must carry the owner's signature (`src/sign.go`,
`verifyOwnerList`). So the gate's own list stays under the key ("The only thing
that should be built with the key is the gate") while every app uses its
`gate.json`. Two safeguards of the earlier code are kept. A repository whose
list was once taken under the key never falls back to `gate.json` if the list
is removed (the gate remembers it in `<GATE_HOME>/attestation/signed-<list
name>`). While a key named by `GATE_OWNER_KEY` is missing, no `gate.json` is
taken (`ReviewRegressions.test_configured_owner_key_prevents_unsigned_commit_fallback`).

Until 9 December an installed owner key turned commit lists off for every
repository, which left the gate unable to build itself with the key off. It is
fixed in commit `d84ab75`, with test
`TestTheOwnerKeyGovernsOwnerListsAndLeavesGateJsonToTheRest` and mutation
`owner-key-turns-commit-lists-off`, `signed-list-removed-falls-back` and
`missing-named-key-falls-back`.

Not ruled: whether a step that signs a release stays under the owner's key. It
is left as it is: a commit's `gate.json` may carry a `signs` pin (`RECEIPTS.md`,
"Authority inside a job"), and an owner list may too. The question is with the
owner (orthic #29).

### G11. A running test never holds up a compile

> if compile is not held up by test running, it's fine. And that can be
> captured as my decision.

(9 December 2026, 03:14 ICT, orchestration chat; G11 in the owner's record.)
Confirmed, no change needed. A job hands the broker back before its tests
run (`broker.go`, `execute`: `giveBack` is called first), and a job that is
running only its tests holds its own workspace and nothing else. Compiles of
every other workspace and repository go ahead
(`TestsOutsideTheBroker.test_another_repository_builds_while_the_tests_run`,
mutations `tests-hold-the-broker` and `tests-may-compile`). Tests are still
compiled as a step under the compile allowance. The next job for the same
workspace waits for those tests, because that job is still active there (G12).

### G12. One job at a time per workspace, and a second one queues

> 1 type per repo. It's because it locks the workspace here... But it can
> enter the queue another job. That's what I meant.

(9 December 2026, 03:14 ICT, orchestration chat; G12 in the owner's record.)
Before this, `gate run` refused a second job for a workspace that already had
one queued, running or testing for the same stage, whatever its commit, as
`busy`. That was the rule of 5 December (contract line AA11): "a second run of
the same thing is rejected, so the agent can decide to cancel and run again".
G12 replaces it for a different commit, which now queues and runs after the
first (`pipeline.go`, `holder`). The exact same request (same commit and stage)
is still answered `busy` with the job that holds it: that is AA11's "same
thing", and queuing it again would only repeat the first. Test
`MoreBehaviour.test_a_second_job_for_a_busy_workspace_queues_and_runs_after_the_first`,
mutation `second-commit-refused`. If the owner meant the same request to queue
too, that is a one-line change.

### G13. What the gate is for

> The gate is there to reduce compilation time, avoid using compile for finding
> bugs and max parallelisation within limit.

(9 December 2026, 20:01 ICT, orchestration chat; G13 in the owner's record.)
Building through the gate was never the test. These three are what the gate is
held to, and `src/lab/README.md` says how each is measured from outside the gate.

### G14. Apps are standardised to the gate

> why are we fitting the gate to apps again when apps are supposed to be
> standardized to the gate

(9 December 2026, 20:11 ICT, orchestration chat; G14 in the owner's record.)
The gate is not changed to suit one app. A fault an app shows is first sorted:
the app does something no step list or build script should (then the app is
changed), or the lab lacks a case every Rust project can meet (then the case
goes into the lab, fails there, and only then is the gate changed).

### The branch `qualification/claude`

> Go ahead and fix the gate and tests on your branch. [...] Do whatever you
> proposed and better and get it done

(9 December 2026, 20:32 ICT, to the agent of this branch, one of three branches
that start from the same commit, `58fb676`.) What the branch decides is in
`QUALIFICATION-CLAUDE.md`. Two of its choices change what an app or an
installation sees:

- **Narrower than G3 as built, confirmed by the owner on 10 December (below):
  Cargo's working folders are left to Cargo.** A step's products are checked by size, time,
  mode and SHA-256, as G3 says. The files in `deps`, `build`, `incremental`
  and `.fingerprint` are no longer on the gate's record. Before, they were
  held by size, time and mode. What is given up: a file in `deps` replaced by
  hand is no longer noticed by the gate; Cargo notices it only by its own
  fingerprints. Why: a tool that rewrote its own scratch file there made the
  gate run every step again with nothing changed.
- **No ruling needed: a step is given only the machine's own variables and
  the ones its step list declares.** The step list's `"env"` key and the rule
  that compiler settings are not inherited were already here. The list of
  variables to drop became a list of variables to keep. An app whose build
  needs another variable names it under `"env"`, which is G14.

**10 December 2026, to the same agent.** Two more of the owner's messages
govern what the branch does after its first results.

> Keep going [...] till you have the perfect build pipeline, along with the
> perfect settings for the apps side. Use HeardRight or create a separate
> qualification app [...] Faster than plain cargo, cache reused [...] Compare
> against ssot every step of the way

> Don't worry about the cap. Just get the goal met without looping

(02:20 and 02:52 IST. The second was his answer on being told that reusing
compiled crates between build folders was 28 lines over the cap.) What follows
from them on this branch:

- **The cap is 7,400 for this work** (`src/scope_test.go`; 7,200, then 7,300 first). G7
  stands otherwise: it is still a cap, and the figure is stated.
- **A build folder that has compiled nothing is given the registry crates
  other build folders hold** (`ARCHITECTURE.md`, "Compiled once for the
  machine"). This is how the branch reads D4 ("One per app") and D32 ("1
  compiled per cargo lock unless multiple cargo locks [...] same directory")
  together with the ruling of 5 December that workspaces are not run one after
  the other: each workspace keeps its own build folder, so workspaces still
  build side by side, and the crates they share are compiled once where the
  folder that holds them is free to copy from. Nothing an app or an
  installation sees changes: no key, no setting, no command.
- **A workspace's first build may wait for its repository's.** Asked whether
  a repository's first build may go one workspace first, so the others reuse
  what it compiled, he answered (10 December):

  > Whatever is the best shape. [...] if 2 building first is better overall
  > I'm ok with that as long as it's eventually parallelized

  So a workspace that has never built, whose lock file takes crates from a
  registry, waits while a job of its repository builds and no build folder
  on the machine is free to copy from; then it starts with what that job
  compiled. From its second build on it runs beside the others, as ruled on
  5 December. A workspace that takes nothing from a registry never waits.
  The cap went to 7,300 for this, and later to 7,400 for asking git less.

**10 December 2026, his answers to three questions put to him on this branch:**

- **Release profile: Cargo's default, in every workspace of every app**
  (orthic #32). Chose "Cargo's default (Recommended)" after the measurement
  in `QUALIFICATION-CLAUDE.md` (any LTO: a cold build 1.4 to 2 times as long,
  an edit 5 to 8 times). `STANDARD.md` P1 requires it, and its check refuses
  any `[profile.release]` setting.
- **G3: Cargo's working folders are left to Cargo.** Chose "Keep it
  (Recommended)". Everything a step produces and the gate hands on is still
  checked by SHA-256.
- **D41 on small machines: 80% of the cores, rounded down.** Chose "Keep 80%,
  rounded down". On two cores the gate compiles one crate at a time, and plain
  Cargo with both cores wins a large build there; that is accepted.

**10 December 2026, 16:2x IST: three commands, no manual steps, no signing.** His
words, answering whether Rev 5 of the one-door spec is accepted:

> on any machine, we have 2 kinds of bills [builds] [...] it can be class A and
> compile only on that machine [...] it's 1 command. Either class A or class A
> plus compile. So the agent cannot fudge class A to do compile. There is no
> manual process there. [...] If it is a public repository [...] there can be a
> third script which is the class A compile local compile CI. Again, no manual
> process [...] with no manual signing.

> So no push will create a CI, but that has to be implemented first [...] we
> also need to have the alternative in place

And: "the gate cap doesn't apply to you". What follows on this branch:

- **The third command is `gate ci [path] --to ci`.** In one run: Class A, every
  local step of every workspace, and only if all of that passed for the commit,
  the repository's CI for that commit (`dispatch.go`). It refuses a private
  repository (another machine's work waits for that machine), a commit GitHub
  does not have, and a second dispatch of the same commit; a dispatch whose
  outcome is not known is not sent again. The step list names the workflow
  (`"ci": {"workflow": ..., "ref": ...}`).
- **This repository's CI starts only that way.** `gate.json` at the
  repository's root is the gate's own step list; the workflow has no push
  trigger, takes the commit as its input, runs Class A and the build through
  the gate first in each job, and runs on Windows and macOS only.
- **Signing is out of the build.** Taken out of the gate after `e3a2aed`:
  signed receipts and publication claims, `gate enrol`, `gate verify-receipt`,
  `--nonce`, the install-time key folder, signed owner step lists and
  `GATE_OWNER_KEY` (6,890 lines of Go after, from 7,434; the cap is back to
  7,000). An owner list is still preferred over a commit's `gate.json`, and is
  used unsigned. (Superseded later the same day by "No owner-held lists"
  below: `<GATE_HOME>/owner/` and `GATE_OWNER_ONLY` are gone, and the source
  follows that.) G6 and the receipt parts of R1 are superseded by this.
  Application release signing by a sealed package step (`signs`, `gate
  authorize --operation sign`) stays: it signs an application, not a build.
  RightKit's R2.2 consumer of the receipts has to be retired on RightKit's side
  (rightkit#2200).
- **F3, the standard check floor (Rev 5, section 5).** Built as Rev 5 words it:
  a list missing the shared standard Class A entry, or one whose entry does not
  resolve to the pinned rule set, is refused before compilation; a renamed or
  no-op floor is refused too. The pin is per machine (`floor.json` in the
  gate's home), since the floor's programs are installed there, not in the
  commit. Which program is the floor is `@rightkit/release`'s to name; until a
  machine pins one, nothing is required.
- **80% is for the Dell and the Mac.** The owner, 10 December, 19:56 IST: "80%
  applies purely to my dell and mac, not cloud. I couldn't give a shit if
  cloud is 100%". The gate takes every core on a GitHub Actions runner and on
  Linux (a cloud container), and at most 80% anywhere else. This narrows his
  D41 answer of the same day.
- **A cache miss is logged where he can see it.** His words, the same message:
  "the gate cache miss needs to be somehow logged maybe in GitHub so we can
  see". Each rebuild nothing accounts for (D15) is noted in the gate's log and
  on one issue of the gate's own repository (`ARCHITECTURE.md`, "The rebuild
  stop"). At 21:24 IST: "we don't log normal misses, only issues" and "It
  should be logged against the gate so rustright". The stop itself stays.
- **The build chain is to be measured.** The same message: check and compile,
  "one of them duplicates the other"; "measure sscache and any other
  alternatives [...] We don't need 2 but we do need the best. [...] my dell
  and mac build multiple apps and maximising cache use is one of the pillars
  of the gate work"; "faster linkers". `bench/chain.py` measured each with
  plain Cargo on the qualification app, in CI on three systems. It decides
  nothing; what is adopted is recorded here when it is.
- **No owner-held lists (Rev 5, section 5).** The gate reads only the commit's
  `gate.json`; `<GATE_HOME>/owner/` and `GATE_OWNER_ONLY` are gone. The lab,
  the race and the sample app commit their step lists. A job is still refused
  if the list in force changed after it was queued, which now means the
  machine's floor changed.

**10 December 2026, 22:50 IST: before the gates are consolidated.** The owner's
answers to four questions put to him with the build chain's measurements
(`QUALIFICATION-CLAUDE.md`, "The build chain, measured"), and his words on
whose work RightKit's entry is:

- **One pass for lint and compile: adopted, behind a switch.** "1,2 as
  recommended." A workspace may ask for its compile steps to be run by
  clippy's compiler, so the clippy step and the compile are one pass; off
  unless the step list asks; on for the qualification app first; the race
  holds that the result passes what the two-step build passes.
- **One cache: the gate's own. sccache is dropped.** kache is raced behind the
  gate once; it is kept only if it clearly beats the gate alone. mbx is not
  tried: it keeps a core budget of its own.
  **The race was run on 11 December (CI run 48678133060) and kache is not
  kept.** On macOS the gate with kache behind it took 102.38 s over the nine
  requests against 90.97 s for the gate alone: slower cold (62.26 s against
  50.08 s), faster only on a second repository's first build (10.29 s
  against 15.35 s). On Windows kache's daemon failed the first build
  ("daemon compilation did not complete"), so the gate with kache did not
  build the app at all. The gate's own reuse is the one cache
  (`STANDARD.md` W1); the measurement's step and script are out of the
  repository (`QUALIFICATION-CLAUDE.md`, "kache behind the gate").
- **The CI audit is not continued now.** "3 no, we will fix all repos together
  once we merge the gates". The audit's findings are in `CROSS-REPO.md`.
- **RightKit's entry into the gate is this lane's.** "what is rightkits to
  change? I don't get how it's involved. The entry into the gate that's in
  rihhtkit is in your lane. That's how apps build and that's the
  standardisation I asked for." This branch had treated `rightkit-gate` and
  the checks that read the gate's results as another lane's, and filed
  rightkit#2200 instead of doing the work. That was wrong: they are part of
  this work.
- **Nothing is changed in another repository yet.** "Anything that touches
  other repositories should go in an md and my decisions should be documented
  as well before consolidation." `CROSS-REPO.md` is that file; this section
  is the decisions.
- **The other models' branches may be read.** "I lift the ban and you should
  look at the other repos now. You can absorb what you need to improve your
  own gate or raise conflicts. As did Gemini. I will THEN run a blind
  consolidation with a neutral model". What was absorbed and what conflicts
  is in `CROSS-CHECK.md`.

**10 December 2026, 23:05 to 23:16 IST: one gate from two branches.** The
owner, asked eleven questions where this branch and `qualification/gemini`
differed, and who writes:

- **Tests are Go.** "I asked python tests to be replaced by go. That's the
  right direction. You must rewrite all in go or take gem base and do the
  rest", and for the rest "best shape but go unless [Python] is absolutely
  necessary in some cases". Gemini's source and its Go end-to-end harness are
  the base here from this commit on; each Python acceptance file is deleted
  only when its cases pass in Go. The lab and the race stay Python: they make
  random repositories and time things.
- **Row 1, a rebuild nothing accounts for: logged, and the build goes on.**
  "I think gem is better since work can continue else we get stuck in loops
  again". D15's stop is superseded. **Row 5: it is noted on a GitHub issue**,
  on `bogusyogi/rustright`.
- **Row 3, the second command's name:** "really not something to stress
  about. Either will do". `--to compile` and `--to build` are the same.
- **Rows 2, 6, 7, 8, 9, 10, 11** were put to him with a recommendation each
  (the table is in `CROSS-CHECK.md`). He sent back Gemini's reply ("From
  gem"): "Yes to all — 2, 6, 7, 8, 9, 10, 11 as recommended, and yes to you
  doing the merge and porting the Python acceptance/mutation cases into
  Gemini's Go harness before deleting each Python file, with Gemini reviewing
  and verifying on the Dell afterward", with three details to keep: one
  `ciDispatch` behind both `gate run --to ci` and `gate ci --to ci`; the
  workflow's name held to `^[A-Za-z0-9._-]+\.(yml|yaml)$`; setup folders by
  size, time and mode and single files by SHA-256, with the fail-closed
  checks kept. Both branches agree on these rows; the owner relayed the
  agreement and has not ruled on them in his own words. They are built as
  agreed and are his to overrule.
- **One writer.** "I don't want gem and you do duplicate work any longer".
  This branch writes; Gemini reviews and runs it on the Dell.

## The R2.2 rulings that bind the producer

R2.2 is the owner's plan for moving RightKit's release gate onto this gate. Only
the rulings that bind this repository are here, as rulings.

### R1. All twelve R2.2 recommendations, and the receipt architecture (6 December 2026)

> All twelve recommendations are approved, subject to the following.
>
> Option A is the intended receipt architecture. Go owns signing and
> verification, preserves compatibility and remains fail-closed. Do not restore
> Rust crates, introduce a separate signing program or weaken the trust
> boundary to meet the line cap.
>
> [...] Do not game the line count.
>
> Do not reopen existing architectural rulings or escalate routine
> implementation decisions. Escalate only genuine contradictions, security
> trade-offs, scope changes or decisions that cannot be resolved from existing
> contracts.

Of the twelve, these bind the gate:

- **Line cap (1).** Trim inside the gate first, then a stated increase agreed
  before the work. Signing is not put in a separate program. Settled by R2.
- **Step lists (3).** "The owner signs step lists by hand at first." Replaced
  for app builds by G10 (9 December): each repository's `gate.json`, unsigned.
- **The release door (4).** An operation is allowed only to a process inside the
  job's own process tree, bound to the job, stage and operation, and signing
  only to the sealed release operation (RR-3).
- **Native build tools (10).** No bypass, and counted under the one allowance,
  before a build path that uses them is migrated. Only finer scheduling waits
  for measurement (RR-7).
- **The compiler stand-in (12).** It starts refusing direct compiles at the
  compile switch, on an isolated qualification host first, with no gap between
  the old guard stopping and the new one starting.

What the gate was asked to gain, approved with the twelve:

| Ask | What the gate does |
|---|---|
| RR-1 | Signs the job receipt `rustright.provenance.v1` and the publication claim `rustright.publication-claim.v1`, each in its own domain, with the nonce the verifier compares |
| RR-2 | Remembers enrolment where an agent cannot write, and refuses a list when the key or signature is missing on an enrolled machine |
| RR-3 | Caller-bound authorisation, and signing only by the sealed release operation |
| RR-4 | One final machine-readable result from `gate ci --json`; a refused list's problems in plain output too |
| RR-5 | Validated reuse, before the decision to reuse |
| RR-6 | Observes the same job after a wait times out |
| RR-7 | (a) native tools refused outside the gate and in Class A; (b) counted under the one allowance; (c) finer scheduling only if measurement asks |
| RR-8 | A way to trim the gate's home (G5) |
| RR-9 | Install and cutover instructions for the Dell and the Mac (`INSTALL.md`) |

What R2.2 does not ask of the gate: no RightKit rule moves into it, no GitHub
call, no third signed format, and no change that makes the gate need RightKit.

### R2. The cap for the trust work (6 December 2026)

> cap 7,100 approved, and you may edit scope_test.go for the cap and for the
> commands RR-1 and RR-3 need

Kept by G7.

### R3. The order of the trust and integration work (7 December 2026)

> 1. Close RR-3's sealed-signing authority gap. A repository-controlled
> descendant inside a signing-enabled package step must not be able to sign
> just because it belongs to the process tree. Add a decisive negative
> regression.
> 2. Complete RR-7 (a) and (b): no bypass for native build tools (xcodebuild,
> gradle, cmake, Clang, MSVC), and those tools counted under the machine's one
> allowance. Both must be done before any affected native build path switches
> to RustRight. RR-7 (c) stays measurement-driven.
> 3. [...] Prove that real Go-generated receipts and publication claims are
> accepted by the migrated consumers, preserving the exact commit and tree,
> signed snapshot integrity, Class A evidence, request identity and nonce
> binding. Legacy signature-vector compatibility is not full consumer
> compatibility.

And, the same day: "Do not implement or modify RightKit yourself" and "Report
genuine cross-repository contract contradictions instead of inventing separate
mechanisms."

## 11 December 2026: the release profile is one table, everywhere (Option B)

RightKit's release template (`packages/release/templates/cargo-profiles.toml`, orthic #35) set
`[profile.release]` with `strip = "symbols"`; the ruling of 10 December (orthic #32) allowed no table. Adrian,
11 December, 18:41 IST, chose Option B: every workspace of every app has exactly

```toml
[profile.release]
strip = "symbols"
```

and nothing else of its own (`panic = "unwind"`, Cargo's default, may stay). `lto`, `codegen-units`,
`opt-level`, `debug` and every other profile stay refused. The table is required, not only allowed: a mix of
workspaces with and without it would compile two sets of units and share neither. `gate-standard` P1 holds it.

## 12 December 2026: the gate installs without an administrator (option B)

Until now (E3, 10 December; the installs of 8 and 9 December) the gate and `gate-standard` went where only an
administrator could write, so that no agent could swap in a gate that passes everything. It never caught
anything, and every install needed the owner at the machine: the Mac was left on the old gate because he was not.
Adrian, 12 December 01:49 IST: install in a folder the build account writes, with no UAC and no `sudo`. Against a
swap: the agents' hooks ask the owner before writing the gate's folder, `gate doctor` prints the installed gate's
commit and SHA-256 to compare with the qualified commit, and the floor pins `gate-standard`'s SHA-256. Accepted: a
program of the build account can replace the gate and what records it. When Pulse/Prana's approval (Touch ID)
exists, installs ask through it.
