# The lab: the gate against plain Cargo

The gate exists for three things (`DECISIONS.md`, G13):

1. less compile time: nothing unchanged is built again;
2. no compile used to find what a cheap check finds;
3. the most parallel work inside the machine's allowance.

The lab holds the gate to those three on repositories it has never seen, and
it needs no expected results written by hand. Plain Cargo is the referee.

## How it works

For one seed, `lab.go` makes a random Rust repository (`world.go`) and a random
list of events (`events.go`). Each event is done twice:

- **the referee**: plain Cargo, in an ordinary checkout that is moved from
  commit to commit and keeps its build folder. The workspaces share a checkout and
  intermediate directory, with separate final output directories.
- **the gate**: the same commit asked of the gate.

After each event the gate must have:

| # | What is held | Purpose |
|---|---|---|
| 1 | had the compiler write exactly what plain Cargo wrote: nothing more (work repeated), nothing less (something stale kept) | 1 |
| 2 | handed on programs that print what the commit's programs print | 1 |
| 3 | run no step at all when nothing any step reads has changed | 1 |
| 4 | answered the same request again with nothing run and nothing written | 1 |
| 5 | started no compiler for a commit whose Class A fails, and none in the test lane | 2 |
| 6 | never had more compiles running at once than its budget, and on a budget of two or more had two at once in a first build | 3 |
| 7 | queued a second commit and a third request, not refused them | 3 |
| 8 | left no compile running after a job was cancelled or its runner killed, and started none more than two seconds after a cancel | 3 |
| 9 | compiled no crate from a registry twice in one request, and none for a build folder that had compiled nothing while another build folder held it | 1 |

Nothing here is the gate's own report. Compiles are counted by a program named
`rustc` that the lab puts in front of the real compiler (`shim.rs`), which
notes when each compile starts and ends, and by reading the build folders from
the disk. Each crate in a world has a number and each program prints the sum of
the numbers it was built from, so what a program prints says which sources it
came from.

## The worlds

Every world has, in small, the shapes the gate has met in real work:

- two workspaces that share a crate by path (most seeds);
- a procedural macro;
- a build script that reads a folder and a declared variable;
- a build script that reads a local stamp and embeds its length (some seeds).
  The standard rejects scripts that watch Git, including inside the lab.
- a setup step that generates a file a crate embeds, as a frontend build does;
- a doctest, a crate used only by another crate's tests, a feature, an example,
  an integration test;
- a package made by a native build tool;
- a folder of documents that no step reads;
- two crates from a registry (a folder beside the repository that stands in
  for crates.io), used by both workspaces, one with a build script, and in
  some seeds asked for with another feature by the second workspace.

Holding 9 is checked by unit: the shim notes the file-name hash Cargo gives
each compile (`-C extra-filename`), which is the unit's identity. The lab compares
writes to the shared `cargo-build` directory once and each workspace's
private outputs separately.

## The events

| Event | What happens |
|---|---|
| edit | one crate's source, a build script's input, or the frontend's source changes |
| documents | a commit that changes only files no step reads |
| empty | a commit with the same tree |
| tag | a tag is put on the commit already built |
| back | an earlier commit is asked for, then the latest again |
| stray | a tool leaves files in the build folder, rewrites and removes its earlier ones, and touches Cargo's own notes |
| lost | the built program is deleted from the build folder |
| damaged | a stored package is overwritten, same size and time |
| Cargo's folder | files go missing from Cargo's working folder, then an edit |
| flavour | a variable the step list declares changes |
| noise | an edit while the caller's shell holds variables no step declares (`CARGO_PROFILE_RELEASE_OPT_LEVEL` among them) |
| Class A | a commit that fails the format check, then the commit that repairs it |
| swap | the gate is replaced by a new build of itself |
| trim | everything the gate holds is three weeks old but asked for today; then `gate trim`, the same request, and an edit |
| feature | a default feature is switched |
| queue | a second commit while the first is building, and a check of a third (resident seeds) |
| cancel, kill | a job is cancelled, or its runner killed, in the middle of its compiles, then asked again (resident seeds) |
| late | the other workspace arrives during a wide build. Both must compile without sharing the lane simultaneously |
| cold | one workspace is not asked for in three weeks and `gate trim` removes it; then an edit. Its build folder starts with nothing compiled |

About four seeds in ten run the resident services (`gate serve`, `gate
broker`); the rest use one process per request (`gate ci`).

## Running it

```
cd qualification-gate/src && go build -o gate . && go build -o gate-standard ./standard
go run ./lab --gate ./gate --standard ./gate-standard --seeds 1-20 --events 10
```

