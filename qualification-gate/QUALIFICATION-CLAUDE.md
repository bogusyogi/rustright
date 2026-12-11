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
gate is built, not by adding a case to it. `src/lab/README.md` has the details.

## Faster than plain Cargo, the merged gate after the review (11 December)

Gate source `5bf9a74` (Gemini's base, the agreed rows, and the fixes to the
three blocking findings of the review on rustright#15), CI run 48655379652,
one job on each system. `ci` is the gate in one process (`gate ci`),
`resident` the gate's services, `plain` plain Cargo with every core, `budget`
plain Cargo held to the gate's budget. A hosted runner is a cloud machine, so
the budget is every core (the owner, 10 December; on the Dell and the Mac it
is 80%). The app is held to the app standard by `gate-standard`, pinned as
the floor. Seconds for each request:

| Request | Windows (4 cores): ci | resident | plain | budget | macOS (3 cores): ci | resident | plain | budget |
|---|---|---|---|---|---|---|---|---|
| cold | 46.24 | 47.10 | 64.74 | 65.80 | 31.06 | 31.61 | 45.18 | 45.50 |
| again | 0.19 | 0.14 | 4.15 | 3.91 | 0.06 | 0.10 | 2.74 | 3.46 |
| docs | 0.40 | 0.40 | 3.89 | 3.99 | 0.12 | 0.16 | 2.79 | 3.36 |
| leaf | 3.29 | 3.47 | 5.31 | 5.30 | 1.82 | 1.84 | 3.59 | 4.20 |
| root | 13.40 | 13.73 | 18.37 | 17.73 | 8.83 | 9.09 | 12.71 | 13.06 |
| tools | 3.68 | 3.84 | 5.93 | 5.68 | 2.22 | 2.32 | 4.72 | 4.61 |
| front | 3.00 | 3.09 | 3.98 | 3.73 | 1.97 | 1.89 | 3.41 | 3.28 |
| both | 4.79 | 4.81 | 7.19 | 6.81 | 2.67 | 2.76 | 5.42 | 5.49 |
| second | 13.82 | 13.81 | 66.46 | 65.06 | 10.10 | 10.07 | 44.79 | 44.85 |
| **all** | **88.82** | 90.38 | **180.03** | 178.01 | **58.86** | 59.86 | **125.35** | 127.80 |

The gate is faster than plain Cargo on every request on both systems, cold
included, and about twice as fast over the series. `second` is a second
checkout of the same repository: plain Cargo compiles everything again
there, and the gate gives the new build folder what the first one holds.
The lab on the same run: 12 seeds on each system, no findings. The
end-to-end tests passed on Windows inside the gate's own build step; on
macOS one failed after its assertions had passed, for a fault of the test
harness (a job it left was still writing when its folder was removed),
fixed in `86b063a`.

### One pass: lint while compiling (11 December, CI run 48671764721)

Gate source `0f2d08c`. The owner's ruling of 10 December: check and compile
in one pass, behind a per-workspace switch (`"one_pass": true`,
`STANDARD.md` S8). The same run raced the app both ways. In one pass the
app has no clippy step and every crate is compiled by clippy's own
compiler; plain Cargo does the same on its side, so both sides do the same
work. Totals over the nine requests, seconds:

| | Windows (4 cores): ci | plain | macOS (3 cores): ci | plain |
|---|---|---|---|---|
| lint step, then compile | 106.93 | 206.12 | 62.04 | 130.68 |
| one pass | 93.16 | 166.16 | 49.24 | 108.53 |
| one pass saves | 13% | 19% | 21% | 17% |

One pass, request by request:

| Request | Windows: ci | plain | macOS: ci | plain |
|---|---|---|---|---|
| cold | 48.91 | 62.70 | 27.56 | 38.72 |
| again | 0.24 | 3.43 | 0.06 | 2.81 |
| docs | 0.48 | 3.34 | 0.12 | 2.80 |
| leaf | 3.62 | 4.71 | 1.40 | 3.58 |
| root | 13.93 | 15.30 | 7.21 | 9.95 |
| tools | 3.82 | 5.22 | 1.62 | 3.86 |
| front | 3.12 | 3.39 | 1.21 | 2.82 |
| both | 5.10 | 6.46 | 2.06 | 4.66 |
| second | 13.94 | 61.62 | 8.00 | 39.34 |
| **all** | **93.16** | **166.16** | **49.24** | **108.53** |

The gate is faster than plain Cargo on every request in one pass too. The
whole run passed on both systems: Class A, the gate's compile and every Go
test through the gate, the lab (12 seeds each, no findings), both races,
and the mutation sample on Linux. The runner's times moved between runs
(this run's two-pass totals are higher than the table above for the same
work), so the two rows of the first table are compared within the run.

In this run's log the one-pass race printed, for the second repository's
first build, a line saying `cli` was compiled because its source had
changed. That line was the race's own mistake, not the gate's: the Python
race read the log of the request before (it chose a log by time, and the
request before had ended less than a second earlier). The Go race reads
the job's own log.

### kache behind the gate, raced once (11 December, CI run 48678133060)

The owner, 10 December: "race kache once behind the gate"; kept only if it
clearly beats the gate alone (`DECISIONS.md`). Cargo takes one compiler
wrapper and the gate's stand-in is it, so kache went where the compiler is
named: `RUSTC` was a small program that hands each compile to kache with
the real compiler, declared in the step list so that it is in the keys.
Gate source `1d51d93`, the same app and requests, seconds:

| Request | macOS (3 cores): gate alone | gate with kache |
|---|---|---|
| cold | 50.08 | 62.26 |
| again | 0.08 | 0.16 |
| docs | 0.18 | 0.23 |
| leaf | 2.41 | 3.13 |
| root | 14.02 | 14.05 |
| tools | 2.65 | 3.09 |
| front | 2.52 | 2.67 |
| both | 3.69 | 6.52 |
| second | 15.35 | 10.29 |
| **all** | **90.97** | **102.38** |

On Windows the gate alone passed all nine requests (84.80 s in that step);
with kache the first build failed inside kache: "daemon compilation did not
complete; the compiler will not be run again locally: incomplete compiler
execution response". Why its daemon gave up was not looked into.

**kache is not kept.** It is slower over the series on macOS, it does not
build on Windows as raced, and its one gain (a second repository's first
build, 5 s) is on a request where the gate alone is already four to five
times faster than plain Cargo. The gate's own reuse is the one cache. The
measurement's step is out of the workflow and its script out of the
repository (history, `1d51d93`).

### The lab and the race in Go, first runs in CI (11 December)

Run 48678133060 (`1d51d93`) was the first with the Go lab on Windows and
macOS: 12 seeds on each, no findings. The same run's races, on runners
that were slower that hour than in the runs above (plain Cargo took 193 s
on macOS for the work it did in 131 s earlier), totals in seconds:

| | Windows: ci | resident | plain | budget | macOS: ci | resident | plain | budget |
|---|---|---|---|---|---|---|---|---|
| lint step, then compile | 91.24 | 91.92 | 171.97 | 164.56 | 84.05 | 77.57 | 192.67 | 205.48 |
| one pass | 71.17 | | 134.30 | | 74.15 | | 156.66 | |

The gate was faster than plain Cargo on every request of both races on
both systems.

Run 48681447690 (`ce4ebf1`) was the first with the Go race as well, and
with no Python anywhere: green on both systems, the lab again 12 seeds
each with no findings. The Windows runner was slow that hour (plain Cargo
took 265 s for the work it did in 172 s in the run before). Totals:

| | Windows: ci | resident | plain | budget | macOS: ci | resident | plain | budget |
|---|---|---|---|---|---|---|---|---|
| lint step, then compile | 142.35 | 141.06 | 265.46 | 271.94 | 82.37 | 83.82 | 172.66 | 174.39 |
| one pass | 127.43 | | 243.52 | | 71.26 | | 134.43 | |

Reuse in that run, from each job's own log: the app's first build compiled
the registry crates once (33 on macOS, 37 on Windows); the second
workspace's first build compiled none of them; the third compiled the 5 it
alone uses; and a second repository's first build compiled none at all.

**One request in that run was not faster.** Windows, one pass, `both` (an
edit in each of two workspaces): the gate 7.37 s, plain Cargo 7.22 s. Every
other request of the run was faster through the gate, on both systems and
in both races. The same request in the two runs before, on the same
system: 5.10 s against 6.46 s, and 3.95 s against 5.61 s. On that request
the gate builds the two workspaces at once and plain Cargo one after the
other; on the slow runner the two builds took 9.6 s of step time between
them against plain Cargo's 6.2 s, so running them at once gained nothing
that time. Nothing in the gate was changed for it.

Run 48689948626 (`b2fa9e0`): green on both systems, the lab 12 seeds each
with no findings (the first run with the lab's shorter wait). Totals:

| | Windows: ci | resident | plain | budget | macOS: ci | resident | plain | budget |
|---|---|---|---|---|---|---|---|---|
| lint step, then compile | 97.14 | 98.77 | 186.66 | 185.07 | 90.09 | 92.96 | 193.19 | 184.32 |
| one pass | 79.45 | | 139.34 | | 84.57 | | 161.71 | |

**One request in this run was not faster either.** macOS, one pass, the
cold build: the gate 50.98 s, plain Cargo 50.51 s. The same request in the
three runs before, on the same system: 27.56 s against 38.72 s, 38.61 s
against 58.18 s, and 39.91 s against 50.66 s. Every other request of the
run was faster through the gate.

Run 48695336018 (`df2cd39`) was the last with the race in CI: green on
both systems, the gate faster on every request of both races. Totals:
Windows 136.95 s against plain Cargo's 256.60 s, and in one pass 117.64 s
against 230.98 s; macOS 104.36 s against 182.25 s, and in one pass 72.81 s
against 146.69 s.

The count over the five runs, two systems and two races: 180 requests, 178
faster through the gate, 2 not (by 0.15 s and 0.47 s), both in the one-pass
race, each on a runner that was slow for part of the job. The race runs
one side's nine requests, then the next side's, so a slow stretch of a
shared runner falls on one side. That is a weakness of the measurement and
is said here as one: the two misses are not explained away by it. From
`src/bench` after `9c854ca` the sides take each request in turn. That
order was run on the two-core Linux machine (one pass, weight 2: the gate
53.56 s, plain Cargo 124.41 s, every request faster) and not on the hosted
runners: on 11 December the owner took the race out of CI, as established,
and kept it as a tool for ad hoc runs (`go run ./bench --gate <gate>`).
Whether the two near-ties were the runner's or the gate's is therefore not
settled by a run; the next ad hoc race, on the Dell at 80% of its cores,
will show it.

**Where the gate's fixed time goes** (measured 11 December on Linux, every
program start traced, for a request with an edit in each of two
workspaces). The gate started 47 `git` programs: 14 before the first step
(resolving the commit, reading its tree and tags, moving the check copy),
7 in each job's runner for the same, and one `git diff-index` after every
step, which is how a step that edits a committed file is caught and
named. On Linux and macOS a program start costs a few milliseconds and the
whole of it is 0.2 to 0.5 s of a request. On Windows a start costs tens of
milliseconds: the runs show 0.9 to 1.2 s before the first job is queued,
against about 1.1 s for plain Cargo's own `git fetch`, checkout and
checks. So on Windows the gate does not win a small request on its fixed
time; it wins on the steps (reuse, and two workspaces at once), and when
a runner gives the two workspaces no more speed than one, a small request
can tie. Fewer `git` starts (one process asked several questions) would
cut that fixed time. It is not done here: it is a change to how the gate
reads a commit, and belongs after the merge with its own review.

## Faster than plain Cargo (10 December)

On the owner's words of 10 December ("Faster than plain cargo, cache reused,
[...] Compare against ssot every step of the way"; `DECISIONS.md`, "The branch
`qualification/claude`").

**The race** (`bench/bench.py` then; `src/bench`, in Go, since 11 December)
builds the qualification app (`qualapp`: three workspaces, 42 crates from crates.io, one of them
laid out as a Tauri app) through a series of commits, once through the gate
and once with plain Cargo in an ordinary checkout, the same commands and the
same checks on both sides, and times nothing but the requests. Seconds for
each request:

Gate source `424845d`, on the hosted runners. `gate` is the gate in one
process (`gate ci`); `plain` is plain Cargo with every core, `budget` plain
Cargo held to the gate's number of compiles (`CARGO_BUILD_JOBS`). The same
checks run on both sides, the app standard's own included. Seconds for each
request:

| Request | Linux, 4 cores (budget 3) | | | Windows, 4 cores (budget 3) | | | macOS, 3 cores (budget 2) | | |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| | **gate** | plain | budget | **gate** | plain | budget | **gate** | plain | budget |
| cold: the first build | **36.2** | 46.3 | 50.5 | **81.6** | 99.0 | 106.3 | **57.5** | 83.9 | 91.5 |
| again: the same commit | **0.02** | 1.62 | 1.68 | **0.27** | 4.52 | 4.55 | **0.06** | 5.34 | 5.26 |
| docs: only documents changed | **0.05** | 1.61 | 1.66 | **0.25** | 4.53 | 4.61 | **0.05** | 3.47 | 5.09 |
| leaf: an edit to the program | **1.36** | 2.39 | 2.58 | **5.44** | 6.43 | 6.77 | **2.17** | 4.84 | 6.75 |
| root: an edit to the library all use | **9.58** | 11.97 | 12.37 | 26.34 | 25.02 | 25.51 | **15.28** | 17.99 | 20.26 |
| tools: an edit in the second workspace | **1.78** | 2.99 | 3.05 | **6.05** | 7.28 | 7.57 | **3.78** | 5.35 | 5.25 |
| front: an edit to the frontend | **1.18** | 1.67 | 1.64 | 4.66 | 4.62 | 4.72 | **2.36** | 3.58 | 3.57 |
| both: an edit in two workspaces | **2.18** | 3.75 | 3.85 | **7.57** | 9.33 | 9.62 | **6.02** | 6.68 | 7.10 |
| second: another app, same dependencies | **9.67** | 46.04 | 50.50 | **23.85** | 116.70 | 109.02 | **22.19** | 64.35 | 100.42 |
| **all requests** | **62.0** | 118.3 | 127.8 | **156.1** | 277.4 | 278.6 | **109.4** | 195.5 | 245.2 |

The two Windows requests the gate lost in this run it won in the run before
(the library edit 17.8 s against 19.4 s, the frontend edit 3.72 s against
3.68 s the other way), and with its services running (`resident`) it won
both here (23.2 s, 4.76 s against 4.62 s). Hosted runners vary from run to
run by more than these differences; read those two as even.

**At `a0fb947`**, the gate as it now stands (no signing, the standard check
floor, step lists from the commit only), CI run 48554621372 on the hosted
runners, seconds:

| Request | Windows | | | macOS | | |
|---|---:|---:|---:|---:|---:|---:|
| | **gate** | plain | budget | **gate** | plain | budget |
| cold | **66.5** | 78.2 | 82.5 | 60.5 | 53.5 | 102.1 |
| again | **0.24** | 3.83 | 3.65 | **0.08** | 2.75 | 4.99 |
| docs | **0.23** | 3.90 | 4.55 | **0.08** | 3.16 | 5.43 |
| leaf | **4.15** | 5.40 | 5.40 | **3.19** | 4.56 | 8.09 |
| root | **18.4** | 20.0 | 20.3 | **16.8** | 23.7 | 28.2 |
| tools | **4.61** | 6.00 | 6.20 | **3.46** | 6.17 | 6.71 |
| front | **3.59** | 4.53 | 3.84 | **2.57** | 3.95 | 4.51 |
| both | **5.84** | 8.81 | 7.74 | **4.08** | 6.71 | 8.26 |
| second | **18.8** | 87.5 | 83.4 | **17.3** | 70.0 | 108.6 |
| **all** | **122.4** | 218.1 | 217.6 | **108.0** | 174.4 | 276.9 |

The one request the gate loses is the cold build on macOS: there it may
compile two crates at once out of three cores (D41), and plain Cargo three.
It lost it at `c09f021` too (82.0 s against 71.7 s). Every other request,
and the whole series, it wins on both systems.

**At `1e263db`**, with every core in the cloud (the owner, 10 December: 80%
is for the Dell and the Mac), CI run 48573186790, the gate wins every request
on both systems:

| Request | Windows, 4 of 4 cores | | macOS, 3 of 3 cores | |
|---|---:|---:|---:|---:|
| | **gate** | plain | **gate** | plain |
| cold | **77.2** | 100.8 | **64.0** | 82.3 |
| again | **0.28** | 4.52 | **0.09** | 5.30 |
| docs | **0.65** | 4.63 | **0.33** | 5.59 |
| leaf | **4.90** | 6.49 | **3.07** | 7.61 |
| root | **21.6** | 26.4 | **23.6** | 23.8 |
| tools | **5.76** | 8.23 | **5.79** | 6.59 |
| front | **4.51** | 5.69 | **3.69** | 3.83 |
| both | **7.50** | 11.09 | **6.06** | 6.42 |
| second | **22.4** | 108.2 | **19.4** | 72.5 |
| **all** | **144.7** | 276.1 | **126.0** | 214.0 |

The macOS cold build, lost at 80%, is won. On macOS the library edit and the
frontend edit are within a few tenths of a second: read those two as even.

At `5f4764c` (one git process after each step instead of two), every job
green again. All requests: Windows 144.9 s through the gate against 256.7 s
plain, with every request the gate's but the frontend edit (4.37 s against
4.33 s); macOS 148.1 s against 217.8 s, with the library edit 24.9 s
against 21.9 s through `gate ci` and 19.0 s with the services running.

