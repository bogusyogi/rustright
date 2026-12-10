# The branch `qualification/claude`

One of three branches that start from the same commit, `58fb676` (9 December
2026), each made by a different model without sight of the others. This page
says what this one did, what is shown and where, and what is not done.

## The approach

The gate is for three things (`DECISIONS.md`, G13): less compile time, no
compile used to find what a cheap check finds, and the most parallel work
inside the allowance. Until now it was qualified by cases written one at a
time, each after a real workspace had shown a fault. That list has no end.

This branch adds a referee instead: `lab/`. It makes random repositories and
random events, does each event with plain Cargo and with the gate, and
compares what was compiled, what was handed on and how many compiles ran at
once. Nothing is expected by hand, and no app is involved (G14). A fault is
fixed in the gate only after the lab fails on it, and then by changing how the
gate is built, not by adding a case to it. `lab/README.md` has the details.

## Faster than plain Cargo (10 December)

On the owner's words of 10 December ("Faster than plain cargo, cache reused,
[...] Compare against ssot every step of the way"; `DECISIONS.md`, "The branch
`qualification/claude`").

**The race** (`bench/bench.py`) builds the qualification app
(`bench/qualapp.py`: three workspaces, 42 crates from crates.io, one of them
laid out as a Tauri app) through a series of commits, once through the gate
and once with plain Cargo in an ordinary checkout, the same commands and the
same checks on both sides, and times nothing but the requests. Seconds for
each request:

Gate source `254e358`, on the hosted runners. `ci` is the gate in one
process (`gate ci`), `resident` with its two services running; `plain` is
plain Cargo with every core, `budget` plain Cargo held to the gate's number of
compiles (`CARGO_BUILD_JOBS`). Seconds for each request:

| Request | Linux, 4 cores (budget 3) | | | Windows, 4 cores (budget 3) | | | macOS, 3 cores (budget 2) | | |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| | **gate** | plain | budget | **gate** | plain | budget | **gate** | plain | budget |
| cold: the first build | **31.7** | 40.2 | 44.1 | **82.1** | 102.2 | 113.8 | 84.3 | 83.1 | 108.0 |
| again: the same commit | **0.02** | 1.37 | 1.38 | **0.25** | 5.00 | 4.91 | **0.08** | 3.47 | 5.05 |
| docs: only documents changed | **0.02** | 1.37 | 1.40 | **0.26** | 5.02 | 4.92 | **0.07** | 3.30 | 4.95 |
| leaf: an edit to the program | **1.13** | 2.06 | 2.13 | **5.14** | 6.92 | 7.17 | **3.43** | 5.78 | 6.66 |
| root: an edit to the library all use | **8.36** | 10.44 | 10.77 | **23.6** | 26.7 | 28.8 | 22.1 | 19.4 | 23.9 |
| tools: an edit in the second workspace | **1.55** | 2.54 | 2.58 | **6.11** | 7.90 | 7.79 | **3.52** | 5.52 | 7.09 |
| front: an edit to the frontend | **1.05** | 1.40 | 1.38 | **4.53** | 5.02 | 4.62 | **3.08** | 4.55 | 4.45 |
| both: an edit in two workspaces | **1.91** | 3.20 | 3.35 | **8.73** | 11.08 | 9.40 | **4.80** | 7.04 | 9.21 |
| second: another app, same dependencies | **8.44** | 39.95 | 43.57 | **27.5** | 121.7 | 106.7 | **27.8** | 69.6 | 98.6 |
| **all requests** | **54.1** | 102.5 | 110.6 | **158.3** | 291.5 | 288.1 | **149.2** | 201.7 | 267.9 |

With the services running (`resident`) macOS took 79.4 s cold and 20.1 s for
the library edit. Hosted runners vary from run to run: plain Cargo's
library edit on macOS took 17.2, 22.2 and 19.4 s in three runs.

On this machine (Linux, two cores, so a budget of one), at `f8f9b21`: all
requests 210.6 s through the gate, 237.8 s plain, 424.8 s held to one
compile; cold 120.2 s against 92.6 s plain, and the library edit 34.9 s
against 23.8 s.

**Where the gate wins.** A request it has answered before, a commit that
changes only documents, and any request whose work is already done: it runs
nothing, where plain Cargo runs every step to find that out. A second app
with the same dependencies: its crates from crates.io are not compiled
again (below). An edit in one workspace: the others run nothing.

**Where plain Cargo wins, and why.** On Linux and Windows with four cores,
nowhere. On macOS with three cores the gate may run two compiles at a time,
because 80% of three is 2.4 (D41); plain Cargo runs three. Where one request
compiles many crates, the cold build and the edit to the library everything
uses, that third core is worth more than what the gate saves: 1.5% and 14%.
On a machine with two cores the budget is one, and plain Cargo wins those two
requests by more. Held to the gate's number of compiles, plain Cargo was
slower than the gate on every request on every system.

