# How the gate is built

This page describes the gate as it is in `src/`. What is required of it, and
what is proven so far, is in `HANDOFF.md`. Where this page and the source
disagree, the source is right and this page needs fixing.

## Preflight and explicit CI

The shared RightKit entry offers preflight, compile, ci and ci-only. Preflight
retains the check wire name for older clients. The ci route requires local
compile and tests. The ci-only route performs preflight in the same request
and dispatches the exact selected commit without a local build or local QA.
Both routes require a public repository, the whole commit, an explicit
workflow and a bound run. Dispatch is never a successful hosted conclusion.

Checks that compare history declare `reads_commit: true` so an identical tree
with a different parent cannot reuse a previous comparison.

Stored build and package results require all required steps, including tests
without outputs. A preflight record alone proves no build. A direct Go QA
result identifies its attempt, step list and inputs and is used only for
admission. It never skips the next Go test command.

## Stored workspace selection (#29)

By default, `gate stored` reports every workspace. With `--workspace ID` it
reports exactly one workspace from the selected commit. An empty, repeated
or unknown selector exits 2 without a receipt, even after Class A passes.
Consumers must check the requested workspace and the hashes of the outputs
they need before using a receipt.

## G20 · Go QA · 13 December 2026

Class A must pass for the same repository, tree & commit before Go QA starts. Run `go vet` during Class A. A failed or missing Class A verdict stops QA.

Run `go test` directly from each declared module. Go owns its build, module & test caches. Keep Go QA outside RustRight’s compile lock, scheduler, queue estimates, resource budgets & result cache. A Go test command may compile its own temporary test binary. Do not prebuild QA with `go test -c` or execute a stored test binary.

Keep required package coverage, input identity, output verification & failure reporting. A test that needs a Rust host consumes its verified output for this commit. Any required Rust build still goes through RustRight. Go QA grants no permission to build shipping binaries, install, dispatch CI or publish.

Source of authority is Orthic `OWNER-DECISIONS.md` G20. This decision supersedes earlier Go QA scheduling requirements.

## One program, four roles

The gate is a single Go binary with no dependencies outside the standard
library. The same binary plays four roles, chosen by how it is started.

| Role | Started as | What it does |
| --- | --- | --- |
| Gate service | `gate serve` | The only door. It answers requests, runs the checks that compile nothing, and queues what still has to compile. |
| Broker | `gate broker` | Decides when a queued job may start, and starts it. |
| Runner | started by the broker, one per job | Runs one job's steps. It is detached, so a job outlives a broker that is stopped or killed. |
| Compiler stand-in | started by Cargo in place of `rustc` | Lets a compile through only when the gate has allowed it. |

`gate ci` runs the same pipeline in one process, with no service and no
broker left running. It is for hosted CI, where nothing stays up between jobs.

A runner writes its job's `result.json` first and lets go of its locks last.
The job is over when both have happened. `gate wait` and `gate ci` answer only
then, so a request made the moment they return finds nothing still held.

A runner holds its tests lock from its start to its end, and writes a testing
marker before it hands the broker back. A job with that marker is watched as a
test run; a running file left beside it is taken away and nothing else is
done. A building job whose run lock is no longer held is dead, and is recorded
as `interrupted`. A job whose runner never started, because the broker
starting it died first, never ran: it goes back to the queue, once. `gate ci` begins by closing out what an earlier run
that was killed left in its home: jobs still in the queue are cancelled with a
record, and jobs whose runner is gone are recorded as `interrupted`. It refuses
the home only while a runner is still alive in it.

Every command the gate starts belongs to it with everything that command
starts: a process group on Linux and macOS, a Job Object on Windows. When the
command ends, hits its time cap or is cancelled, or when its runner dies,
whatever is left of it is ended. Where Windows gives no Job Object, nothing is
started and jobs are refused (`no-process-ownership`).

## The order of work

```
check  ->  b  ->  build  ->  package          then: tests
```

- **check** is Class A: deterministic checks that compile nothing. They run in
  parallel inside the gate service. If one fails, nothing is queued.
- **b** is Class B: the checks that need the compiler, such as lints.
- **build** and **package** are the heavy steps.
- **tests** are compiled as an ordinary step, under the compile allowance, and
  run after the job has given its compile capacity back. A job that is only running tests holds its own
  workspace and nothing else.

A request names a repository, a commit and how far to go (`--to`). It cannot
name commands. The commands come from the repository's step list. `--to` picks
the last compile stage only: tests are not a stage, and a workspace's `tests`
steps run after the last compile stage at `--to b`, `build` and `package`
alike (`pipeline.go`, `workspacePlan`). `--to check` runs Class A only and
queues nothing.