It needs Go, Git, CMake and a Rust toolchain with clippy and rustfmt. (The
lab was Python until 11 December 2026. It is Go now, as the gate and its tests
are. A seed does not make the world it made in Python: the two draw their
numbers differently.)
A seed takes about a minute on two cores. Exit 0: every seed held. Exit 1:
findings, each printed with its seed, step and event. Exit 2: the lab itself
broke, which is a fault in the lab and not a finding about the gate.

A finding replays with its seed:

```
go run ./lab --gate ./gate --standard ./gate-standard --seed 18 --events 10 --keep
```

`--keep` leaves the seed's folder (the repository, both sides' build folders,
the gate's home and `compiles.log`) for reading.

## How a new case gets in

A fault found anywhere, on an app or by a reviewer, is added here as an event
or as a shape in the worlds, never as an expected result. Once it is an event
it is tried against every world and in every order from then on. A finding
that cannot be made to fail here is not yet a finding about the gate.

## What it has found

- **11 December 2026, seed 5 of the Go lab.** A declared variable changed on a
  commit the gate's copy had to move to. The setup step ran again, as it
  must, but the gate had removed what the step left before it ran. The step
  wrote the same bytes with a new time, and Cargo compiled the crate that
  embeds the file. Plain Cargo compiled nothing. Fixed in `setup.go`: what a
  setup step left goes on a move only when the step's inputs differ; held by
  `TestSetupThatRunsAgainForAVariableRunsOverWhatItLeft` and two mutations.

## Held against broken gates

On 11 December the Go lab was run (4 seeds, 8 events each) against twelve
gates built with one fix removed each, taken from `selfcheck/mutations.json`.
It is not the lab's work to catch every mutation: each has a Go test that
does. This shows which kinds of fault the worlds and events reach.

| The gate was broken so that | The lab said |
|---|---|
| what a setup step left is never kept on a move | `extra-compile` (17) |
| a build folder that has compiled nothing is given nothing | `compiled-twice`, `compiled-what-was-there` |
| a file given to a build folder loses its time | `compiled-twice`, `compiled-what-was-there` |
| an older commit is answered from what a newer one stored | `stale-kept`, `wrong-program` |
| a package whose content changed is still handed on | `wrong-program` |
| the same request again runs Cargo | `reran-unchanged` (42) |
| each job has compile places of its own | `over-allowance` |

Five were not reached, because no world has the shape: a test step that
tries to compile, a step with narrower `reads` than its workspace, a file
left in the gate's copy of the commit, a file there whose time alone
changed, and a cancel that is not taken (the worlds' builds end within the
two seconds the lab allows a cancel; the lab does hold that no compile
starts after that). Each of the five is held by its own test in `src/e2e`.

## What the lab does not do

- It does not measure processor use. It counts compiles running at once
  against the budget; on a machine with two cores the budget is one.
- Two jobs compiling at once need a budget of two, which needs three cores.
  The hosted runners have that; a two-core machine does not.
- It says nothing about Windows or macOS until it has run there. The CI job
  `lab` runs it on all three.
- It does not test hostile code. A step that sets out to deceive the gate is
  outside the three purposes.

## Finding the time in a run

CI retains one `lab-<OS>-<seeds>` artifact per lab job. Use `--report <path>` to get the same JSON locally. Read `windows` in order. Group by Seed and Event, including event 0 for the first build. One event may have several comparisons, an interrupted request and its retry. Side distinguishes cargo, gate and repeat. A repeat is timed separately from the gate total. All window durations are milliseconds.

* Millis includes lab bookkeeping and any intentional HarnessWaitMillis after a cancellation. A resident submission ends when the gate replies. A one-shot submission waits for completion. Requests preserves each reply, including the Class A measurement when present.
* Jobs show queue time from creation to dispatch, start and end relative to the window and commands by name and status. Missing queue or Class A data is null. BusyMillis counts overlapping job intervals once. A queued job can wait while another runs. Command durations, Git time and Class A can overlap. Never add these to BusyMillis.
* Git maps top-level Git command names to starts, exits and cumulative milliseconds inside Git, from Git Trace2. This excludes launch overhead and nested children as separate counts. ReferenceGitWallMillis includes the reference checkout's Git launches. ReferenceCommandMillis covers its actual build and test commands. A killed Git process may have no exit. Raw traces stay in the synthetic lab and are removed after parsing. CI uploads only the report.
* Compare ordinary edits first on the same seed on both hosts. Inspect cancellation, kill and failed admission separately because the gate deliberately does extra work. The lab checks correctness under faults. Its elapsed totals cannot predict a product build.

The goal is less than five minutes of active test time while preserving the full qualification suite. Report runner wait separately. A timeout is a safety limit and conveys no performance result.
