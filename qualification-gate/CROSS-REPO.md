# What this gate needs changed in other repositories

Nothing here has been done in any other repository. The owner, 10 December 2026: "Anything that
touches other repositories should go in an md and my decisions should be
documented as well before consolidation", and "we will fix all repos together
once we merge the gates". His decisions are in `DECISIONS.md`. This file lists
the changes, by repository, with what each depends on. Items marked *(Gemini)*
were found by Gemini (`BUILD-AND-CI-AUDIT.md`, in this folder) and are
repeated here so one file holds the list; items marked *(audit)* come from the
read of every CI run in rightkit and rustright on 10 December.

## Start here

**State on 11 December, 14:15 IST.** This file is the one place for the state,
the plan and the handoff (`NEXT.md` was folded into it on 11 December).

- **`main` is the only branch.** Tip `220eb1a` when this was written.
- **CI is green at `220eb1a`** on Windows and macOS, Rust 1.100.1: run
  48742796425, 24 minutes. The run before it, 48736309507 at `bdb6236`,
  was the first green one on Cargo 1.100's build layout.
- **The gate reads Cargo 1.100's build layout and the one before it.**
  Every test and the lab were also run on Rust 1.99.1 on the cloud machine.
- **Mutations: 175.** The last complete pass caught all 170 there were then
  (before the Cargo 1.100 change). Since then: the five new ones are
  caught; a pass on the changed source was stopped after 35 when it found
  one not caught (the ranking in `seed()`), which was fixed at `220eb1a`
  and is caught again. **A complete pass at the tip has not been run.**
- **The gate passes on its own repository** at `220eb1a`
  (`gate ci . --to ci`).
- **The source is 7,368 lines** (`wc -l` on the non-test Go files in
  `src`), under a limit of 7,450.
- **Not installed on the Dell or the Mac** from `main`. The Dell has an
  older build. Nothing has been changed in any other repository.
- **HeardRight's patch does not exist.** It was written on 10 December and
  never committed anywhere. It has to be written again.

**Rulings the work waits for.** Each has a recommendation; a yes to the
list is enough.

| # | Question | Recommended |
|---|---|---|
| Q1 | Which checks make up the floor every app must pass (R5)? | `gate-standard` as it is (the build-shape rules of `STANDARD.md`), with RightKit's own scans added by RightKit when it names them. |
| Q2 | HeardRight first (A5): may its patch be pushed and HeardRight built through the gate? | Yes, as the first app. Its patch has to be written again first (it was never committed) and held to `gate-standard`; then one bounded trial on both machines. |
| Q3 | One pass (lint while compiling) on for every app, or app by app? | On for every app as it is fitted: 13 to 21% less time measured, and the lint still fails the build. |
| Q4 | One Rust release for every app (P2): which? | The latest, 1.100.1 on 11 December 2026, pinned in each app's `rust-toolchain.toml` with `rustfmt` and `clippy`, and raised in every app together from then on. The gate reads Cargo 1.100's build layout and the one before (step 0 below, done), so an app still on 1.99 builds meanwhile. |
| Q5 | Dependencies brought to their latest versions in each app as it is fitted? | Yes, as its own commit in each app (`cargo update`, and a newer major version where one exists), through the gate like any other change. |
| Q6 | Branch protection on each public repository (E1) and an administrator-only install on the Dell and the Mac (E3): who does them? | The owner: both need an administrator, which no agent is. |
| Q7 | The gate's line cap for the merge to `main`. | 7,450 for now: the source is 7,368 lines, 82 under it. Step 0b will not fit in 82 lines, so the cap is set again when 0b lands, by what 0b needed. |

**Order of work.** Each step is one pull request or one machine, and each
is checked by something that already exists.