On this machine (Linux, two cores, so a budget of one), at `f8f9b21`: all
requests 210.6 s through the gate, 237.8 s plain, 424.8 s held to one
compile; cold 120.2 s against 92.6 s plain, and the library edit 34.9 s
against 23.8 s. One compile at a time against two is the whole difference.

**Where the gate wins.** A request it has answered before, a commit that
changes only documents, and any request whose work is already done: it runs
nothing, where plain Cargo runs every step to find that out. A second app
with the same dependencies: its crates from crates.io are not compiled
again (below). An edit in one workspace: the others run nothing.

**Where plain Cargo wins, and why.** On the runners, on no request beyond
the noise between runs. Where one request compiles many crates (the cold
build, the edit to the library everything uses), the gate's allowance of 80%
of the cores (D41) is what it gives up: on a machine with two cores that is
one compile against two, and plain Cargo wins those two requests there. Held
to the gate's number of compiles, plain Cargo was slower than the gate on
every request.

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
6. **The stand-in finds its step in one call.** Every compile goes through
   the stand-in (the rebuild stop, D15), which must know it runs inside a
   step. A step's command leads a process group of its own, which no process
   outside can join, so being in that group answers it; only otherwise does
   the stand-in walk up the process tree, and on macOS it then reads the
   process table once, not once for each step up.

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
edit to the library everything uses (`bench/profiles.py`, in the history
up to `1d51d93`):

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
that to mean anything. The owner chose Cargo's default on 10 December.

