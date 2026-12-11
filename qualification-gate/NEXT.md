# Handoff: where the gate stands and what to do next

Written 11 December 2026, 09:40 IST, at the end of a long session, for the
chat that takes over. Branch `qualification/claude` of `bogusyogi/rustright`;
one writer on it at a time. The owner is Adrian; he reads on a phone, in IST.

## State

- **Tip `2b0277a`.** The gate's source last changed at `bc616c8`; the commit
  after it touches the test harness and documents only.
- **CI is green at `bc616c8`** on Windows and macOS: run 48705674670, 12
  minutes. The run before it, 48702356674 at `82d7005`, was the first green
  one on the split layout.
- **All 170 mutations are caught** (`go run ./selfcheck mutations` in
  `qualification-gate/src`).
- **The gate passes on its own repository** (`gate ci . --to ci` at
  `bc616c8`). Not rerun at `2b0277a`: do that first (step 1 below).
- **Not merged to `main`.** Not installed on the Dell or the Mac. Nothing has
  been changed in any other repository.

What was done on 11 December, in the order it matters:

1. The lab and the race are Go (`src/lab`, `src/bench`). No Python is left.
2. A review from the Dell of `9c854ca` found real defects; every finding was
   checked and the true ones fixed, each with a test that failed first.
   `CROSS-CHECK.md` section 3 has the table. The biggest: cache keys named
   neither the repository nor the toolchain.
3. The end-to-end tests run at once, except 45 that measure the machine or
   run real Cargo (`alone` in `src/e2e/harness_test.go`).
4. The race is out of CI and kept as a tool. CI is five machines at once.
5. Rust is pinned to 1.99.1 in CI. **The gate does not yet work properly on
   Rust 1.100**: see step 2.

## Next steps, in order

1. **Run the gate on itself at the tip and let it start CI.** From the
   repository's root, with a gate built from the tip:
   `GATE_HOME=<a folder of its own> <gate> ci . --to ci`. Expect about four
   minutes locally and 12 to 18 in CI. Read the run with
   `gh api repos/bogusyogi/rustright/actions/runs/<id>/jobs`.

2. **Make the gate read Cargo 1.100's build layout.** This is the largest
   open piece. Cargo 1.100 keeps what it compiles under
   `build/<package>/<hash>/out`, with no `deps` and no `.fingerprint`
   folder. On it every build passes, but:
   - registry crates are compiled again for each build folder (the copying
     in `seed()` in `broker.go` finds files by the old layout);
   - the lab finds steps run again that nothing changed, after stray files,
     a cancel and a killed runner.

   Evidence: CI run 48700153262 (Rust 1.100.1): two `TestOnce` tests failed
   on Windows and macOS, and the macOS lab had 68 findings in 12 seeds.
   It needs Rust 1.100.1 on the machine that does the work. The owner was
   about to provide the standalone installer
   (`rust-1.100.1-x86_64-unknown-linux-gnu.tar.xz` and its `.sha256`); the
   1.99.1 one he uploaded was verified against its checksum and installed
   under a prefix, then linked with `rustup toolchain link`. Do the same.
   Start with the lab on 1.100.1 (`go run ./lab --gate <gate> --seeds 1-4
   --events 8`): its findings are the work list. Also check `snap()` in
   `src/lab/lab.go`, which reads `deps`, `build` and `examples`. Done when
   the lab and every test are green on 1.100.1; then raise the pin in
   `.github/workflows/consolidated-gate-qualification.yml`.

3. **Resources, before large builds on the Dell and the Mac** (the Dell
   review, 1.6): admission on a job's measured peak of memory (the peak is
   already sampled in `broker.go` and thrown away), a floor of free disk,
   and a raised open-file limit for the steps the gate starts. The old
   broker had all three. Also 1.8: a way to recover from an unreadable test
   record without deleting it by hand.

4. **Fewer `git` starts on a request.** The gate starts 47 `git` programs
   for a two-workspace request. On Windows that is about a second before
   the first job, and it is why two small requests out of 180 tied with
   plain Cargo. Recorded in `QUALIFICATION-CLAUDE.md`, "Where the gate's
   fixed time goes".

5. **Gemini's second look** at the gate's source (rustright#15). The last
   note there asks it to review `bc616c8` or later and to look hardest at
   `context` and `toolchainDir` in `config.go`. No reply yet.

6. **The merge to `main`, then the cross-repository work.**
   `CROSS-REPO.md` opens with "Start here": the rulings the owner still has
   to give (Q1 to Q7) and the order of work. `main` is contained in this
   branch, so moving it is a fast-forward. The cloud session could push
   only to `qualification/claude`: tags and `main` were refused. From a
   machine that can push, once CI on the tip is green:

   ```
   git fetch origin
   git tag archive/main-2026-12-11 origin/main
   git tag archive/qualification-gemini origin/qualification/gemini
   git tag archive/qualification-gpt origin/qualification/gpt
   git push origin archive/main-2026-12-11 archive/qualification-gemini archive/qualification-gpt
   git push origin origin/qualification/claude:main
   ```

   After the tags are pushed the two other branches can be deleted.
   Gemini's audit (`BUILD-AND-CI-AUDIT.md`) is already in this folder,
   unchanged; its other documents are older copies of the ones here. Three
   documents exist only on the GPT branch: `GPT_TAKEOVER_HANDOFF.md`,
   `ONE_DOOR_CONTINUATION.md` and `QUALIFICATION_REPORT.md`.

## Waiting on the owner

- **Merge first, or steps 2 and 3 first?** Recommended: merge first. Apps
  pin Rust 1.99.1 until step 2 is done.
- **HeardRight** (Q2): may its patch be pushed and HeardRight built through
  the gate? Its own rules ask for his express approval for both. The patch
  was never committed anywhere; it has to be written again from
  `STANDARD.md` (a `gate.json` with `reads` on every check and step, the
  standard's check named, Cargo's default release profile) and checked with
  `gate-standard` until it says "app standard: met".
- **The line cap** (Q7): the gate is 7,321 lines under a limit of 7,450;
  Gemini held 7,100 before the review's fixes existed.
- **"Update all dependencies"**: done in this repository. Whether he meant
  the app repositories too was asked and not answered.

## How to check the gate

All from `qualification-gate/src`:

| What | Command | Expect |
|---|---|---|
| Class A | `go run -buildvcs=false ./selfcheck` | three lines, each "pass" |
| Every test | `go test -count=1 -timeout 45m ./...` | about 4.5 minutes on two cores |
| Every mutation | `go run ./selfcheck mutations` | about 25 minutes; "every fix and ruling is held by its test" |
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