| Step | What | Items | Done when |
|---|---|---|---|
| 0 | **Done, 11 December.** The gate reads Cargo 1.100's build layout and the one before it (`CROSS-CHECK.md` section 3). A machine's installed gate must be rebuilt from `main` to have it. | this repository | the lab and every test green on 1.100.1 and on 1.99.1; the workflow's pin raised to 1.100.1 |
| 0b | Resources, from the Dell review (1.6): admission on a job's measured peak of memory, a floor of free disk, and a raised open-file limit for builds, as the old broker had. Before large builds are trusted on the Dell and the Mac. | this repository | each has a test; the Mac's 11 October case (two large builds at once) is refused admission |
| 1 | **Done, 11 December.** The gate is on rustright `main`, the only branch; its workflow starts only when the gate asks. | section 3, first row | `gate ci . --to ci` on `main` is green (run 48742796425) |
| 2 | The Dell and the Mac run the gate from `main`. **The floor is not pinned yet**: a machine that pins it refuses every step list that does not name the standard check, which is every app until it is fitted, and this repository. | H1, H2 | `gate doctor` clean on each; the gate passes on this repository on each; the race at 80% recorded |
| 3 | RightKit's door: three commands, no nonce, every stage to the Go gate, receipts retired, the floor named | R1 to R5 | an app reaches all three commands through `rightkit-gate` |
| 4 | HeardRight fitted and built through the gate | A1 to A5 | `gate-standard` says met; first build, same again (nothing runs), one edit |
| 5 | Every other app, one at a time, the same way | A1 to A4, section 3 | the same three for each |
| 6 | Enforcement, and the floor pinned on each machine once every app there names the standard check | E1, E2, E3, H3 | a commit that fails Class A cannot merge or ship; what "cannot be built outside the gate" can mean is one of the rulings below |
| 7 | RightKit's clean-ups | R6 to R11 | each has its own check in the table |

Steps 3 and 4 can start together. Step 5 waits for step 3 only where an app
reaches the gate through RightKit's door.

**What an app pays and gets, for whoever fits one** (Windows runner, the
qualification app, run 48678133060): first build 47 s against 66 s under
plain Cargo; the same commit again 0.2 s against 4 s; a small edit 3 to 5 s
against 5 to 7 s; a second repository's first build 14 s against 61 s.
The race against plain Cargo was how that was established and is not part
of any app's build; it leaves the gate's own CI after its next run.

**In this repository, in order** (step 0b and the rulings in the table above come first for anything outside it):

1. **A complete mutation pass at the tip** (about 50 minutes on two cores;
   CI runs only three).
2. **Resources** (step 0b there): admission on a job's measured peak of
   memory, with a cautious figure for a workspace never built before; a
   floor of free disk; a raised open-file limit. Also a way to recover from
   an unreadable test record without deleting it by hand (the Dell review,
   1.8).
3. **What the two reviews of 11 December found** (GPT's and Gemini's;
   "The reviews of 11 December", below): each waits for the
   owner's ruling before anything is built.
4. **Fewer `git` starts on a request** (47 for a two-workspace request;
   `QUALIFICATION-CLAUDE.md`, "Where the gate's fixed time goes").
5. **Gemini's second look** at the source (rustright#15): no reply. Its
   review of the plan on 11 December read the source at `main`.

**Waiting on the owner.**

- **Q1 to Q7** above, and the rulings the two reviews ask for.
- **HeardRight** (Q2): its own rules ask for his express approval to push
  to it and to build it. The patch is written again first, from
  `STANDARD.md`, and checked with `gate-standard`.
- **"Update all dependencies"**: done in this repository. Whether he meant
  the app repositories too was asked and not answered (Q5).

## The reviews of 11 December

GPT and Gemini each reviewed this file, `STANDARD.md` and Gemini's audit
against `main`. Both said: the gate compiles correctly, and the plan claims
more than is built. What both found, checked against the source where it
could be, and what each needs. Nothing here is built until the owner rules.

