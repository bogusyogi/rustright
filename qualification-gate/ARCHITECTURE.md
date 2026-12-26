# How the gate is built (0.6.35 and after)

The gate is one Go binary with no dependency outside the standard library. Every verb runs in the process that was
started: there is no resident service and no runner process. Builds wait for each other on lock files, in the order they came. A run that must
outlive its caller is `--detach`, which starts the same verb as a process of its own and gives its run id.
See `../README.md` for the CLI surface and `V06-EVIDENCE.md` for the `0.5.0` → `0.6.3` architecture comparison and
recorded verification evidence.

## The four stages

| Stage | Verb | What it does | Writes under `<GATE_HOME>/results/<repo_key>/<tree>/` |
| --- | --- | --- | --- |
| 0 | `gate preflight` | Names the files on disk, committed or not, by the tree git gives them, finds their step list, records the snapshot. | `snapshot.json` |
| 1 | `gate preflight` | Runs every check that compiles nothing; a check that tries to compile fails. Passes are cached, except what a release asks of the machine (`release-*`), which every build of the app asks again. Web lints and type checks are left to `gate build`. | `preflight.json` |
| 2 | `gate build` | Needs a passing preflight, runs the web lints and type checks of the packages those workspaces read, and builds only the workspaces named with `--workspace` (none named is refused, listing them; to build all, name all). One build compiles Rust at a time on the machine (the compile lane, a lock beside the shared build folder), whatever the kind of the workspace whose step names Cargo. A repository with lints and no workspace is linted; `--to package` also runs the `package` steps. | `build.json` |
| 3 | `gate build` | Runs the tests from what Stage 2 kept; tests take no compile lane. | `test.json` |
| 4 | `gate ci`, `gate remote` | `ci` is Stages 1 to 3 and then the commit's CI workflow, watched to its conclusion; `remote` is Stage 1 and the workflow, and waits for no local build. | `ci-<commit>.json` |

Each file carries the digest of the one before it (`preflight_digest`, `build_digest`, `test_digest`), so
`gate stored` can say whether a commit's record is whole. A commit whose `test.json` lacks a passing outcome for a
required test is not stored as passing. Exit codes: 0 pass, 1 the code failed, 2 refused or a bad request, 4 a wait
timed out. Dispatching a workflow is never a pass; only the watched conclusion is.

## Step lists

A commit's step list is its `.gate.toml` merged with what `internal/discover` finds in its manifests (`steps_from` in
`snapshot.json`: `.gate.toml`, `native`; `gate.json` is retired and refused since 0.6.1). A list has `checks` and
`workspaces`; a workspace has `setup`, `b`, `build`, `package` and `tests`. The list is decoded into typed structs and an
unknown top-level key is refused. Items name `systems` they are for; the rest are left out on other systems.

Every list runs the app standard (`gate standard`) as its first check, in the gate's own process: its rules
(P1 to P6, R1 to R5, W1, B1, B2) read the whole commit; R5 reads the parsed `.gate.toml` and refuses a `package` or `extra_package` key (an app declares no package step) and any command that runs `right-release` or `journeys-build` (file lists such as `reads` are not commands); it refuses an app that writes RightKit's unsigned-app build (`right-release build-app`, output `app`, in the build stage) or release-journeys steps, which discovery derives from `right-release.config.*` and `journeys.toml`. Steps get only the machine's own environment plus what the list
names under `env`; that value is part of every cache key.

## The files it works on

Checks and steps run in the caller's own checkout, on the files as they are, and nothing is copied. A repository is built only in its own
folder of the workspace. An edit before anything is compiled is taken in; one after that does not stop the build, which then stores no pass.
A step's answer is cached under a key of its command, its inputs, its environment and the gate's inputs, so a
repeat of a passed step runs nothing, and an edit to a file nothing reads runs nothing. A failed step is never cached.

## Capacity and refusals

Capacity is `max(1, floor(0.8 * cores))` on a person's machine, and every core on a hosted Linux runner
(`GITHUB_ACTIONS=true`). There is one other limit: a refusal when free disk is under the floor (5 GB, `GATE_DISK_FLOOR_MB`).
There is no memory prediction or sampling. Only a step's own time cap stops a running step; `gate cancel` stops any
run by its id, with the process groups of the steps it recorded.