## Step lists

The gate holds no rules of its own. Each repository's checks and steps are in
a step list: a JSON file with `checks`, and `workspaces` that each have `b`,
`build`, `package` and `tests`.

- The list is `gate.json` at the root of the commit asked for: each
  repository owns its committed list (`DECISIONS.md`, G10; Rev 5: no
  owner-held lists, no signing). A commit without one is refused. A commit's
  list cannot change after the commit is made; what a commit cannot take out
  is the machine's standard check, below.
- **The standard check (Rev 5, F3).** A machine can pin the shared Class A
  check every list must run: `<GATE_HOME>/floor.json`,
  `{"cmd": [words], "sha256": [digests]}`, where the digests pin the first
  words, which are absolute paths (an interpreter, then its script). A list
  runs it as `{"id": "standard", "standard": true}` in `checks`, with no
  command, folder, `reads` or `files` of its own: the gate gives the words,
  runs them without a shell at the commit's root over the whole commit, and
  checks each digest first. With a floor pinned, a list without that entry,
  or one that gives it a command or scope, is refused before anything runs.
  A pass is kept under the pinned digests, so a new floor runs again. With no
  floor pinned nothing is required, and `gate doctor` says so. What the floor
  runs is RightKit's (`@rightkit/release`); the gate only holds lists to it.
- A check, a workspace or a single step may name the systems it is for:
  `"systems": ["windows"]`, `["macos"]`, `["linux"]` or several. On any other
  system it is left out of the list when the list is read, so one `gate.json`
  serves the Dell and the Mac. An item with no `systems` is for every system.
- Every compile step must use the release profile. A list that asks for
  another profile is refused when it is loaded, and a script that tries is
  refused at the compiler.
- **What a step is given of the environment.** A step gets the machine's own
  variables (where programs, the user's folders and the temporary folder are,
  `CARGO_HOME`, `RUSTUP_HOME`, proxy and certificate settings) and what the
  gate sets itself. Nothing else of whoever started the gate reaches it: a
  shell, a login service and a CI runner differ in everything beyond that, and
  a build must not. A variable a build needs is named under `"env"` in the step
  list. Its value is then passed on, and it is part of every cache key, so a
  change to it is a planned rebuild and not a surprise.
- **One pass.** A workspace that says `"one_pass": true` is linted while it
  is compiled: in every step of it the gate sets Cargo's workspace wrapper to
  clippy's own compiler, with warnings refused, behind the gate's stand-in.
  Such a workspace has no clippy step. The switch is in its steps' keys
  (`STANDARD.md`, S8).

## The exact commit, in the gate's own copy

The gate never builds a developer's working folder. For each repository and
workspace it keeps its own copy of the source and moves that copy to the
commit asked for.

- Only the files that differ between commits are rewritten. Every other file
  keeps its timestamp, which is what lets Cargo reuse its earlier work.
- Each workspace has one permanent build folder. It is never thrown away
  between jobs.
- The copy has a small Git folder of its own, so a build script that asks Git
  about the commit gets the right answer. Nothing is written to the
  developer's repository. It is a real `.git` folder in the copy, as in a
  clone, so a build script that names `.git/HEAD` by path watches a file
  that is there.
- A step that changes the commit's files, or moves its HEAD, fails with the
  reason `edited-the-commit`.

## What is reused

- **A Class A check** is keyed on its command and the contents of the files it
  reads. If none of those changed, its earlier pass stands. When it does run, it
  runs once. Deterministic means pinned tools on the exact files of the commit,
  not a second run (`DECISIONS.md` G2).
- **A permanent build folder** belongs to Cargo. The gate keeps a record of
  what each of its steps wrote there outside Cargo's working folders: the
  step's products. A product is reused only if it still has the size, time,
  mode and SHA-256 it was left with (`DECISIONS.md` G3). Cargo's copies of what
  it built, the files beside `deps` and in `examples`, need only be there: any
  later cargo command copies its own variant there again (rustright#5). A
  product changed or gone voids only the step that wrote it.
  - **Cargo's working folders** (`deps`, and `build`, `incremental` and
    `.fingerprint` beside it) are not on record. Cargo judges them whenever it
    runs, and the rebuild audit below reads what Cargo then does.
  - **A file no step wrote** is nobody's product: a tool's report, an editor's
    scratch file, something left by hand. It can change, be rewritten or
    disappear, and nothing is run again for it.
  - What is given up: a file inside Cargo's working folders that is changed by
    hand is not noticed until Cargo next runs there. What the gate hands on is
    not taken from those folders but from its own store, checked by SHA-256.