| # | Finding | Checked | Needs |
|---|---|---|---|
| V1 | The floor is pinned too early (step 2). | True: `applyFloor` in `config.go`. | Fixed above: pinned last. |
| V2 | `floor.json` and the gate's results are in `<GATE_HOME>`, which the account that builds can write; with no `floor.json` there is no floor. E2 and E3 rest on both. | True. | A ruling: the floor read from a folder only an administrator writes; `right-release` asks the gate itself, not a file. |
| V3 | Clearing `RUSTC_WRAPPER` compiles outside the gate. | True, and written in `standin.go`. | A ruling: Gemini says call it a guard against accidents and rely on E1 and E2; GPT wants the operating system to stop it. |
| V4 | The workflow is started on `main` with the commit as an input, so its check may not attach to a pull request's commit; anyone signed in can start it by hand. | Not checked. | A trial on a real pull request before E1 is claimed; if it fails, the workflow posts a status on the commit it checked out. |
| V5 | `gate-standard` checks less than `STANDARD.md` says: that a toolchain file exists, not which release; the one named workflow, not every workflow; and it fails a repository with no Rust. | Not checked line by line. | The checker and the page made to agree (Q1). |
| V6 | Resources: two first builds have no measured peak, so admission needs a cautious figure for an unknown workspace. | True; not built. | Step 0b. |
| V7 | One pass (Q3): measured on the qualification app only. | True. | Once per app: a lint planted in each kind of target fails the build. |
| V8 | Dependencies (Q5): newer major versions mixed into fitting an app hide which change broke it. | A judgement. | Compatible updates with the fitting; major versions each their own change. |
| V9 | The installed gate cannot be told from another build: every one says 0.5.0. | True. | The commit built in and printed by `gate doctor`. |
| V10 | If the gate breaks on a release day, `INSTALL.md` says unblock Cargo, which E2 then refuses to ship. | True as written. | A ruling: fix forward only (GPT), or the last good gate kept beside the new one (Gemini). |
| V11 | Apps with no row here: Zapfast, Photocraft, Gridcraft, Ember, SellRight, and the private apps by name. RightPass already has a `gate.json`. RightKit's publish workflow has changed since R6 was written. | Not checked: other repositories. | Each named as fitted, or left out on the owner's word; R6 read again. |
| V12 | Twelve fixes on the old branches were never brought over (`CROSS-CHECK.md` section 2). | True that they are listed there. | Each kept or dropped, in writing. |
| V13 | The workflow builds the gate before its Class A runs. | True: the gate that runs Class A has to be built first. | Said plainly in the workflow, as the one exception. |
| V14 | A rebuild nothing accounts for in a private repository is noted on a public issue with the repository's name, commit and crates. | True. | **Ruled, 11 December, 14:07 IST: not an issue.** The fault is the gate's; the note stays as it is. |

## 0. Enforcement that is not a file an agent can edit

The owner, 10 December 2026, 23:53 IST: "We need to make sure the gate and
standardisation's thing is enforced, not just by a file which can be bypassed".
On the Dell and the Mac, the block on compiling outside the gate is a line of
Cargo's configuration: it prevents accidents, and an agent that edits it gets
round it. The standardisation is not complete until these three hold:

| # | Where | What | Why an agent cannot skip it |
|---|---|---|---|
| E1 | GitHub, each public repository | The dispatch-only workflow runs Class A through the gate before anything is built, and branch protection requires its check to merge to the default branch. | Branch protection is changed only by a repository administrator. |
| E2 | `right-release`, every app | It builds or uploads an installer only for a commit whose gate result on that machine says pass for the package stage, read from the gate's own `result.json`, not from a file in the repository. | Nothing ships that did not pass; this covers private repositories, which have no CI. |
| E3 | The Dell and the Mac | The gate program and `floor.json` are installed where only an administrator can write; agents run as an account that is not one. | The program and the pinned check cannot be replaced from an agent's shell. |

## 1. RightKit: the entry into the gate (`@rightkit/release`)

Apps reach the gate through `rightkit-gate` (`packages/release/bin/rightkit-gate.mjs`),
which sends a stage either to the Go gate (`gate/go-door.mjs`) or to the old
JavaScript gate (`gate/legacy-main.mjs`). The owner: "The entry into the gate
that's in rihhtkit is in your lane. That's how apps build and that's the
standardisation I asked for."