## The build chain, measured (10 December, CI run 48586948462)

`bench/chain.py` (in the history up to `1d51d93`), plain Cargo on the
qualification app, fresh checkout and
empty target for each line. Seconds for clippy, the tests' programs and the
build of all three workspaces. It decides nothing; nothing here is adopted yet.

| | Linux, 4 cores | Windows, 4 cores | macOS, 3 cores |
|---|---:|---:|---:|
| First build, as the standard has it (clippy, then compile) | 42.4 | 74.5 | 64.8 |
| of which clippy | 16.0 | 28.1 | 25.0 |
| First build in one pass (clippy's compiler does the compile) | 33.5 | 58.7 | 63.0 |
| The same commit in a second folder, no cache | 42.4 | 74.5 | 64.8 |
| ... behind sccache | 27.5 | 54.4 | 53.2 |
| ... behind kache | 8.1 | 32.1 | 14.9 |
| First build with another linker (mold, lld-link, lld) | 42.9 | 72.7 | 65.0 |

- **Check against compile.** Clippy is 38% of a first build and shares nothing
  with the compile. In one pass the same lint is still refused; the first build
  is 21% shorter on Linux and Windows. macOS showed 3%, on a runner whose
  timings varied widely in this run (its sccache first build took 91 s).
- **Caches.** sccache saves the least everywhere. kache saves most on Linux and
  macOS; on Windows it does not cache programs. The gate's own reuse, in the
  race of the same run with more steps in each request, built a second app in
  22.7 s against 102.6 s (Windows) and 16.9 s against 91.7 s (macOS): the same
  or better than kache, with no second cache and no second key.
- **Linkers.** No difference outside the noise on this app, whose programs are
  small. It says nothing about an app with a large program.
- **Blaze** (indexable-inc/blaze) was read, not run: it builds with its own
  nightly toolchain, keeps the project in memory to patch edited functions
  into a running debug build, and does not support Windows in CI. That is a
  developer's edit loop, not a release build from a commit (D7, the pinned
  toolchain).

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