## Runs on record

`--detach` writes `runs/<id>.json` (state, pid, route, commit, log) and a lock the run holds while it lives. `gate status`
and `gate wait` read that file; a run whose process died is closed out by whoever looks next, and the process groups of
its recorded steps are ended. `gate wait` relays the run's exit code, or 4 on a timeout. A run
in the foreground writes the same file when it ends, so its id can be asked for too.

### Who writes and reads a run's state (six3)

A stop request is never written into a run's record: `runs/<id>.cancel` holds it (`noteCancel`, `stopAsked`). Only the run writes its own end.

| State | Written by | When | Read by |
| --- | --- | --- | --- |
| `running` | `detachRun` (`runs/<id>.json`); folder hold (`running/<id>.json`, not a verdict) | run starts | `runStatus`, `cancelRun` (acts only on it), `cli` wait |
| `pass`, `fail`, `changed`, `refused` | detached child's `finishRun(runState(code))`; foreground `ended()` (`runs/<id>.json`) | run ends with its code | `runStatus`, `cancelRun` and `cancelHeldB` (a `pass` is never a cancel) |
| `cancelled` | `finishRun` when a stop is asked for and the state is not `pass`; `cancelRun`; foreground `ended()` when stopping with a failure; `liveRuns` for a foreground run that is gone and was asked to stop | stop asked for, then the run ends | `runStatus`, status and wait output |
| `unknown` | `runStatus` for a detached run whose process is gone with no end; `liveRuns` for a foreground run gone with no stop asked | process gone, no end, no stop | `runStatus`, status and wait output |
| `unreadable`, lock-fault `unknown` | `runStatus` in memory only, never written | record unreadable, or lock cannot be opened | status output |

Stop requests: written by `cancelRun`, `cancelHeldB` (foreground `gate cancel`), and the signal handler (interrupt, second signal); read by `finishRun`, `liveRuns`, `cancelAsked` (`run.go`). A record written by an older gate with `cancel_requested` is still read. `doctor` reads stage test outcomes, not run states; a stage result's `cancelled` is its own vocabulary (`outcomeOf`).

## What the gate writes

Everything is under `GATE_HOME` (by default the home recorded with `gate doctor --set-home`, else `.simple-gate` in the
account's home folder), except the compile lane, the shared Cargo build folder (`cargo-build/`) and the member registry. A machine
has one folder for those, written into the gate: `/Volumes/D/RustRight/cache` on the Mac and `D:\RustRightGate\cache` on Windows.
No variable, profile, record or flag changes it. While that disk is away nothing is built. Linux and hosted runners use `.cache/RustRight` in
the home the system records for the account. `gate doctor` prints the folder, and the disk floor is checked on the disks of both
`GATE_HOME` and that folder.

| Folder | Holds |
| --- | --- |
| `results/` | The stage files above, by repository key and commit. |
| `runs/` | Runs: how each ended, and the log and step processes of a detached one. |
| `jobs/` | One run's step logs. |
| `cache/`, `artifacts/` | Stored passes, and the outputs they stand on. |
| `builds/` | Per-workspace output targets, locks and setup marks. |
| `logs/`, `state/` | Check logs and small state files. |

Files are written whole or not at all (a temporary file moved into place); reading, replacing and removing are tried
again for up to a second, because Windows refuses to replace an open file.

## Where the code is

| File | Holds |
| --- | --- |
| `cli.go`, `stages.go`, `detach.go` | The verbs, the four stages, detached runs. |
| `config.go`, `internal/discover/` | The step list, its decoding, and discovery from manifests. |
| `classa.go`, `cache.go` | The preflight checks and their cache. |
| `broker.go`, `run.go`, `proc_*.go` | Running a workspace's steps and the processes they start. |
| `standard.go` | The app standard. |
| `fetch.go` | `gate fetch` and `gate lock`. |
| `dispatch.go` | Starting and watching a CI workflow. |
| `scope_test.go` | The size ratchet and the limits on commands, settings and step-list keys. |

## Tests

`gate build . --workspace qualification-gate-src` runs the unit tests and `./e2e`, which builds the gate and runs each
journey of the stage contract against real git repositories and real Cargo in an isolated home.