| # | Change | Why | Depends on |
|---|---|---|---|
| R1 | The door offers the three commands and nothing else: `--to check`, `--to compile`, `--to ci`. `ci` maps to `gate ci --to ci`. | The owner's three commands (10 December). The door's stage map today is check, compile, package, with no `ci`. | The merged gate's command names (a conflict between branches: `CROSS-CHECK.md`) |
| R2 | The door stops passing `--nonce`. | The gate signs nothing and now refuses the option as unknown: a caller that passes it gets a usage error. | Merged gate |
| R3 | Every stage goes to the Go gate; `SWITCHED_STAGES` (today only `check`) and `legacy-main.mjs` are retired. | One door. Today compile and package still run the old gate. | R1, and the Dell and Mac running the merged gate |
| R4 | The checks of signed receipts are retired: `receipt-signature.mjs`, `gate-release-admission.mjs`, `app-acceptance-admission.mjs`, `qualification-verify.mjs`, `ci-compile-admission.mjs`, `clippy-route.mjs`, `pack-digest.mjs`, `scripts/ci/test-support/provenance-signer.mjs`, and their use in `.github/workflows/publish-direct.yml`. Admission reads the gate's unsigned `result.json` (status, outcome, commit, workspace, steps). | No signing in the build or CI. Filed as rightkit#2200 before the owner said this lane does it. | Merged gate |
| R5 | RightKit names the standard Class A check: one program at a pinned version, with its SHA-256, that every app's `gate.json` runs as `{"id": "standard", "standard": true}`. Each machine's `<GATE_HOME>/floor.json` pins it. | Rev 5, F3. The gate holds a list to the floor only where a machine pins one; until RightKit names the program nothing is required. `gate-standard` (`src/standard`, Go, nothing needed on the machine but git) in this repository is the candidate for the build-shape rules; RightKit's own scans are the rest. For the consolidation: the same rules as a `gate standard` command would make the floor the gate binary itself, with no second program to ship or pin. | Owner: which checks make up the floor |
| R6 | `publish-npm-owner.yml` is closed, or made to require a green Class A on the commit. | *(audit)* 20 of its 22 publishes went out on commits whose own Class A had failed; 17 were `packages/release`. | None |
| R7 | Class A in `ci.yml` took a median of 998 s from 8 December (10 to 200 s before). Find the cause. | *(audit)* Cause not established. *(Gemini)* names `hygiene` installing Rust, Zig and Go and compiling Go with `cache: false`, and caches turned off on push. | None |
| R8 | Checks that need no compile move into Class A: the recipe hash, the lockfile closure, the version pin conflict, "version already on crates.io". | *(audit)* Found only after a full build in the runs read. | None |
| R9 | `publish-direct` stops retrying uploads that cannot succeed. | *(audit)* 179 failed retries against 5 publish runs that never uploaded. | None |
| R10 | `scripts/preflight.mjs` runs in local Class A, not first in CI. | *(Gemini)* | R5 |
| R11 | CI templates (`@rightkit/ci` rust-hybrid): no `sccache`, no `RUSTC_WRAPPER`; the workflow has no push trigger and is started by `gate ci --to ci` with the commit as its input; Class A and the build go through the gate first in each job. | The gate owns `RUSTC_WRAPPER`; sccache is dropped (owner, 10 December); no push starts CI. *(Gemini)* found `RUSTC_WRAPPER=sccache` passed into the gate in rightpass and playright. | R1 |

## 2. Every app repository (the app standard)

`STANDARD.md` is the standard and `gate-standard` (`src/standard`) its check. Per app:

| # | Change | Why |
|---|---|---|
| A1 | A committed `gate.json` that meets the standard: `reads` on every check, workspace and setup step, never `"."`; setup steps declare `outputs`; every compile `--release --locked`; Cargo's default release profile; no build script that watches the commit; a pinned toolchain. | Owner's answers of 10 December; measured costs are in `STANDARD.md`. *(Gemini)* found `reads: ["."]` on nearly every check in legion and playright. |
| A2 | The standard check in `checks` (as the floor entry once R5 is done). | Rev 5, F3 |
| A3 | `"ci": {"workflow": ..., "ref": ...}` in `gate.json`, and a workflow with no push or pull-request trigger that takes the commit as input. Public repositories only. | The third command. The owner: "no push will create a CI, but that has to be implemented first": the dispatch path is proven on a repository before its push trigger is removed. |
| A4 | No step compiles twice: no `cargo check` beside clippy; no `cargo build` inside `b` and again in `build`; test steps pass `--lib --bins --tests` so they compile nothing. Where the owner's one-pass switch is on, no clippy step at all. | Measured: clippy is 38% of a first build and shares nothing with the compile. *(Gemini)* names playright's duplicated build and rightpass's clippy after two builds. |
| A6 | The pinned Rust release and the dependencies at their latest (Q4, Q5): `rust-toolchain.toml` names the one release every app uses, with `rustfmt` and `clippy`; `cargo update` as its own commit. | The owner, 11 December: "are we on the latest rust version and latest version of every dependency? If not, update." A unit built by another compiler is not reused between apps (`STANDARD.md` P2). |
| A5 | **The patch does not exist any more: it was never committed and has to be written again.** What it was: HeardRight: a patch for A1 and A2 was written on 10 December and not pushed (its AGENTS.md needs the owner's approval for pushes). Brought up to the standard as it is on 11 December (the floor entry in place of a copy of the check; Cargo's default release profile; `reads` on every check and step; a setup step with `reads` and `outputs`) and held to `gate-standard`: "app standard: met". Not built through the gate: a HeardRight build also needs the owner's approval. | To be written again |