- **A Class B or build step** is keyed on its inputs: its command, and the
  workspace's `reads`, or its own `reads` when it declares them. Its stored
  pass is used only if the outputs it produced are still there and still
  match their recorded SHA-256 sums.
- **A test step** is keyed on its command and reads, and on the commands and
  reads of the `b` and `build` steps that built what it tests. A package
  step's command is not among them.
- **An identical request that already passed** runs nothing and answers `pass`.
- **Cargo's own reuse** does the rest, through the permanent build folder.
- Nothing is invalidated because the gate's version or the commit ID changed.
  Only a change to something a step actually reads does that.

### Compiled once for the machine

Each workspace has a build folder of its own, so two workspaces never wait for
each other's Cargo lock. Left at that, a crate from a registry that five
workspaces use is compiled five times, once in each folder.

When a job starts and its build folder has compiled nothing (a new workspace,
a new app, or one `gate trim` removed), the gate first copies into it what the
other build folders on the machine hold, of any repository:

- only crates the workspace's `Cargo.lock` takes from a registry or a git
  repository (a `source` line). The workspace's own crates are never copied;
- the compiled files, Cargo's fingerprints for them and what their build
  scripts wrote, each with the time it had;
- not from a folder Cargo is writing to at that moment. The gate holds that
  folder's Cargo lock while it copies, so Cargo cannot start there meanwhile.

Cargo then does what it always does: it compares each unit's fingerprint with
what the build needs, uses the ones that match and compiles the rest. The gate
decides nothing about freshness. A unit built with other features, another
profile or another compiler has another name and is simply not used. A folder
that has compiled anything is Cargo's from then on and is given nothing more.

A repository's first build would still compile the shared crates once in
each workspace, because all its folders start empty together. So a
workspace that has never built, and whose lock file takes crates from a
registry, waits while a job of its repository builds and no build folder on
the machine is free to copy from. The running job gets the whole budget
meanwhile. The waiting workspace then starts with what that job compiled;
from its second build on it runs beside the others.

What this needs from an app is in `STANDARD.md`: the same release profile and
the same toolchain across workspaces, and dependencies from the registry and
not vendored inside the repository (Cargo compiles a crate again when the
path to its source differs, and each workspace's copy of the commit is at a
path of its own).

## The rebuild audit

Before each compile step the gate works out which crates have a reason to be
rebuilt, from the files it rewrote since that step last passed. After the step
it reads what Cargo compiled. A compile with no reason behind it means the
stored work went cold: a changed toolchain or setting, a damaged build folder.

Until 10 December 2026 the gate stopped such a build (D15). The owner that
day: the build goes on, "else we get stuck in loops again". So the step
passes or fails on its own result, and the rebuild is recorded where it is
seen, without changing the job's result:

- in the job's `result.json`, under the step's `cache.unexpected`;
- as a line of `<GATE_HOME>/logs/cache-anomalies.jsonl`, with a key that is
  the same for the same workspace, step and crates;
