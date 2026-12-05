# Using the build broker

For a chat or a person whose builds go through `rustright cargo ...` on the Mac or the XPS.
Written 11 October 2026 against `rustright-32caa34`. Current state of each machine is in
[STATUS.md](../STATUS.md).

## Names

Adrian, 2026-10-17: RustRight is the proper name. The client is `rustright` (`rustright cargo ...`, `list`, `status <id>`, `attach <id>`, `cancel <id>`, `pause-admission`). `rightkit` is retired (#91) and no longer works: run under that name the binary prints `rightkit: retired name of the RustRight client (#91); run the same command as rustright` on stderr, exits 125 and submits nothing to the broker, even when `RIGHTKIT_MANAGED_AGENT_SHIM` is set. Spell the same command `rustright ...`. The installer no longer writes a `rightkit` entry, and an upgrade removes the forwarder an earlier install wrote (found through its ownership manifest, or by the install marker in the data root's `agent-bin`); a foreign file of that name is left alone. Errors and notices now read `rustright: ...`.

On the Mac the service is `dev.rustright.broker`. On the XPS the scheduled task is `RustRightBroker` and the pipe `\\.\pipe\rustright-broker`. The old label and task are removed at the first cutover.
The live runtime is at its final RustRight path, apart from the control and data roots: `~/Library/Application Support/RustRight/runtime/` on the Mac and `D:\.rustright\runtime\` on the XPS
(`runtime.next` and `runtime.previous` sit beside it). The first cutover moves the runtime that was under the control root to `runtime.previous` there; a failed cutover moves it back.
The roots are RustRight's (the managed-roots contract, `docs/contracts/managed-roots.md`; Adrian, 2026-11-04): data root `/Volumes/D/.rustright` (Mac) and `D:\.rustright` (Windows), Mac control
root `~/Library/Application Support/RustRight/build-control`, Windows control root `%LOCALAPPDATA%\RustRight\build-control` (or the data root on a host not yet on the internal-drive layout). A host moves to them
with `rustright-install cutover --migrate-managed-roots` (see `tools/install/README.md`); until then it keeps `~/Library/Application Support/RightKit/build-control` and `.rightkit-managed`, and the broker and clients
read both. RightKit's gate data (`snapshots/`, `trusted-gates/`, `pins/`, `build-ownership/`, `runs/`) stays in `.rightkit-managed`, the gate root. `agent-bin/` (on `PATH`, with `right-ctl`) is shared: after the
migration `.rightkit-managed/agent-bin` is a link to the new `agent-bin`, so every app's `PATH` still works. `rustright` is written into the
control root's `agent-bin` and into the data root's `agent-bin`; in the data root's `agent-bin` the only other thing the cutover touches is a retired `rightkit` forwarder that carries the install marker, which it removes. Nothing else there is written or removed.
The runtime is already at its final path so the macOS grant never changes again.
Literal on-disk paths and identifiers that are still named `rightkit` (the control and data roots, the `RIGHTKIT_*` variables, the `.rightkit-*` files, the bundle id) keep the old name until the roots migration.

**The bundle id is not renamed.** macOS privacy grants (TCC), such as Removable Volumes, are keyed to the signed bundle's identifier. Adrian granted
`dev.rightkit.rustright-broker` on 17 October 2026. A new id would discard that grant and prompt again, which is what "no new id" (Adrian, 2026-10-17) forbids.
The bundle is still named `RustRight Broker.app`; only its identifier keeps the old spelling.

## What your request is doing

Every submission prints `rustright: request <id>` first. Keep that id.

| Command | What it tells you |
|---|---|
| `rustright list` | Every request in flight on this machine, plus the broker's own phase |
| `rustright status <id>` | One request: state, phase, step, queue position, blockers; the receipt once it has ended |
| `rustright attach <id>` | Re-joins a request and streams its output until it ends, with its exit code |
| `rustright cancel <id>` | Cancels it. A queued request leaves the queue; a running one has its process tree stopped |

Reading `list` and `status`:

- `state` is `QUEUED` or `RUNNING`. `phase` is finer: `QUEUED`, `PREPARING`, `RUNNING`, `FINALIZING`.
- `step` says where it is now. While waiting: `scheduler-queue` (behind other work; see `position`
  and `blockers`), `ownership-scan`, `workspace-resolve`, `storage-floor`. While preparing:
  `cache-prepare`, `native-prepare`, `spawn`. After the process
  has gone: `process-exit`, post-job snapshot proof, `cache-finish`, `receipt`.
- `blockers` names what holds a queued request: another request's id and the reason (the same
  checkout being written, the compile budget, or memory).
- `broker.phase` is `READY`, `INITIALIZING` (just restarted, still checking old workspaces; it
  already accepts work) or `DRAINING` (an install is waiting for work in flight to end, so new
  submissions are refused for a short time).

## A run dies with its clients

A request stays alive only while a client is attached to it. When the `rustright` process that
submitted it is stopped, the broker cancels the request, queued or running, so it does not hold the
repository's one slot. Two paths, two receipts (E2E L5-04): a client that gets SIGTERM or SIGINT
sends the cancel itself, at once, and the receipt records `cancelReason` `USER`, reason
`explicit-cancel` and the source `CLIENT_SIGNAL`; a client that vanishes without a word (SIGKILL,
SIGHUP from a closed terminal, SIGQUIT, a crash) is cancelled by the broker after the disconnect grace
below, and the receipt records the cancel reason `client-disconnected` and the source
`CLIENT_DISCONNECT`.

A cancel that arrives after the job's process has already finished (the job is `FINALIZING`: evidence,
snapshot check, receipt) is still accepted, but it cannot change the result (E2E L5-03). The job keeps
its own status and exit code, and the receipt carries `lateCancelRequest: {requestedAt, step, source}`
instead of a `cancellation` block, so a finished job is never reported as cancelled. A cancel that
arrives after the receipt is written is answered `accepted: false`, as for any finished job.

Clients that join a request share it: an identical request coalesced onto it, or a
`rustright attach`. The request is cancelled only when the last of them has gone. Delegated child
requests follow their root. A request still held by `rustright attach` from a second terminal
survives the death of the first client.
A client killed without a chance to say anything (SIGKILL, a crash, an agent tool timeout) counts as
gone too: the `rustright` client asks for cancel-on-disconnect on every request. The broker then gives
the request a grace of 60 seconds (`DEFAULT_DISCONNECT_GRACE_MS`) in which a client that attaches
(`rustright attach <id>`) takes it over; with nobody back by then it is cancelled, and until then it
still holds the checkout's slot. A command meant to be re-joined by id and never cancelled for lack of
a client sets `RUSTRIGHT_CANCEL_ON_DISCONNECT=0`. Ctrl-C or SIGTERM on one of several clients of a
shared request only ends that client's wait (its cancel is answered `detachedOnly`);
`rustright cancel <id>` always cancels the request itself.

A request submitted without waiting (the protocol `SUBMIT`) is not tied to any client.

## If your terminal is still open but you lost the output

Use the id of a request that is still running:

1. `rustright status <id>` to see whether it is still running.
2. `rustright attach <id>` to get its output and exit code.

If you no longer have the id, `rustright list` shows it with its command and checkout.

## What a healthy wait looks like

- `RUNNING` with a recent `lastOutputAt`, or a growing `outputBytes`.
- `QUEUED` at `scheduler-queue` with a `position` and at least one blocker.
- `FINALIZING` while process-tree, snapshot & receipt checks finish.

Tell the RustRight chat, with the id, when a request is `QUEUED` with no blocker and nothing else
running, or `RUNNING` with no process and no output for many minutes, or does not react to
`rustright cancel`.

## Compile tests, run outside broker

Every Cargo test/bench request compiles only. Broker adds `--no-run` & Cargo JSON output, including when caller already supplied `--no-run`; tests execute outside broker. Successful response reports `COMPILED_READY_FOR_TESTING`, `testsExecuted:false` & receipt `testExecutables` with paths, target identities, sizes & SHA-256. Missing/truncated evidence has `testExecutables:null` with reason; consumers must refuse it. Active two-pass execution & test-run caps are retired; recovery still reads old persisted cap outcomes without replay.

## Lending units during a Cargo lock wait (ADR-0002)

A root blocked on a Cargo lock (`Blocking waiting for file lock`) does no work but holds its
compile-budget units. It can lend them back so a queued root starts meanwhile. **Lending is on by
default.** It happens when both of these `scheduler` keys are above 0:

- `scheduler.lockWaitReturnAfterMs` (default 20000): how long the lock wait lasts before the root
  lends.
- `scheduler.lockWaitLendMaxUnits`: the most lent units admission may count as free, all lending
  roots together. When the key is absent (or `null`) it is `bounds.buildCostUnits`, one heavy
  build, or `bounds.compileBudgetUnits` when no build cost is set. Both come from the host's
  bootstrap sizing, so a bootstrapped host lends with no `scheduler` section at all. A config with
  no compile budget costs no root and nothing lends. Set it to `0` to turn lending off, or to
  another number to change the ceiling.

How it behaves:
- The root lends only while it compiles. After Cargo's `Finished` (or JSON `build-finished`), a lock
  wait no longer lends the root's units.
- A compile-only test/bench root may lend like other compile roots. Runtime `run`/`nextest` requests do not lend; broker does not add quiet-output overrides.
- `cargo nextest` never lends, and gets no override: Cargo keeps a `--config` given before an
  external subcommand to itself, so the Cargo that nextest runs could still be quiet. Its receipt
  says `ineligibleReason: "runtime-start-undetectable"`.
- It keeps its build lane, its workspace and its exclusive classes. Lent units still count for the
  memory guard.
- The moment Cargo prints again, the root takes its units back, whatever the budget, since Cargo
  cannot be paused. The host can then be over budget, by at most `lockWaitLendMaxUnits`, until
  roots finish. Nothing new starts while it is over.
- A process that ends while lending takes its units back at its exit: the root may retry under the
  same permit. The event says `"atExit": true` and the receipt `endedWhileLent: true`.
- Nested jobs and roots with no compile cost never lend.

`events.ndjson` (and the job's own stream) logs:
- `LOCK_WAIT_UNITS_LENT` (`id`, `step`, `units`, `waitedMs`);
- `LOCK_WAIT_UNITS_RECLAIMED` (`id`, `atMs`, `lentMs`, `overBudgetUnits`, `atExit`).

Both carry the host's `usedUnits` and `lentUnits` at that moment.

A costed root's receipt has `lockWaitUnits`. `null` means a nested or uncosted job. The live status
has the same object plus `lent` (lending now).

One record covers the whole job, across retries.

| Field | Meaning |
|---|---|
| `returnedAfterMs` | `lockWaitReturnAfterMs` for this job |
| `maxUnits` | `lockWaitLendMaxUnits` for this job; `0` means lending is off |
| `eligible` | Lending is on and this root may lend |
| `ineligibleReason` | `lending-off`, `runtime-start-undetectable`, or `null` |
| `heldMs` | The longest time the root held its units in a lock wait before its compile finished |
| `heldAfterCompileMs` | The longest lock wait after its compile finished (never lends) |
| `lentMs` | Total time its units were lent |
| `reclaimedOverBudgetUnits` | The highest active over-commit of the host right after one of this root's reclaims |
| `lends` | Times it lent |
| `endedWhileLent` | A process ended while lending; its units came back at its exit |

`reclaimedOverBudgetUnits` (and the event's `overBudgetUnits`) is a host-wide figure, not this
root's share. Never add it up across receipts. The host's over-commit at any moment is what counts.

## Requiring a warm target

`RUSTRIGHT_REQUIRE_WARM=1 rustright cargo build` (any root compile) asks the broker to run only on a warm target. At
START, after the workspace and its target generation are resolved and before anything is spawned, the broker applies
the same warm verdict it uses for warm `check`/`clippy`: the target is non-empty and the generation's last good build
used the same toolchain and `Cargo.lock`. A cold target is refused, not built: the job ends `REJECTED` with
`RK_TARGET_COLD: the target generation <n> of <workspace> is cold (<reason>); the request required a warm target,
nothing was spawned`. Every root compile that sent the flag, warm or refused, carries
`warmthAtStart: {warm, reason, generation}` in its receipt. Without the variable nothing changes.

Warm target reuse remains required by reset plan. Broker no longer emits fingerprint/rebuild-cause judgements; explicit requireWarm refuses a missing or incompatible target before spawn.

## Gate admission before every compile

Gate runs Class A on committed source, holds snapshot owner lock & submits from that snapshot with `RUSTRIGHT_GATE_COMMIT` plus `RUSTRIGHT_CLASS_A_VERDICT`. Broker validates commit/tree/repository/workspace verdict bindings & live owner lock before queueing & immediately before process release. Missing verdicts refuse with `RK_CLASS_A_INVALID`; invalid commit markers use `RK_GATE_REQUEST`. Noncompiling probes remain available. Token-verified nested compiler descendants inherit their admitted parent's binding.

Gate-bound jobs retain app's existing output directory & one-app scheduler exclusion. Filesystem write confinement is removed; OS process containment, internal-drive output refusal & post-job snapshot tree verification remain. Snapshot mutation or unproven process death fails caller outcome; receipt retains actual process exit separately.

Root Cargo/adapter CLI results emit `rustright-result` with request ID, actual exit/signal, output directory, durable receipt path & receipt persistence. Refused/invalid root requests use same format. Receipt `gate` binds commit, tree, snapshot, verdict & snapshotUnchanged. CI still verifies ES256 receipt signatures against enrolled pins; local gate does not verify per-call signatures.

Carrier, grant, lease, qualify, consume & forecast commands are retired. Legacy ownership files are read only for migration/reaping proof, never admission. See [source retirement inventory](results/2026-11-09-reset-source-retirement.md) for prepared acceptance cases.

## Knowing you are under test

Every job started by `rustright cargo test`, `cargo nextest` or `cargo bench` runs with
`RIGHTKIT_UNDER_TEST=1` in its environment. The test binary, and any engine or sidecar it
spawns, inherits it (unless a program clears its environment on purpose). `build`, `check`,
`clippy` and `run` never carry it. Use it to refuse real per-user folders in a test: a resolver
that sees the variable should fail instead of falling back to the user's real data location.
Every job also carries `RIGHTKIT_JOB_ID=<request id>`.

## Priority tiers order queued work

`scheduler.priorityTiers` puts tier 1 first & other configured tiers ahead of untiered queued jobs. Priority never cancels running work; resource & app-exclusion limits still apply. Forecast, progress-based preemption & automatic requeue are retired. Cancellation ends request; resubmission uses new ID after required gate checks.

## Moving work up the queue (#103)

The owner can reorder the queue at any time. A promotion moves queued work to the top of the queue (`FIRST`, the
same rank as RustRight's own jobs). Running jobs keep their permits.

```bash
rustright queue                      # queued jobs in queue order, then the running ones (--json for the raw LIST)
rustright queue promote bogusyogi/herdright --approved-by "Adrian: HerdRight demo today" --for 4h
rustright queue promote <job-id> --approved-by "Adrian"
rustright queue clear bogusyogi/herdright
```

- Every promotion needs `--approved-by`, the owner's note. It is recorded with the promotion, in the `PROMOTED` job
  event and in the broker log, so every reorder shows who approved it and when.
- A repository promotion applies to its queued jobs now and to its new jobs until it ends (`--for`) or is cleared.
  It is kept in `queue-promotions.json` and survives broker restarts.
- A job promotion is kept in the job's journal record (#102), so it survives a restart too.
- The standing order (RustRight first, RightKit second) is `scheduler.priorityTiers`; see above.

## Same-app work queues

Distinct root requests for one app queue behind its active root. Exact duplicate active requests refuse with `RK_APP_BUILD_IN_PROGRESS`. Optional caller run identity is diagnostic; it never cancels or supersedes another request. Apps keep one warm output target.

## Heavy runs: one at a time

A run that loads something large (a local model server, a multi-gigabyte fixture) declares an
exclusive class. The broker runs at most one job holding a class per machine and queues the next
behind it; `rustright status <id>` shows the blocker `exclusive:<class>` and the holder's id.

    RIGHTKIT_EXCLUSIVE=mac-heavy-model rustright cargo test -p <package> --features local-models

`mac-heavy-model` is the reserved name for real-model runs on the Mac. Several classes are
separated by commas. Names use `a-z`, `0-9`, `-`, `_` and `.`; a malformed name is refused. A job
that declares nothing is unaffected. This only covers runs that go through the broker: a binary
started directly from a shell is not seen.

## A quiet host for timing-sensitive tests (quiet lease)

Browser fixtures, hang watchdogs, daemon, TLS and job-queue tests fail when another chat's build shares the
host, and pass alone. A quiet lease gives them the host without refusing anybody: while it is held the broker
queues every other root (it refuses none) and starts only the roots that run under the lease.

    id=$(rustright quiet acquire --ttl-ms 600000 --wait-drain-ms 120000 --reason "local gate: timing tests")
    RUSTRIGHT_QUIET_LEASE=$id rustright cargo test -p <package>
    rustright quiet release $id

`acquire` raises the gate at once, waits for the foreign work already running to finish (it is never
cancelled), then prints the lease id. If the host has not gone quiet within `--wait-drain-ms` it exits
non-zero with `LEASE_TIMEOUT` and holds nothing. `RUSTRIGHT_QUIET_LEASE=<id>` makes a root part of the
lease; nested jobs ride their root and need nothing. A root that names a lease that is gone runs as an
ordinary root. At most one lease at a time; a second `acquire` waits for the first within its own wait.

RustRight's and RightKit's own builds (`FIRST` and `SECOND`) go first (rustright#133). While a lease is
draining they pass its gate, and it is not granted until none is running or queued. Once it is granted they
queue like any other root, so nothing starts beside the measured work, and the lease reports them:
`priorityWaiting: true` (with `priorityWaitingCount`) in `quiet status`, on its `lease`, and in `LIST`'s
`quietLease`, plus one `QUIET_LEASE_PRIORITY_WAITING` event. The holder releases at its next checkpoint;
the broker never ends a held lease early for them, so the TTL still bounds the wait. A steady stream of
them can keep a draining lease from being granted until `--wait-drain-ms` runs out (`LEASE_TIMEOUT`, nothing
held). `priorityWaiting` is also true on a draining lease while one of them is queued.

A lease ends by `release` (idempotent), at its TTL (30 minutes at most, from the grant), when its holder
is gone (the parent of `acquire` by default, the enclosing broker job when run inside one, or the pid
named with `--holder-pid`; `--holder-pid 0` names none, so only the TTL ends it), or when a cutover takes
the drain fence (`LEASE_CANCELLED_CUTOVER`). Each end lifts the gate and starts what it held, in queue
order. `pause-admission` is a separate mechanism and is untouched (see below). The lease lives in broker memory: a
broker restart ends it.

`rustright quiet status` prints JSON: the lease in force, `inFlightOthers` and `queuedBehind` now, and the
recent ends with both counts at grant (`atGrant`) and at release (`atRelease`). `health.json` carries
`quietLease: {id, state, owner, remainingMs, queuedBehind, priorityWaiting, priorityWaitingCount}` while one is in force. A job's receipt records
`scheduler.quietLease` (the lease its permit was granted under), and `events.ndjson` has
`QUIET_LEASE_REQUESTED`, `QUIET_LEASE_GRANTED` and `QUIET_LEASE_ENDED` with the lease id, so a receipt
proves a test ran inside a quiet window. A job held by a lease shows the blocker `quiet-lease`.

## When the Mac's internal disk is nearly full

Builds and workspace writes are held while less than 10 GiB is physically free on the Mac's
internal volume. The job stays `QUEUED` at step `host-internal-disk` with a blocker of that
name showing the free and floor figures, and starts by itself when space is back; nothing is
refused and nothing needs resubmitting. `rustright status`, `list`, `attach` and `cancel` still
answer, and so do requests the broker classes as control or analysis; `cargo metadata` counts
as a workspace write (it can rewrite `Cargo.lock`) and is held with the builds.

## A heavy run that is not a cargo command

`rustright run -- <command> [args...]` submits `<command>` as a broker job through the external-command path,
exactly as `rustright cargo <command> [args...]` does, so `RIGHTKIT_EXCLUSIVE`, streaming and exit-code
passthrough behave the same. The broker's policy decides: a command the host has not registered as an
`externalCommands` entry is `RK_UNKNOWN_COMMAND`. (`rustright run <adapter> -- <args>` is the separate adapter form.)

An adapter registered with `"compile": true` (a JS build step, for example) requires gate commit, passing Class A & live owner like Cargo. Its app claim remains exclusive; verified nested compiler children inherit its admission. Its path arguments are
bounded by value kinds (`relpath`, and for flags `scratchPath`, `relpathOrScratchPath`, `scratchPackDir` inside the entry's `scratchRoot`), and an
interpreter entry with `scriptPositional` runs only a script inside the workspace. See `docs/contracts/attested-runs.md`, section 2.

A compile adapter sets `"snapshot": true` (it needs `compile`) to accept gate-bound execution from snapshot. `"snapshotSubcommands": ["exec", "run", "pack"]` (needs `snapshot`)
limits such a call to those command tokens: the first non-flag argument, after leading global flags such as `-r`, `--workspace-concurrency=1`
or `--dir <relative>`. In a snapshot-bound call an absolute path argument (also `--flag=<abs>`) must lie inside the snapshot or the managed
output directory and never inside `scratchRoot`; `--dir` and `--prefix` must be relative; only a `scratchPackDir` flag (`--pack-destination`)
may name a path outside.

`rustright doctor [--json]` prints a read-only health report without needing a build: broker reachability and
READY phase, the runtime path and version, the `agent-bin` entries, and the data-root free space. It exits 0 when
the broker is READY and 1 otherwise.

The broker wraps `cargo`, `rustc` and `rustdoc` only. To put any other command (a Python
benchmark, a model server) inside a broker job, so it holds the class, waits for the memory guard
and the disk floor, is measured, and stops with the job, run it through the small runner crate
kept in this repository at `tools/heavy-run`. Copy that directory to a private location first (a
live copy is at `/Volumes/D/claude/tmp/heavy-run`).

    cd /Volumes/D/claude/tmp/heavy-run
    RIGHTKIT_EXCLUSIVE=mac-heavy-model rustright cargo run --quiet -- <program> [args...]

The command's output streams and its exit code is returned. The child gets the broker's managed
environment (on macOS the real `HOME`; no `HOME` on Linux or Windows, where the broker does not pass one; the broker's `TMPDIR` on the data drive), not your shell's: pass
variables inside the command, for example `/usr/bin/env NAME=value <program>`, and set
`HEAVY_RUN_CWD=<dir>` for a working directory.

## The whole output of a job

A receipt keeps the first and the last 16 KB of a job's output. The whole output (stdout and stderr
in arrival order) is in a file on the data drive of the machine that ran the job; its path is in the receipt at
`output.log.path`, with `bytes` and `truncated` (the file stops at 256 MB). Files are kept for seven
days. For a job that ran on the XPS, read it from the Mac with `win "Get-Content '<path>'"`.

## Installing and updating

Both hosts are bootstrapped already (service, roots, shims, host config). An installed broker is always the gate's compile output,
never a build of ours (Adrian, 2026-10-31: "the only way to build is through the gate, through the broker on mac and dell ... so always
gate, on strict exception outside the broker but still through the gate"; rightkit `docs/GATE-CONTRACT.md` §1A). The procedure is
[tools/install/README.md](../tools/install/README.md): `rightkit-gate --to compile` at the commit, then `tools/install/mac-local-stage.sh`
on the Mac and `tools/install/xps-stage.ps1` on the Dell. Both install only the bytes the gate's receipt for HEAD vouches for.

The commit-snapshot candidate route (`scripts/build-candidate.*` with `scripts/bootstrap-*`, Sage ruling S-2026-10-30-RR-NATIVE) ran
the toolchain's cargo outside the gate. It is retired and its scripts are removed (2026-11-01).

A new host with no broker yet starts with `rustright-install bootstrap` (flags in `crates/rustright-install/src/main.rs`;
without `--apply` it prints the plan and changes nothing), then the stage script.

**Host config.** `config.json` in the control root: macOS
`~/Library/Application Support/RustRight/build-control/config.json`, Windows `D:\.rustright\config.json` (`%LOCALAPPDATA%\RustRight\build-control\config.json` on the internal-drive layout);
before the managed-roots migration `~/Library/Application Support/RightKit/build-control/config.json` and `D:\.rightkit-managed\config.json`. The broker
reads it at start: after an edit, restart it with the drain-safe restart below (`--apply`).

**No gate to pin.** The broker runs no RightKit gate, no `@rightkit` package and no Node, so there is nothing to
install or pin beside it. `buildRules.checkAdmission` is a retired config key; the config migration renames an old
`trustedGate` entry to `admission.trustedEntry` (`RENAMED_KEYS` in `crates/rustright-config/src/config.rs`).

**Verify.**

1. The live runtime names the commit: macOS
   `python3 -c 'import json,os;print(json.load(open(os.path.expanduser("~/Library/Application Support/RustRight/runtime/runtime-manifest.json")))["sourceRevision"])'`
   and `launchctl print gui/$(id -u)/dev.rustright.broker | grep state`; Windows
   `(Get-Content -Raw D:\.rustright\runtime\runtime-manifest.json | ConvertFrom-Json).sourceRevision` and
   `Test-Path \\.\pipe\rustright-broker`. The bootstrap script checks both and prints `LIVE ...`.
2. A compile goes through: `rustright cargo check`, then `rustright list` and `rustright status <id>`. A second
   `rustright cargo check` on the same commit shows `cached: true`.

A broker install drains: it waits for work in flight and never kills it. The restart itself takes
a few seconds. A submission during that moment waits and then runs. `right-release dev` does not
yet wait through it and can fail; rerun it.

To restart a broker without changing its runtime, never `taskkill` it or `schtasks /Run` by hand:
that skips the drain and loses queued jobs. Use the drain-safe restart:

```
rustright-install restart --platform <win32|darwin> --control-root <dir> [--endpoint <pipe|socket>] [--drain-timeout-ms N] [--apply]
```

Without `--apply` it prints the drain state and changes nothing. With `--apply` it fences new
admissions, waits up to `--drain-timeout-ms` (default 0: probe once) for in-flight jobs, then stops
and starts the broker (Windows: the scheduled task, `--task-name`; macOS: the launchd label,
`--plist`, `--label`, `--uid`). If jobs are still in flight it refuses and leaves the broker running.
It needs no elevation. A killed restart leaves its fence file
(`<control root>/build-control/state/cutover-drain.json`, `rightkit-build-control` before the managed-roots migration); remove it once its `pid` is gone.

## Public repositories

The broker no longer reads `.rightgit.json` or refuses CI-only repositories: that right-git rule is RightKit tooling.
The cutover removes `buildRules.refuseCiOnlyRepositories`, `ciOnlyExempt` and `ciOnlyLocalCommands` from the host config.

## Forwarding variables to `cargo test`

A client's environment does not reach the test binary: the broker runs it with its own managed
environment. A repository can commit a `.rustright-test-env.json` (legacy `.rightkit-test-env.json`) naming the variables its tests read.
The host admin can also allow names per repository with `buildRules.forwardTestEnv` in the broker
config:

```json
"buildRules": { "forwardTestEnv": { "Orthic-Labs/postright": ["POSTRIGHT_E2E_ONLY"], "*": [] } }
```

Keys are `owner/name` (the repository's `origin`, case-insensitive) or `*` for every repository. Names
that are broker-controlled or redirect code loading (`PATH`, `RIGHTKIT_*`, `CARGO_*`, `RUST*`, `LD_*`,
`DYLD_*`, `CC`, `CXX` and the like) are refused when the config loads. The one exception is
`RIGHTKIT_ORT_TEST_DYLIB` and `RIGHTKIT_ORT_TEST_DLL_DIR` (where a test finds the ONNX Runtime
library): exactly these two `RIGHTKIT_*` names may be listed, and they stay refused for a repository
the admin config does not list them for. A repository's own `.rightkit-test-env.json` cannot declare
them, and every other `RIGHTKIT_*` name is still refused. The client names the variables to
send in `RIGHTKIT_FORWARD_ENV` (comma-separated), and only those that are set are sent:

```
RIGHTKIT_FORWARD_ENV=POSTRIGHT_E2E_ONLY POSTRIGHT_E2E_ONLY=x rustright cargo test ...
```

The broker accepts a name from `forwardTestEnv` only for `cargo test`, and only for a matching
repository; anything else is refused with `RK_TEST_ENV_UNDECLARED` naming the variable. The receipt
lists the admitted names under `forwardedEnv` (names only, never values), and `testEnvironment` shows
a digest of each value.

## Agents never write to the internal drive

Before it spawns anything, the broker resolves the job's effective write locations and refuses the job
when one is on the system volume: `TMPDIR`, `TMP`, `TEMP`, `CARGO_TARGET_DIR`, `CARGO_BUILD_TARGET_DIR`,
`CARGO_HOME`, `SCCACHE_DIR`, and the cache roots a job carries (`npm_config_cache`, `PNPM_STORE_DIR`,
`PIP_CACHE_DIR`, `HF_HOME`, `XDG_CACHE_HOME`, `UV_CACHE_DIR`, `NUGET_PACKAGES`) when set. The refusal is
result `REJECTED`, exit 125, code `RK_INTERNAL_DRIVE_REFUSED`, and the message names the variable and path.
Nothing spawns.

- Unix: the path (or its nearest existing ancestor) is on the system volume when its `st_dev` equals that of
  `/` (on macOS also `/System/Volumes/Data`).
- Windows: the path's drive, after canonicalisation, is `%SystemDrive%` (normally `C:`).
- Read-only toolchain paths (`RUSTUP_HOME`, the toolchain binaries) are not write locations and are never
  refused. The Dell toolchains still live on `C:` until a later move.
- The receipt records `writeLocations` for every job. `OUTPUT_DIR` records a managed output directory pinned in the tool's arguments.
- Labs and tests can turn the guard off with `"buildRules": { "allowInternalDriveWrites": true }`
  (default `false`).

## Android builds (cargo-ndk)

`rustright cargo ndk -t arm64-v8a -t x86_64 --platform 28 -o <jniLibs> build -p <package>` is one
compiling job in the Build lane, so a repository's one-build slot is taken once for both targets.
The same rules as any build apply: the dev profile only (`--release`, `-r` and shipping `--profile`s
are refused anywhere on the line, `RK_PROFILE_NOT_DEV`), no `--target-dir` or `--config`.

- Targets: `aarch64-linux-android` (`arm64-v8a`) and `x86_64-linux-android` (`x86_64`) are always
  registered, for `--target` as well (`rustright cargo check -p <package> --target aarch64-linux-android`).
  Other ABIs are refused.
- cargo-ndk's own options are `-t`/`--target`, `-p`/`--platform`, `-o`/`--output-dir`,
  `--manifest-path`, `--no-strip`, `--link-builtins`, `--link-libcxx-shared` and `--bindgen`; the Cargo
  subcommand after them is `build`, `check`, `clippy` or `rustc`. `--target` after the Cargo
  subcommand is refused: the targets are cargo-ndk's `-t`. Anything else is `RK_COMMAND_DENIED`.
- `-o` must stay inside the workspace, symlinks included (`RK_NDK_OUTPUT_DENIED`).
- The host registers cargo-ndk like any external command: a digest-pinned tool plus an
  `externalCommands` entry `{ "shim": "cargo", "command": "ndk", "toolId": "<id>", "lane": "BUILD",
  "digest": "<sha256>" }`. Unregistered, `ndk` is `RK_UNKNOWN_COMMAND`.
- cargo-ndk runs the registered Cargo inside the job (`CARGO`), with the generation's target
  directory in `CARGO_TARGET_DIR`. It finds the NDK through `ANDROID_NDK_HOME` or `NDK_HOME`, taken
  from the broker's own environment (the caller's is not passed); it must be an absolute path
  without `..`. The linker, `CC_<triple>`, `AR_<triple>` and `RUSTFLAGS` cargo-ndk sets are its own
  and need no allowance; a request that sends them (with the NDK root in the same request) is
  accepted only as paths under that root and, for `RUSTFLAGS`, linker arguments.
- The managed toolchain needs the Android `rust-std` targets (`rustright rustup target add
  aarch64-linux-android x86_64-linux-android`, one target per command); the broker does not
  install them.

## Windows link warning LNK4099 from the prebuilt OpenSSL

A Windows build that links the prebuilt OpenSSL may print `LNK4099` (a missing PDB for an OpenSSL object). It is expected and harmless: the prebuilt OpenSSL library ships without a `.pdb`, so the linker has no debug information for those objects. The link still completes and the binary is unaffected. Do not treat the warning as a failed build.

## The final binary

Take the path of a built binary from Cargo's own output
(`rustright cargo build -p <package> --bin <name> --message-format=json`, field `executable`).
The broker never writes into a `target` directory, but other build steps in a workspace can
overwrite the convenience copy under `debug/`.

## Environment variables for tests

`rustright cargo` does not pass the caller's environment to the build: a variable set around
`rustright cargo test` is unset inside the test. A repository whose tests need some commits
`.rightkit-test-env.json` at its root (or at the Cargo workspace root, which wins):

```json
{ "schemaVersion": 1, "names": ["CUTRIGHT_FFMPEG", "CUTRIGHT_FFPROBE"] }
```

- The client forwards the caller's values for those names only, and only with `cargo test`, `bench`,
  `run` or `nextest`. A declared name the caller has not set is left out.
- The broker reads the same file from the workspace it resolved and refuses any forwarded name it
  does not list (`RK_TEST_ENV_UNDECLARED`); a malformed file is `RK_TEST_ENV_INVALID`.
- Names the broker controls or that redirect code loading can never be declared: `PATH`, `HOME`,
  the temporary directories, `RIGHTKIT_*`, `CARGO*`, `RUST*`, `LD_*`, `DYLD_*`, `SCCACHE*`, and
  interpreter start-up variables such as `PYTHONPATH` or `NODE_OPTIONS`.
- Also refused, however a name is listed (rustright#116): variables the broker sets for every job
  (`MAKEFLAGS`, `MFLAGS`, locale), ones that change what a build compiles, links, fetches or trusts
  (C flags, per-target compilers, `CC`/`CXX`/`LD`, `CMAKE_*`, pkg-config, `GIT_*`, `SSH_*`, proxies, CA
  bundles, SDK and NDK locations), and names shaped like credentials (`*_TOKEN`, `*_PASSWORD`, `*_API_KEY`).
  A forwarded name never replaces a variable the broker set, in any letter case.
- `RIGHTKIT_MANAGED_ROOT` and `RIGHTKIT_QA_EVIDENCE` point a test's own storage and QA evidence at its
  fixture. A declaration cannot name them: the host lists them in `buildRules.forwardTestEnv` for the
  repository and the caller names them in `RIGHTKIT_FORWARD_ENV`, for `cargo test` only. They are recorded
  in the receipt's `writeLocations` like any write location. Under `RIGHTKIT_UNDER_TEST=1`,
  `rustright storage` refuses the real managed root unless `RIGHTKIT_MANAGED_ROOT` is set.
- The values are never journaled: a forwarded test run that a broker restart interrupts ends
  `INTERRUPTED` and is not re-run. Two runs with different values never merge. The receipt lists each
  forwarded name with `sha256("rustright-test-env-v1\0" name "\0" value)` (`testEnvironment`), not the value.
- An adapter run's forwarded variables (`RUSTRIGHT_ADAPTER_ENV`) are not journaled either: a restart that interrupts such a run ends it `INTERRUPTED`, and the request fingerprint leaves them out.

## Retention: toolchains, the compiler cache, and `rustright prune --dry-run` (#94)

Reclaiming build data is part of the broker's maintenance pass, not a command. Config, all optional:

```json
"retention": { "sccacheCapBytes": 40000000000, "pruneToolchains": false }
```

- `sccacheCapBytes` (default 40 GB) is the compiler-cache ceiling the broker hands to the sccache gateway as
  `SCCACHE_CACHE_SIZE`, when the config has no `buildBudget` block. With a block and no `retention.sccacheCapBytes`,
  the ceiling is `buildBudget.sccache` (55 GB by default). An `sccache.maxSizeBytes` written in the config still wins
  over both.
- `pruneToolchains` (default false: report only, see `rustright prune --dry-run`): each maintenance pass lists the `toolchains/<name>` directories of every
  rustup home a registered tool lives in, and removes one only when all of these hold: no registered tool lives in
  it; `defaults.toolchain` does not name it; no primary checkout (under `buildRules.primaryCheckoutRoots`, a real
  `.git` directory, not a worktree) pins it in `rust-toolchain.toml` or `rust-toolchain` (the checkout root and its
  direct subdirectories are read); the rustup home is inside the managed external root (RustRight-owned); and every
  pin could be read, with at least one primary root configured. Anything else is only reported. A pin `stable`
  keeps `stable-<triple>`; a pin `nightly` keeps every dated nightly. Each removal is logged as
  `RETENTION_DELETED { path, reason: "toolchain-unpinned", bytes }`. This supersedes the earlier rule that
  toolchains are never removed automatically (docs/architecture.md), by Adrian's order of 2026-10-17.

`rustright prune --dry-run [--json]` sends `PRUNE_PLAN` to the broker and prints the plan: each toolchain with its
action (`keep`, `report`, `remove`), its bytes, and the total it would reclaim. It deletes nothing. The same plan
is under `toolchains` in the `STORAGE_GC` result.

### Build budget (`buildBudget`)

`buildBudget` sizes what a host keeps for builds, in six parts, in decimal bytes. A part left out takes its default.
The defaults sum to 250 GB.

| Part | Default | Enforced |
|---|---|---|
| `targets` | 160 GB | Yes: the cap on build targets, trash included, when `bounds.targetCacheCapBytes` is absent. Held to `broker.capacityBytes`. |
| `sccache` | 55 GB | Yes: the compiler-cache ceiling (see `sccacheCapBytes` above). |
| `cargoHome` | 10 GB | No. Reported by `rustright doctor --json`. |
| `toolchains` | 10 GB | No. Reported by `rustright doctor --json`. Toolchain removal is `pruneToolchains`. |
| `trash` | 5 GB | Charged inside `targets`, not added to it. |
| `slack` | 10 GB | The margin below the cap at which the pre-admission check starts a pass; it never refuses a root by itself. Must be smaller than `targets`. |

- `targets` and `sccache` must be at least 1 byte; the other four may be 0. A `slack` at or above `targets` is refused by
  validation (a part left out takes its default, so set `slack` when `targets` is below 10 GB). Bootstrap writes at most a
  tenth of `targets` as `slack`, so a small volume still gets a valid block.
- No `buildBudget` block means no budget: no target cap is derived, and the compiler cache keeps `retention.sccacheCapBytes`.
- Bootstrap writes the block, with `targets` and `sccache` held to the volume's host clamps (45% and 17% of the managed
  volume). It no longer writes `bounds.targetCacheCapBytes` or `sccache.maxSizeBytes`.
- Operator override: edit any part in `config.json`. `bootstrap --force` keeps a valid operator block as it is, in place
  of the generated one. From an older config, only a legacy `sccache.maxSizeBytes` smaller than the budget's `sccache`
  is carried over, and a legacy host-derived `targetCacheCapBytes` is dropped.
- `bootstrap --force` regenerates only what bootstrap writes: `tools`, `shims`, `defaults`, `outputPolicy`, `sccache`,
  the roots, sockets and host-derived bounds (`compileBudgetUnits`, `buildCostUnits`, `buildConcurrency`,
  `gcFreeFloorBytes`). Everything else is carried over from the live config unchanged: `buildBudget`, `ownership`,
  `broker.tempRoot`, the other `bounds`, and every section bootstrap does not write, `externalCommands`,
  `indexRefreshRetry`, `coalesceIdenticalRequests`, `adapters`, `buildRules`, `retention`, `scheduler` and
  `consume`. The plan names each carried setting. A carried section the broker would no longer accept is left out and
  not named, so read the plan. Bootstrap still refuses to drop a tool the live config names.
- `rustright doctor --json` reports the effective caps under `caps`, and each part under `buildBudget` with its source:
  `operator`, `host` or `default`.

### Other keys

- `buildRules.warmRepositories`: `owner/name` repositories whose primary checkouts stay warm for the budget. Lower-cased,
  and `*` is refused. Left out, the pins are the scheduler's priority tiers (by default the RustRight and RightKit
  repositories). `[]` pins nothing.
- `retention.idleDays` (default 1) and `retention.primaryIdleDays` (default 14): current behaviour, superseded by the contract, which allows no automatic eviction of a repository's single managed generation target (BROKER-CONTRACT.md §3: it changes only on an explicit, logged, owner-approved event). Today: the stale windows, in days, for a
  non-primary target and a primary checkout's target. Each is at least 1. With no `buildRules.primaryCheckoutRoots`
  nothing counts as a primary checkout, so `primaryIdleDays` applies to every target.
- `retention.wsCapBytes` is deprecated. It is range-checked and ignored.
- `bounds.gcIntervalMs` (default 900000, minimum 60000): how often a maintenance pass runs on its own, builds running
  or not. Any pass that applies restarts the clock; a requested dry run does not.
- `bounds.gcFreeFloorBytes` (bootstrap writes 10% of the managed volume) is armed by default: when free space is under it, a pass
  shrinks the effective cap to what keeping the floor allows, and pins and top-K no longer protect a target. No dry run is needed to arm
  it. The sequence for a host (hand-add `buildBudget`, check `rustright doctor --json`, read a dry run, then allow the first applied pass)
  is in `docs/disk-usage.md`, under *Free-floor eviction*.
- `bounds.incrementalTrim` is `on` by default, and `buildRules.reclaimBuildTargets` is `true` by default.
  `buildRules.holdDeletions` stays off by default, but it now holds only the classes described in `docs/disk-usage.md`.

## Pausing admission (#132)

`rustright pause-admission [--reason <text>] [--hold | --holder-pid <pid>]` refuses every new root job (running
jobs and nested compiler calls continue) and survives a broker restart, until `rustright resume-admission`. A
wrapper that pauses around its own work should name a holder: the broker then lifts the pause by itself once that
process is gone, so a crashed wrapper never leaves the host refusing every build. `--hold` names the process that
ran the command (the wrapper script or shell); `--holder-pid` names any other (`0`: none). The reply shows the
holder. Release
tooling never needs it: a cutover's drain already holds new work and lets running jobs finish. Prefer a quiet lease
(`rustright quiet acquire`), which queues instead of refusing.

An activation fence names the installer that wrote it. If that installer is gone while the fence is still `PENDING`
and the broker it names is the one running, the broker logs `ACTIVATION_FENCE_ABANDONED` and serves instead of
refusing every request with `RK_ACTIVATION_PENDING`. A failed cutover reports both the restore failure and the failure
that caused the rollback, says "broker restored" only when the prior runtime really is back, and otherwise keeps the
rollback journal. Writing a shim or service file leaves identical bytes alone, and on Windows a running executable
(an agent's `agent-bin\cargo.exe` while its build waits) is moved aside before its replacement goes in, so neither a
cutover nor its rollback fails with "Access is denied" because agents are building.

## One broker per roots, and a broker that stops answering (E2E L6)

A second `rustright-broker` on the roots of a running one exits at once with `RK_BROKER_ALREADY_RUNNING` (same socket: "already listening"; same roots under another socket: "already holds these managed roots"). It never removes the live broker's socket and never writes its `health.json`. A socket file whose broker is gone is replaced; a non-socket at the socket path is refused and left alone. A SIGKILLed broker is a zombie until its parent reaps it, and a restart in that window is refused the same way until it is reaped.

`rustright list`, `status`, `cancel`, `prune`, `pause-admission` and `resume-admission` wait at most 30 seconds for the broker's single answer; against a stopped or wedged broker they exit 125 with `RK_OPERATION_DEADLINE ... did not answer <command> within 30 s (stopped or wedged?)`. `rustright doctor` waits 10 seconds and reports the broker as not reachable. `attach` and a submitting client are not bounded this way: they follow the job. `rustright attach <id>` reconnects to observe stored outcome after broker restart; requests are never replayed. Once it has reached broker it follows that request; against a broker that is not running at all it still fails at once.

`health.json` carries `tasks`, `health` (`OK` or `DEGRADED`) and `degradedTasks` for the required periodic tasks (queue and cache heartbeats, maintenance GC, directory census). An activation fence that is not an object with state `PENDING` or `COMMITTED` refuses work with `RK_ACTIVATION_FENCE_INVALID`, as an unreadable one does. SIGTERM during start-up waits (up to 15 s) for the service being created, then stops it and releases the singleton before exiting.