Candidates measured or proposed, not adopted: a faster linker on Windows
(`lld-link`; no difference on the small qualification app here, 20 to 40% on
the Dell by Gemini's measurement), `cargo-machete` in Class A and
`cargo-hakari` to align dependency features between apps *(Gemini)*.

## 3. Other workflows the audits name

| Repository | Change | Source |
|---|---|---|
| rustright `main` | The workflow has no Class A step and builds on three systems on every push. Merging the consolidated gate replaces it with the dispatch-only workflow; the stale lab workflows on other branches go. | *(audit)*, *(Gemini)* |
| legion | macOS is signed and published without installed qualification (Windows has it); `linux-audit-artifact.yml` builds without Class A; `ci.yml` compiles on documents-only changes; a 20-minute test suite sits inside Class A. | *(audit)* from workflow files only; *(Gemini)* |
| swiftright | `ci.yml` and `release-candidate.yml` have no Class A job; macOS published without installed qualification. | *(audit)* from workflow files only; *(Gemini)* |
| rightpass, playright | No `gate.json` on the default branch; workflows that run when Class A fails; a build duplicated between `b` and `build`. | *(Gemini)* |

Run history for the ten public repositories other than rightkit and rustright
was not reachable from this session and is not verified here.

## 4. The Dell and the Mac

| # | Change | Why |
|---|---|---|
| H1 | Install the merged gate; remove `GATE_OWNER_KEY`, `GATE_OWNER_ONLY`, the key folder and the owner lists from each launcher (`INSTALL.md`'s notice lists them). | Signing and owner lists are out of the gate. |
| H2 | `gh` signed in for the account the gate runs as. | The third command, and the note of a rebuild nothing accounts for, both go through `gh`. |
| H3 | `<GATE_HOME>/floor.json` once R5 names the check. | Rev 5, F3 |
| H4 | Candidates *(Gemini)*: `lld-link` in the Dell's Cargo config; the gate's home on a Dev Drive with Defender exclusions; `spctl developer-mode enable-terminal` on the Mac. | Not measured on this branch |

## 5. Orthic (the rulings register)

Rulings changed or narrowed on 10 December that the register should carry:
D10 (receipts trusted) superseded; D41 (80% of the cores) applies to the Dell
and the Mac only; G6 and the receipt parts of R1 superseded; G10 extended (no
owner-held lists at all); D15's stop superseded (`DECISIONS.md`, 10
December, 23:05 to 23:16): a rebuild nothing accounts for is logged and
noted on `bogusyogi/rustright`, and the build goes on.

## 6. How to check the gate

All from `qualification-gate/src`:

| What | Command | Expect |
|---|---|---|
| Class A | `go run -buildvcs=false ./selfcheck` | three lines, each "pass" |
| Every test | `go test -count=1 -timeout 45m ./...` | about 4.5 minutes on two cores |
| Every mutation | `go run ./selfcheck mutations` | about 50 minutes on two cores; "every fix and ruling is held by its test" |
| The lab | `go run ./lab --gate <gate> --seeds 1-12 --events 10` | "findings 0" |
| The race (ad hoc) | `go run ./bench --gate <gate> --sides ci,plain` | the gate faster on every request |

Build the gate with `go build -buildvcs=false -o <gate> .`

## 7. Rules for whoever works here

- `rustright` is public: no private plans, no machine names, no credentials
  in a commit.
- Nothing changes in another repository before it is written in
  `CROSS-REPO.md` and the owner has ruled.
- A fault is shown by a failing test or a lab finding before the gate is
  changed for it, and each fix gets a mutation in
  `src/selfcheck/mutations.json`.
- No push starts CI. CI is started only by `gate ci . --to ci`.
- The owner does not want the chat held by waiting. Start long runs in the
  background, do not sleep in the foreground, and tell him plainly what is
  and is not done.
- Tests and tools are Go. No Python.

## 8. Things that cost time, so they do not cost it again

- The cloud machine cannot reach `static.rust-lang.org` or Go's download
  host. A newer Rust has to be given to it as a file; a newer Go could not
  be installed at all, so Go 1.27.5 is proven only in CI (this machine has
  1.24.7).
- `gh` there reaches only `bogusyogi/rustright`, and only through the REST
  API: `gh api ...`, not `gh issue comment`.
- Go's build cache grew to 16 GB and filled the disk; `go clean -cache`.
- A test that holds a lock file must open it close-on-exec, or another
  test's service inherits it (fixed in `proc_alive_unix_test.go`).
- The machine signs every commit; a test's repository turns that off
  (`newBox` in `harness_test.go`).
