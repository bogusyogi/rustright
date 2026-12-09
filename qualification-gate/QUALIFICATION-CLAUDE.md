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

Production Go is 7,098 lines of the 7,100 cap. No command, setting or
step-list key was added or removed. To stay inside the cap, the services no
longer rewrite a file every second to say they are alive: a service holds its
lock for as long as it lives, and that is what is asked.

## What is shown, and where

| What | Where | Result |
|---|---|---|
| The lab, 30 seeds of 10 events, this branch | Linux, two cores, local | see "Results" below |
| The lab, 40 seeds on Linux, 12 on Windows and macOS | hosted runners (CI job `lab`) | see "Results" below |
| Unit tests | local, and CI | pass |
| Acceptance suite, 150 cases | Linux local, and CI on three systems | see "Results" below |
| The repository's sample workspace (`sample-app/qualify.py`) | Linux local, and CI on three systems | see "Results" below |
| Mutation check | Linux local, and CI | see "Results" below |

## Results

Gate source as of `5dab3df` (the commits after it change this file only).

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

**Time against plain Cargo.** The two time columns above are totals, and a
total hides what matters. Split by kind of request, seconds for one request
on average, gate then plain Cargo:

| Where | Nothing to compile | An edit to one crate | First build, cold |
|---|---|---|---|
| Linux runner, budget 3 of 4 cores | 0.15 / 0.63 | 1.8 / 1.4 | 2.4 / 2.0 |
| macOS runner, budget 2 | 0.5 / 1.7 | 5.9 / 4.5 | 8.0 / 6.3 |
| Windows runner, budget 3 of 4 cores | 1.1 / 1.4 | 6.4 / 3.4 | 7.2 / 4.5 |
| Linux local, budget 1 of 2 cores | 0.15 / 0.91 | 4.0 / 2.4 | 6.4 / 3.7 |

"Nothing to compile" is a commit that changes only documents, an empty
commit, a tag, stray files in the build folder, and the gate replaced by a
new build of itself.

- Where nothing needs compiling the gate answers from what is stored, and is
  the faster one on every system.
- Where something must be compiled the gate is the slower one, by about the
  same amount for an edit as for a cold build on the same system: about 0.4 s
  on Linux, 1.5 s on macOS, 3 s on Windows. That reads as a cost for each
  request and not a cost for each crate, but these workspaces compile in a
  few seconds, so a cost that grows with the compile would not show here.
- One request was taken apart on Linux, locally: the steps themselves took
  about what plain Cargo took for the same commands. The rest was before the
  jobs started (the checks, the copy of the commit, waiting to be picked up)
  and about 0.1 s around each job. Windows and macOS were not taken apart.
- On two cores the budget is one compile at a time (80% of two cores, D41),
  where plain Cargo uses both. That is the wider gap in the last row.

Not shown: any of this on a real app, where a compile takes minutes.

**The rest.**

| What | Linux | Windows | macOS |
|---|---|---|---|
| Unit tests and acceptance suite, 150 cases | pass (1 skipped) | pass (2 skipped) | not run on this source |
| Sample workspace (`sample-app/qualify.py`) | pass | pass | pass |
| Mutation check, 147 fixes each broken in turn | 147 caught | not run there | not run there |

macOS: no hosted runner took the unit-and-acceptance job for `5dab3df` in
two tries of fifteen minutes each, and a third was still waiting when this
was written. It last passed there at `4108800`; the
gate source has since gained the token kept for a job that waits, and
liveness by lock. The lab and the sample workspace did run on macOS at
`5dab3df` and pass. The job can be run again from the Actions page.

Locally on Linux: 150 cases pass with 6 skipped, among them the cases that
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

- **Two jobs compiling at once has not been run on this branch outside CI.**
  It needs a budget of two, which needs three cores; the machine this was
  written on has two. The unit test holds the sum for a budget of six, and the
  hosted runners run the real thing.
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
- **Nothing here makes compiling itself faster.** No compiler cache shared
  between apps, no faster linker. With the lab in place a wrong reuse by such
  a cache would be caught without anyone writing a case for it; that work is a
  second round.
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