Production Go was 7,334 lines then, under a cap of 7,400 on the owner's
words of 10 December (`DECISIONS.md`). On 11 December it is 7,321 lines
under a limit of 7,450: 7,213 after the merge with Gemini's base, and the
fixes to the Dell review of that day since (`src/scope_test.go` has each
step and its reason). No command, setting or step-list key was added or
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
| The repository's sample workspace (`sample-app/qualify.py` then; `src/e2e/qualify_test.go` since 11 December) | Linux local, and CI on three systems | see "Results" below |
| Mutation check | CI | see "Results" below |

## Results

The last full run is at gate source `5f4764c`: every job green on Linux,
Windows and macOS. The lab's table below is from `5dab3df` and earlier; at
`424845d` the lab ran 40 seeds on Linux (budget 3), 12 on Windows (budget 3)
and 12 on macOS (budget 2), with registry crates in every world and the
`cold` and `late` events, and found nothing. (At `4f5117d` it found registry
crates compiled twice on Windows and macOS; the cause and the fix are in the
commit `424845d`.) Here, 16 seeds at `22b3908`, 8 at `254e358`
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

At `424845d`:

| What | Linux | Windows | macOS |
|---|---|---|---|
| Unit tests and acceptance suite, 154 cases | pass (1 skipped) | pass (2 skipped) | pass (1 skipped) |
| Sample workspace (`sample-app/qualify.py`) | pass | pass | pass |
| Lab | 40 seeds, 0 findings | 12 seeds, 0 findings | 12 seeds, 0 findings |
| Race with plain Cargo | gate passes all | gate passes all | gate passes all |
| Mutation check, 159 fixes each broken in turn | 159 caught | not run there | not run there |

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

