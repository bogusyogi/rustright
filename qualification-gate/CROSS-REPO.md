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

**State on 11 December.** The gate, on `main` since 11 December (it was `qualification/claude`), is the one to
merge: every test, the lab, the race and all 162 mutations pass on Linux,
Windows and macOS (`CROSS-CHECK.md` section 3 has the runs). What is still
outside it: Gemini's second look at two changes (rustright#15), and the
Dell and the Mac running it. Neither blocks the rulings below.

**Rulings the work waits for.** Each has a recommendation; a yes to the
list is enough.

| # | Question | Recommended |
|---|---|---|
| Q1 | Which checks make up the floor every app must pass (R5)? | `gate-standard` as it is (the build-shape rules of `STANDARD.md`), with RightKit's own scans added by RightKit when it names them. |
| Q2 | HeardRight first (A5): may its patch be pushed and HeardRight built through the gate? | Yes. It is the smallest real app and the patch already meets the standard. |
| Q3 | One pass (lint while compiling) on for every app, or app by app? | On for every app as it is fitted: 13 to 21% less time measured, and the lint still fails the build. |
| Q4 | One Rust release for every app (P2): which? | The latest, 1.100.1 on 11 December 2026, pinned in each app's `rust-toolchain.toml` with `rustfmt` and `clippy`, and raised in every app together from then on. The gate reads Cargo 1.100's build layout and the one before (step 0 below, done), so an app still on 1.99 builds meanwhile. |
| Q5 | Dependencies brought to their latest versions in each app as it is fitted? | Yes, as its own commit in each app (`cargo update`, and a newer major version where one exists), through the gate like any other change. |
| Q6 | Branch protection on each public repository (E1) and an administrator-only install on the Dell and the Mac (E3): who does them? | The owner: both need an administrator, which no agent is. |
| Q7 | The gate's line cap for the merge to `main`. | 7,450 (the source is 7,321 lines after the fixes to the Dell review of 11 December); Gemini held 7,100 before those fixes existed. |

**Order of work.** Each step is one pull request or one machine, and each
is checked by something that already exists.

| Step | What | Items | Done when |
|---|---|---|---|
| 0 | **Done, 11 December.** The gate reads Cargo 1.100's build layout and the one before it (`CROSS-CHECK.md` section 3). A machine's installed gate must be rebuilt from `main` to have it. | this repository | the lab and every test green on 1.100.1 and on 1.99.1; the workflow's pin raised to 1.100.1 |
| 0b | Resources, from the Dell review (1.6): admission on a job's measured peak of memory, a floor of free disk, and a raised open-file limit for builds, as the old broker had. Before large builds are trusted on the Dell and the Mac. | this repository | each has a test; the Mac's 11 October case (two large builds at once) is refused admission |
| 1 | Merge the gate to rustright `main`; its dispatch-only workflow replaces the push workflow | section 3, first row | `gate ci . --to ci` on `main` is green |
| 2 | The Dell and the Mac run the merged gate, with the floor pinned | H1, H2, H3 | `gate doctor` clean on each; the race at 80% recorded |
| 3 | RightKit's door: three commands, no nonce, every stage to the Go gate, receipts retired, the floor named | R1 to R5 | an app reaches all three commands through `rightkit-gate` |
| 4 | HeardRight fitted and built through the gate | A1 to A5 | `gate-standard` says met; first build, same again (nothing runs), one edit |
| 5 | Every other app, one at a time, the same way | A1 to A4, section 3 | the same three for each |
| 6 | Enforcement | E1, E2, E3 | a commit that fails Class A cannot merge, ship or be built outside the gate |
| 7 | RightKit's clean-ups | R6 to R11 | each has its own check in the table |

Steps 3 and 4 can start together. Step 5 waits for step 3 only where an app
reaches the gate through RightKit's door.

**What an app pays and gets, for whoever fits one** (Windows runner, the
qualification app, run 48678133060): first build 47 s against 66 s under
plain Cargo; the same commit again 0.2 s against 4 s; a small edit 3 to 5 s
against 5 to 7 s; a second repository's first build 14 s against 61 s.
The race against plain Cargo was how that was established and is not part
of any app's build; it leaves the gate's own CI after its next run.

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
| A5 | HeardRight: a patch for A1 and A2 was written on 10 December and not pushed (its AGENTS.md needs the owner's approval for pushes). Brought up to the standard as it is on 11 December (the floor entry in place of a copy of the check; Cargo's default release profile; `reads` on every check and step; a setup step with `reads` and `outputs`) and held to `gate-standard`: "app standard: met". Not built through the gate: a HeardRight build also needs the owner's approval. | Kept as a patch only; the owner has the file |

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
owner-held lists at all); D15 unchanged, with each stop now noted on
`bogusyogi/rustright`.