**What changed for it.**

1. **A crate from a registry is compiled once for the machine.** A build
   folder that has compiled nothing (a new workspace, a new app, one `gate
   trim` removed) is given what one other build folder holds, of the crates
   its lock file takes from a registry, with their times; Cargo's own
   fingerprints decide what it uses (`ARCHITECTURE.md`, "Compiled once for the
   machine"). Each workspace keeps its own folder, so workspaces still build
   side by side. This is the branch's reading of D4 and D32 together with the
   ruling of 5 December that workspaces are not run one after the other.
2. **The race found a fault in that first version,** on the Linux and Windows
   runners: copying a crate from one folder and its dependency from another.
   The compiler writes the folder into what it makes, so the same crate built
   in two folders is two files, and the pair did not fit (E0463). Everything
   now comes from one folder. A real-Cargo test builds that mismatch and fails
   on the first version.
3. **Cargo's lock is taken as Cargo takes it,** while copying, so a Cargo that
   starts in that folder meanwhile waits instead of failing (Windows).
4. **A workspace's first build waits for its repository's** when it shares
   crates from a registry and nothing on the machine is free to copy from;
   then it starts with what was compiled. From its second build on it runs
   beside the others. The owner's answer of 10 December allows this (`DECISIONS.md`).
   On the Linux runner the cold build went from 42.1 s to 31.7 s.
5. **The gate asks git less.** A request that ran a job asked git 77 times, a
   process each, about 50 ms on Windows; now 36. On Windows the edit to the
   frontend went from 5.7 s (slower than plain Cargo's 4.1 s) to 4.5 s.
6. **On macOS the stand-in reads the process table once** for each compile,
   not once for each step up the tree. Every compile goes through the stand-in
   (the rebuild stop, D15).

**What each app rule is worth.** `STANDARD.md` says what an app does to get
these results. The race was run again with the app breaking one rule, on the
same machine (two cores, through `gate ci`):

| The app | Cold | Documents only | Edit, one leaf | Edit, one workspace | All requests |
|---|---:|---:|---:|---:|---:|
| Keeps the standard | 95.9 | 0.06 | 2.9 | 3.1 | 163 |
| Every step reads the whole repository (`"reads": ["."]`) | 93.7 | 2.32 | 4.6 | 5.0 | 178 |
| The frontend's setup step declares no `reads` | 97.3 | 1.92 | 4.5 | 5.1 | 172 |
| The second workspace keeps a release profile of its own | 109.1 | 0.05 | 2.8 | 3.1 | 179 |

**What a release profile costs to build** (orthic #32: one profile for every
app, after a benchmark). Plain Cargo at the gate's budget on two cores, the
app workspace's `cargo test --no-run` and `cargo build`, cold and after an
edit to the library everything uses (`bench/profiles.py`):

| `[profile.release]` | Cold | Edit to the shared library | Program |
|---|---:|---:|---:|
| Cargo's default (no LTO, 16 units) | 95.0 s | 17.6 s | 3.83 MB |
| thin LTO, 16 units | 180.0 s | 144.0 s | 3.79 MB |
| thin LTO, 8 units | 186.3 s | 134.4 s | 3.76 MB |
| thin LTO, 1 unit | 156.0 s | 104.0 s | 2.85 MB |
| fat LTO, 1 unit | 128.8 s | 87.2 s | 2.67 MB |

Any LTO costs 1.4 to 2 times Cargo's default on a cold build and 5 to 8
times on an edit, because LTO redoes the whole program's optimisation for
every change. With one compile at a time, fat LTO with one unit cost less
than thin LTO; with more cores that order may differ.

How fast each program runs was not measured; the app does too little for
that to mean anything. The choice is the owner's.

## What the lab found at the starting commit

`58fb676`, 20 seeds of 10 events each, on Linux with two cores, 219 findings:

| Finding | Times | What it is |
|---|---:|---|
| more compiles at once than the budget | 170 | every event that compiled: two compiles on a budget of one |
| the gate failed a request plain Cargo passes | 25 | an unexpected-rebuild stop that was the gate's own doing |
| compiled what plain Cargo did not | 21 | the full rebuilds that followed those stops |
| ran steps again with nothing changed | 3 | after a tool rewrote its own scratch file in the build folder |

Under those numbers, and two found later by running one event many times, were six causes.

1. **The allowance could be passed.** Every job drew from one shared pool, and
   each job's Cargo also runs one compiler without asking. A budget of one ran
   two compiles; with several jobs it ran one more for each job after the
   first. Three acceptance tests expected exactly that: "three at once on a
   budget of two".
2. **Variables of the caller's shell reached Cargo.** With
   `CARGO_PROFILE_RELEASE_OPT_LEVEL` set where the gate was started, Cargo
   rebuilt, the gate refused the rebuild as unexpected, and the next run
   rebuilt everything. When the variable went away, the same again.
3. **A return to an earlier commit was refused** when its setup inputs
   differed: the setup step regenerated its output, the crate that embeds it
   rebuilt, and the audit knew no reason for it. This is the shape of an app
   whose frontend is embedded in a crate.
4. **A file no step wrote could void a step.** Every file in the build folder
   was on the gate's record, so a tool that rewrote or removed its own scratch
   file there sent steps round again.

5. **`gate trim` removed what was in daily use.** It went by when a record was
   written, not when it was last used. A workspace built three weeks ago and
   answered from what was stored every day since was deleted whole, and its
   next request ran every step and compiled everything again.

6. **A job whose runner was killed was refused once when asked again.** The
   compile that was cut off had left its notes newer than what it was built
   from, so the audit saw a rebuild with no reason. Four of sixteen killed
   jobs were refused on the retry.

Everything else the lab tried held at `58fb676`: edits, documents-only and
empty commits, tags, going back and forward, a lost program, a damaged stored
package, a declared variable, a failing Class A, a new build of the gate,
queueing and cancelling.

## What changed in the gate

Each is described in `ARCHITECTURE.md`.

1. **The allowance is a sum the broker keeps.** Each running job has a pool of
   its own that only the broker fills. A job's own compiler and its tokens,
   added over the running jobs, never pass the budget. The broker counts what
   it gave, so a job that is cancelled or killed takes no capacity with it,
   and tokens a job leaves unused are dealt to the others at every pass. When
   a job of another workspace waits and every place is in use, the broker
   keeps the next token that comes back, and the waiting job starts on it.
2. **A step gets only the machine's own variables and the ones its step list
   declares.** A shell, a login service and a CI runner give the same build.
3. **Only what a step itself wrote is on record, and Cargo's working folders
   are Cargo's.** A step's products are checked by SHA-256 as before (G3).
4. **A job in which a setup step ran again is not judged by the rebuild audit.**
   What the setup step made again is something the audit's record of rewritten
   files does not describe.
5. **`gate trim` goes by the last use.** What a request relied on is marked as
   used that day.
6. **A step that never ends leaves no audit mark.** The mark of what a step
   last passed with is taken away when the step starts and written when it
   passes, so a retry after a killed runner is not judged by it.

Then, on 10 December (see "Faster than plain Cargo" above):

7. **A build folder that has compiled nothing is given what one other build
   folder holds** of the crates its lock file takes from a registry.
8. **A workspace's first build waits for its repository's**, when it shares
   such crates and nothing on the machine is free to copy from.
9. **Cargo's lock is taken as Cargo takes it** while copying.
10. **On macOS the stand-in reads the process table once,** not once for each
    step up the tree.

Production Go is 7,209 lines; the cap is 7,300 on the owner's words of 10
December (`DECISIONS.md`). No command, setting or step-list key was added or
removed. The services no longer rewrite a file every second to say they are
alive: a service holds its lock for as long as it lives, and that is what is
asked.

## What is shown, and where

| What | Where | Result |
|---|---|---|
| The lab, 40 seeds on Linux, 12 on Windows and macOS | hosted runners (CI job `lab`) | see "Results" below |
| The race with plain Cargo on the qualification app | hosted runners (CI job `bench`), and here | see "Faster than plain Cargo" above |
| Unit tests | local, and CI | pass |
| Acceptance suite, 154 cases | Linux local, and CI on three systems | see "Results" below |
| The repository's sample workspace (`sample-app/qualify.py`) | Linux local, and CI on three systems | see "Results" below |
| Mutation check | CI | see "Results" below |

## Results

The last full run is at gate source `254e358`: every job green on Linux,
Windows and macOS. The lab's table below is from `5dab3df` and earlier; at
`254e358` the lab ran 40 seeds on Linux (budget 3), 12 on Windows (budget 3)
and 12 on macOS (budget 2), with registry crates in every world and the
`cold` event, and found nothing. Here, 16 seeds at `22b3908`, 8 at `254e358`
and 6 with a gate built to believe it had four cores found nothing either.

**The lab.** A finding is a place where the gate did something plain Cargo
would not have, or passed the budget.

| Where | Budget | Seeds | Findings | Most compiles at once | Gate | Plain Cargo |
|---|---:|---:|---:|---|---:|---:|
| Starting commit `58fb676`, Linux, two cores, local | 1 | 20 | 219 | 2 of 1 | 598 s | 469 s |
| This branch, Linux, two cores, local | 1 | 30 | 0 | 1 of 1 | 1,040 s | 734 s |
| This branch, Linux, hosted runner | 3 | 40 | 0 | 3 of 3 | 641 s | 596 s |
| This branch, Windows, hosted runner | 3 | 12 | 0 | 3 of 3 | 689 s | 416 s |
| This branch, macOS, hosted runner | 2 | 12 | 0 | 2 of 2 | 613 s | 531 s |

The local run of 30 seeds was on `70fdd4b`, two lines of gate source
before the last; 12 seeds were run again locally on the last gate source,
with no finding. Twelve kinds of event were also run alone, every step, on
three seeds: no finding. Killing the runner mid-step gave 4 refusals in 16
kills at the starting commit and none on this branch.

**The lab's time columns are not a race.** The lab's referee runs plain
Cargo's steps and nothing else: no format or lock check, which the gate runs
first. A fair race is in "Faster than plain Cargo" below; it replaces the
split by kind of request that stood here, which read the checks as a cost of
the gate.

**The rest.**

At `254e358`:

| What | Linux | Windows | macOS |
|---|---|---|---|
| Unit tests and acceptance suite, 154 cases | pass (1 skipped) | pass (2 skipped) | pass (1 skipped) |
| Sample workspace (`sample-app/qualify.py`) | pass | pass | pass |
| Lab | 40 seeds, 0 findings | 12 seeds, 0 findings | 12 seeds, 0 findings |
| Race with plain Cargo | gate passes all | gate passes all | gate passes all |
| Mutation check, 157 fixes each broken in turn | 157 caught | not run there | not run there |

Locally on Linux: 154 cases pass with 7 skipped, among them the cases that
need a budget of two, and the sample workspace passes.

Two runs on the way here failed and are worth knowing about. On run 5 the
mutation check found a fix no test held (a dead test runner settled only
when the machine had room); the code was simplified so that one call does
both jobs. On run 6 the test of two builds side by side failed on Linux:
the two builds did not overlap. The log of that run does not hold the
times, so the cause is read from the code and not seen: the second job
arrived after the first build had taken every token, and waited until that
build had nearly ended. That is how Cargo holds tokens, it is listed under
"What is not done", and the test no longer depends on it. The test passed
on Linux and Windows in the run after.

## What is not done

Said plainly, so nobody reads silence as a pass.

- **Two jobs compiling at once runs on the hosted runners,** and here only
  with a gate built to believe it has four cores. The machine this was written
  on has two, a budget of one.
- **A job that arrives late can wait for a wide build.** Cargo keeps a token
  for as long as it has a crate ready for it, and the broker cannot take one
  out of Cargo's hands. A job that arrives while one build holds every place
  starts when that build has fewer crates ready than tokens. The machine is
  fully used while it waits, so nothing is lost in total; the late job only
  starts later than it could. The lab has no event for it yet.
- **The Windows pool was written without a Windows machine.** It is a named
  semaphore for each job. Only CI has run it.
- **Processor use is not measured.** The lab counts compiles at once against
  the budget. It does not sample how busy the machine is.
- **A crate of the app's own is compiled once in each workspace that uses
  it.** Only crates from a registry are shared between build folders: each
  workspace's copy of the commit is at a path of its own, and Cargo compiles
  a crate again when the path to its source differs. No faster linker either.
- **The gate costs a little on each compile on Windows and macOS.** Every
  compile goes through the stand-in, a process of its own (the rebuild stop,
  D15). Where one edit recompiles many crates this can outweigh what the gate
  saves; see the race tables.
- **A crate that embeds the commit.** A build script that watches `.git/HEAD`
  rebuilds on every commit that reaches its workspace, under the gate as under
  plain Cargo, and a commit that touches nothing the workspace reads is
  answered from what is stored, with the earlier commit's identity in the
  program. Whether an app may embed the commit is the owner's question; this
  branch does not answer it.
- **Not looked at on this branch:** repository identity in cache keys, setup
  keys without toolchain identity, a declared output left by an earlier
  commit, `gate trim` racing a job that is just starting, process ownership on
  Windows and after a restart, and everything about receipts against a step
  that sets out to deceive the gate. None of them showed in the lab. The first
  three can be made into lab events.
- **Not run on the Dell or the Mac.**

## For the owner

One choice on this branch is narrower than a ruling as built, and is recorded
in `DECISIONS.md` under "The branch `qualification/claude`": Cargo's working
folders are no longer on the gate's record. G3 is kept for what a step wrote
and for what the gate hands on. A file in `deps` replaced by hand is no longer
noticed by the gate.

The declared-only step environment needs no ruling. It follows the `"env"`
key that was already here, and G14.