## Against the rulings, one by one

Each of the owner's numbered rulings (D1 to D42 in the SSOT of the loop
review, G1 to G16 in his record) against this branch as it stands. "Not
touched" means the branch changes nothing the ruling governs.

| Ruling | What it says | This branch |
|---|---|---|
| D1 | Class A runs first, in the gate; no compile without a passing verdict | Kept. The lab finds any compile before Class A passes (`compile-before-class-a`): none |
| D2 | A compile needs a passing verdict for the same commit, tree, repository and workspace | Kept: the job is refused `class-a-not-passed` otherwise |
| D3 | Tests compile with `--no-run`; the test programs run apart | Kept. The lab finds any compile in the test lane: none. `STANDARD.md` S5 |
| D4 | One build folder and one Cargo per app; parallel work from inside it | Changed by the owner on 5 December (workspaces side by side, from one pool of tokens). What D4 was for, each crate compiled once, now holds for crates from a registry, across workspaces and apps. An app's own crates are compiled in each workspace that uses them |
| D5 | The broker alone decides how many builds run and in what order | Kept: a first build's wait is decided in the broker's queue |
| D6 | Builds come from the chosen commit, through the gate's copy | Kept, not touched |
| D7 | Release only | Kept. `STANDARD.md` S4 and P5; the standard's check refuses a debug compile or another profile |
| D10 | Receipts trusted | Superseded by the owner on 10 December: the gate signs nothing, so there are no receipts to trust (`DECISIONS.md`, "Three commands, no signing") |
| D8, D13, D17, D25, D34, D35 | Broker handover, Dell and Mac delivered apart, builds outside the broker, gate pins, local publication, no administrator step | Not touched |
| D9 | No cancelling a running job for priority | Kept: a first build waits in the queue; nothing running is stopped |
| D11 | A result is stored only under the key of the request that ran it | Kept: no key changed. The git answers the gate now keeps are those that cannot change |
| D12 | Linux runs direct, with no broker | As at the starting commit, which has a broker on every system; not touched |
| D14 | The gate's tests use the real broker, never a mock | Kept: the lab, the race and the acceptance suite run the gate's own programs |
| D15 | A miss that was not expected stops the build and says why | Kept: every compile still goes through the stand-in. A build folder given another's crates starts with nothing to compare against, as a new one always did |
| D20 | The test takes nothing from the gate's own reporting | Kept: the lab and the race count compiles with their own `rustc` in front of the real one, read the folders from the disk and time the requests by the clock. The race reads the job files only to say where time went |
| D24 | Nothing runs with a visible window | Kept, not touched |
| D27 | Full confidence first; a build is never the check | The checks this branch added are run before any build; the race and the lab build only their own test apps |
| D31 | No stray child processes | Kept. The lab finds any compile left running after a job ends: none |
| D32 | One compile call per workspace, naming all its crates | Kept: `STANDARD.md` S5 uses `--workspace` |
| D33, D42 | Each machine builds only its own targets; no remote execution | Kept: build folders are shared only on one machine |
| D38 | Nothing waits for another run except in a queue the system owns | Kept: a first build waits in the broker's queue, nowhere else |
| D41 | One pool of compile places per machine, at most 80% of it | Kept. The lab finds any moment with more compiles than the budget: none. This is why plain Cargo, with every core, still wins two requests on three cores |
| D16, D18, D19, D21–D23, D26, D28–D30, D36, D37, D39, D40 | How tests, reviews, agents and plans are run | Not about the gate's code |
| G1, G9 | Go live; the old gate and broker deleted | Not touched |
| G2 | Class A runs once per request | Kept, not touched |
| G3 | Reused products checked by SHA-256 | Narrowed, confirmed by the owner on 10 December: Cargo's working folders are left to Cargo (`DECISIONS.md`) |
| G4 | A verdict is written once at a path keyed by its digest | Kept, not touched |
| G5 | `gate trim` after 14 days | Kept; it now goes by the last use |
| G6, G8 | Keys in folders only an administrator can write | Not touched |
| G7 | The line cap | 7,450 on 11 December for the Dell review's fixes; production Go is 7,321 lines (it was 7,334 under 7,400 on 10 December, and 7,213 after the merge with Gemini's base). Gemini holds 7,100 for `main`: the owner's number is needed (`CROSS-REPO.md`, Q7) |
| G10 | Each repository's step list in `gate.json` | Kept; the qualification app's is one |
| G11 | A running test never holds up a compile | Kept, not touched |
| G12 | One job per workspace; a second queues | Kept. The lab's `queue` event finds a refusal: none |
| G13 | Less compile time, no compile to find bugs, the most work inside the limit | Measured: the lab, and the race |
| G14 | Apps fitted to the gate | `STANDARD.md`, and its check (`gate-standard`, `src/standard`) for Class A |
| G15 | The Blueprint check leaves the gate, for Membrane | Not done on this branch; it is the Pulse lane's work |
| G16 | No build over 60 minutes without his approval | Kept: every CI job here has a limit of 60 minutes or less |