- as a comment on one issue of the gate's own repository,
  `bogusyogi/rustright` ("It should be logged against the gate so
  rustright"), naming the repository built; under GitHub Actions, as a line
  of the run's summary instead.

A step that runs because what it reads changed is not noted.

## Sharing the machine

- **One job per workspace.** Another commit for a workspace that has a job
  queued, running or testing queues behind it (`DECISIONS.md` G12). The same
  request again, same commit and stage, is answered `busy` with the job that
  holds it: the caller waits for that job, or cancels it by name.
- **One compile at a time on the machine** (Revision 3, 12 December 2026,
  RR-03). The broker starts a job only when none of its own is running, and a
  job's compile steps hold the machine's compile lane, a lock in the user
  account's cache folder (`RustRight/compile-lane.lock`), whatever `GATE_HOME`
  the gate runs with. Cargo runs that one build on the whole budget, 80% of
  the cores rounded down (D41) on the Dell and the Mac, every core on a hosted
  runner. Native build tools run inside their job's turn.
- **One build folder for the machine, one outputs folder per workspace, one
  copy per repository** (RR-02). `CARGO_BUILD_BUILD_DIR` is
  `<GATE_HOME>/cargo-build` for every step, so a unit Cargo compiled for one
  workspace or repository is fresh for the next; each workspace's
  `CARGO_TARGET_DIR` is `<GATE_HOME>/builds/<repo>/out/<workspace>`; the
  commit is checked out once, in `<GATE_HOME>/builds/<repo>/src`, and moved in
  place so unchanged files keep their times. A step may not clean, set its own
  folders or use Cargo's unstable options.
- **One source for each local package identity** (cargo#12516). Cargo names a
  path package's units by its name, version and path from its workspace's root.
  Before a job compiles, inside the lane, the gate reads `cargo metadata` of
  each Cargo workspace of the workspace and records which folder each such
  identity is built from (`<GATE_HOME>/state/local-identities.json`). A second
  folder is refused while the first exists; when the first is gone, that
  package's units leave the build folder first.
- **Tests hold what they read.** A job's tests run after its compile steps,
  outside the lane and without a lease. While they run, the same workspace
  takes no other job, and no job may move the repository's copy to another
  commit. A job that would start beside running tests starts only if what its
  workspace was seen to need fits in the free memory with 20% left (B2).
- **A request has 60 minutes** (G16, RR-04). They run from the request's
  start, Class A included. A request is estimated before anything is queued
  from each step's last passing time (or the longest of its stage elsewhere in
  the repository) and refused over 60 minutes. Every step's cap is cut to what
  is left, a queued job past the deadline never starts, and one waiting for the
  lane stops waiting.
- **Checks and test runs hold no compile capacity.**
- **Nothing is cancelled automatically.** Only `gate cancel <job>` stops a job.

## Compiles outside the gate

Cargo is told to start the stand-in in place of `rustc`. The stand-in lets a
compile through only if it carries a lease from a running gate step and is
inside the process tree the gate started for that step. With `gate standin
block`, a compile started any other way is refused.

`gate authorize --operation compile|sign` asks the same question for any
other program. A lease is bound to its job, workspace, commit, stage and
operation, and to the process the gate started. A compile step may compile
and a package step that names a sealed signing program may sign; one never
stands in for the other. Signing is narrower still: a place in the tree is
not authority to sign, because the repository's own code runs there too.
A step that signs is started without a shell, as plain words. Its `signs`
pins, by absolute path and SHA-256, every program the gate starts for it: the
sealed program, or an interpreter and then the sealed script it runs, as the
command's first words in that order. An interpreter is pinned too, because it
is the process the gate starts and lets sign; it is never looked up on `PATH`.
The gate checks every digest just before the step starts. Only that process may
sign; anything it starts is refused. It must ask the gate itself, not through a
shell.

Native build tools (`xcodebuild`, `gradle`, `cmake`, `clang`, `clang++`,
`cl`, `msbuild`, SwiftPM's `swift` and `swiftc`) have stand-ins too. `gate standin install` puts them in
`bin/native` in the gate's home, and every step the gate starts has that
folder first on its `PATH`. A stand-in runs the real tool (the next one of
that name on the `PATH`) only under a live compile lease, from inside the
step's tree: never in a Class A check, a setup or test step, a step that
only signs, or outside the gate. A one-word question (`--version`, `--help`)
is not a build. A native tool runs on its job's own place, or on the place
Cargo gave the build script that started it; it takes no token of its own,
so nothing waits on itself (as above, "Native build tools"). What a tool runs
in parallel inside itself is not counted: measured first (`CROSS-REPO.md`,
O8), changed only if it goes over the budget.

Like the Rust stand-in, these catch mistakes and skipped steps; they are not
a wall. A tool started by its full path is not seen (an Xcode or Android
build's own compilers, a project's `./gradlew`); those run inside a counted
outer tool or under cargo. Outside the gate, a shell sees the stand-ins only
if the machine's install puts `bin/native` first on its `PATH` (RR-9).

## What the gate writes

Everything is under `GATE_HOME` (by default `.simple-gate` in the user's home
folder).

| Folder | Holds |
| --- | --- |
| `floor.json` | The standard check every step list must run, if this machine pins one. |
| `requests/`, `queue/` | Requests waiting for the service, and jobs waiting for the broker. |
| `jobs/<job>/` | One job's logs and its `result.json`. |
| `verdicts/<repository>/<commit>.json` | The Class A verdict for a commit, rewritten on each request. |
| `verdicts/<repository>/<commit>/<sha256>.json` | The verdict a job was admitted on, keyed by its digest, written once. |
| `cache/`, `artifacts/` | Stored passes, and the sums of the outputs they stand on. |
| `builds/<repository>/` | The gate's copies of the source, and the permanent build folders. |
| `leases/` | What the stand-in reads to decide whether a compile is allowed. |
| `state/`, `logs/`, `bin/` | What is running now, the service logs, and the stand-in binary. |

`gate trim [--days N]` (RR-8) removes what was last used more than N days ago,
14 by default. A request marks what it relied on as used that day, so a
workspace that is answered from what is stored is in use however long ago it
was built. It removes ended jobs, logs, stored outputs, Class A results and
verdicts, and a workspace's copy and target not asked for in that time. Each
is made again when next asked for. Trim is refused while any job is queued, running or testing. A job
queued while trim runs can find its target gone and builds it again from cold.

A job's `result.json` gives `status` (`pass`, `fail`, `refused`, `cancelled`,
`interrupted`),
`outcome` (`pass`, `code-failure`, `infrastructure`, `refused`, `cancelled`)
and one entry per step. That file and the verdict file are the gate's answer.
Neither is signed (`RECEIPTS.md`).

The gate's own files are written whole or not at all: to a temporary file,
then moved into place. Windows refuses to replace or remove a file while
another process has it open, and to open one at the instant it is replaced.
Reading, replacing and removing are therefore each tried again for up to a
second. A file that is not there is answered at once.

A job always has a file that says where it is: in the queue, running, testing
or finished. At each step from one to the next the new file is written first,
and the old one is removed only if that worked. A job that was started has a
folder under `jobs/`, and is never reported as `unknown`; `gate wait` does not
end on it until it has a result.

## The source, file by file

| File | What is in it |
| --- | --- |
| `main.go`, `cli.go` | The commands and their exit codes. |
| `service.go` | The gate service. |
| `classa.go`, `blueprint.go` | The Class A checks and the optional Blueprint check. |
| `pipeline.go`, `cache.go` | Admission of a request, and what may be reused. |
| `broker.go` | Starting jobs, workspace ownership, runners, the machine's allowance. |
| `standin.go`, `audit.go` | The compiler stand-in and the rebuild audit. |
| `commit.go`, `setup.go` | The gate's copies of a commit. |
| `config.go` | Step lists. |
| `dispatch.go` | Sending CI for a commit (`gate ci --to ci`). |
| `trim.go` | `gate trim`. |
| `native.go` | The native build tool stand-ins. |
| `run.go`, `lock.go`, `util.go` | Running a command, locks, shared helpers. |
| `proc_*.go`, `mem_*.go`, `tokens_*.go` | The parts that differ between Linux, macOS and Windows. |

## Tests

- `src/lab/` (Go, `go run ./lab --gate <gate>`): the referee. The gate against
  plain Cargo on random repositories and random events, with nothing expected
  by hand; `src/lab/README.md` says what it holds the gate to and how a
  failing seed is replayed.
- `src/*_test.go`: unit tests, and a scope test that pins the commands, the
  settings and the size of the source.
- `src/e2e/`: tests that drive the built program with real Git and real
  Cargo, including a 100-crate workspace.
- `src/bench/` (Go, `go run ./bench --gate <gate>`): the race with plain
  Cargo on the qualification app, which `qualapp.go` writes. Run ad hoc; it
  is not part of CI.
- `sample-app/`: the sample, committed as it was written, with its crate
  graph in `graph.json`. It has two workspaces that share
  crates, as RightKit's do: `main`, with 27 crates, and `tools`, with 6, which
  uses two of `main`'s by path. It has:
  - a proc macro;
  - a build script that watches a folder, and one that reads a file and a
    variable;
  - four layers of libraries;
  - examples, one built a second time with a feature (rustright#5);
  - three binary crates, one with two binaries;
  - CodeRight's Tauri shape (coderight `928dc407`): a cdylib whose
    dev-dependency turns on a feature, so the test and release builds differ
    in feature set;
  - integration tests.

  It builds cold in seconds on a hosted runner. A Go test
  (`src/e2e/qualify_test.go`) takes it through `gate ci` with the step list in `sample-app/steps.json`, then asks
  for the same again and fails if anything is queued or compiled. Then it makes
  six commits, one after the other:
  - a leaf edit;
  - an edit to a crate both workspaces use;
  - a file in the watched folder;
  - a file a build script reads;
  - a default feature;
  - a crate another uses only in its tests.

  Each edit must rebuild exactly the crates the graph says it affects, in each
  workspace, and the tests compile nothing. `src/e2e/sample_test.go` runs the
  same workspaces with the services for:
  - the two workspaces at once;
  - tests that hold up no other workspace's compile (G11);
  - a second commit that queues (G12);
  - CodeRight's step list before `928dc407`, whose tests are refused.
- `src/selfcheck` (Go): `go run ./selfcheck mutations` breaks the gate on
  purpose, one rule at a time (`selfcheck/mutations.json`), and checks that a
  test fails each time; CI runs a sample of them. Without arguments it is
  this repository's own Class A: formatting, `go vet`, and that every
  mutation still changes the source it names.
