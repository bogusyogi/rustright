# Handoff: where the gate stands and what to do next

Written 11 December 2026, 09:40 IST, at the end of a long session, for the
chat that takes over. Branch `main` of `bogusyogi/rustright` (the only branch since 11 December);
one writer on it at a time. The owner is Adrian; he reads on a phone, in IST.

## State

Reconciled with `CROSS-REPO.md` on 11 December, 14:15 IST. Where the two
differ, that is a mistake: fix both.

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

## Next steps, in order

The order is `CROSS-REPO.md`'s ("Start here", order of work). In this
repository:

1. **A complete mutation pass at the tip** (about 50 minutes on two cores;
   CI runs only three).
2. **Resources** (step 0b there): admission on a job's measured peak of
   memory, with a cautious figure for a workspace never built before; a
   floor of free disk; a raised open-file limit. Also a way to recover from
   an unreadable test record without deleting it by hand (the Dell review,
   1.8).
3. **What the two reviews of 11 December found** (GPT's and Gemini's;
   `CROSS-REPO.md`, "The reviews of 11 December"): each waits for the
   owner's ruling before anything is built.
4. **Fewer `git` starts on a request** (47 for a two-workspace request;
   `QUALIFICATION-CLAUDE.md`, "Where the gate's fixed time goes").
5. **Gemini's second look** at the source (rustright#15): no reply. Its
   review of the plan on 11 December read the source at `main`.

## Waiting on the owner

- **Q1 to Q7** in `CROSS-REPO.md`, and the rulings the two reviews ask for.
- **HeardRight** (Q2): its own rules ask for his express approval to push
  to it and to build it. The patch is written again first, from
  `STANDARD.md`, and checked with `gate-standard`.
- **"Update all dependencies"**: done in this repository. Whether he meant
  the app repositories too was asked and not answered (Q5).

## How to check the gate

All from `qualification-gate/src`:

| What | Command | Expect |
|---|---|---|
| Class A | `go run -buildvcs=false ./selfcheck` | three lines, each "pass" |
| Every test | `go test -count=1 -timeout 45m ./...` | about 4.5 minutes on two cores |
| Every mutation | `go run ./selfcheck mutations` | about 50 minutes on two cores; "every fix and ruling is held by its test" |
| The lab | `go run ./lab --gate <gate> --seeds 1-12 --events 10` | "findings 0" |
| The race (ad hoc) | `go run ./bench --gate <gate> --sides ci,plain` | the gate faster on every request |

Build the gate with `go build -buildvcs=false -o <gate> .`

## Rules that held all session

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

## Things that cost time here, so they do not cost it again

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