## What is not done

Said plainly, so nobody reads silence as a pass.

- **Two jobs compiling at once runs on the hosted runners,** and here only
  with a gate built to believe it has four cores. The machine this was written
  on has two, a budget of one.
- **A job that arrives late can wait for a wide build.** Cargo keeps a token
  for as long as it has a crate ready for it; the broker keeps for the late
  job the next one that comes back. The lab's `late` event finds a late job
  that waited for the whole wide build, but the lab's worlds build in a few
  seconds, so it holds only against waiting that long.
- **The Tauri layout is in the race, not in the lab.** The qualification app's
  third workspace is laid out as a Tauri app; the race passes it on three
  systems and the gate was faster there on each. The lab's worlds keep the
  frontend inside the workspace's folder.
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
  Windows and after a restart. None of them showed in the lab. The first
  three can be made into lab events.
- **Not run on the Dell or the Mac.** Qualification is in the cloud, on
  GitHub's Windows and macOS runners, by the owner's decision of 10 December.

## For the owner

Answered on 10 December (`DECISIONS.md`): Cargo's default release profile for
every app; G3 narrowed as built here; 80% of the cores, rounded down, on small
machines too.

Built on 10 December for the owner's three commands (`DECISIONS.md`, "Three
commands, no signing"):

| Command | What it runs |
| --- | --- |
| `gate ci . --to check` | Class A only |
| `gate ci . --to package` | Class A, then every local step of every workspace |
| `gate ci . --to ci` | Both, then, only if they passed, the repository's CI for that commit (public repositories only; once per commit) |

No push starts CI. Build signing, receipts and signed step lists are out of
the gate. RightKit's release pipeline read those receipts, so its R2.2
consumer has to be retired on RightKit's side.

Still open: each app taking up `STANDARD.md` and its check.
