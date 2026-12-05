# ADR 0001: RustRight is a Rust program

Date: 8 October 2026
Status: accepted (Adrian)
Supersedes: `architecture.md` §3 "Extract the existing RightKit Node broker", §16 decision 1 "Extract; measure before rewriting"

## Decision

RustRight's broker, client shim and CLI are written in Rust. The Node broker in `bogusyogi/claude:tools/rightkit/packages/build-control-*` is the behavioural specification and the extraction baseline, not the shipped runtime. Porting time was explicitly excluded from the decision.

## Why

1. **No Node at runtime.** Adrian's standing rule. The broker is a long-lived per-user service; a Node runtime is the one runtime dependency RustRight would otherwise carry.
2. **Narrow Full Disk Access.** Today FDA is granted to `~/.nvm/versions/node/v26.8.1/bin/node`, so every Node script on the Mac inherits it, and an nvm upgrade silently revokes it. A single signed `rustright-broker` binary carries its own TCC grant and stable code-signing identity (§7, debug profiles).
3. **The P1 defects are invariant bugs.** GC deleting an unreaped writer's generation, coalescing that skips follower admission, and probe failure cancelling live jobs are all "state transition allowed that should not be". Generation pins become RAII guards (`GenerationPin` is released only by drop after verified death); job states become enums whose transitions are exhaustive matches.
4. **Shared native primitives.** `rightkit-process` (owned children, process-group / Job Object containment, reap outcomes) and `rightkit-fs` (atomic writes, owner-only files, `clonefile`) already exist as crates. The broker stops duplicating them in Node C addons.
5. **Per-invocation cost.** Every `rustright cargo` spawns Node today (§14 "Measure shim overhead"). A static client starts in milliseconds.

## Consequences

- **Wire compatibility is mandatory.** The broker keeps protocol `rightkit.build-control.client.v2`: one NDJSON request per connection over a mode-0600 Unix socket or a DACL'd named pipe, `HANDSHAKE` first, `RESULT` last. Agent hooks, `release/managed-cargo.mjs` and the remote worker keep working unchanged against the Rust broker.
- **State compatibility is mandatory.** `<data-root>/rightkit-build-control/ws/<key>/g/<gen>/{target|t}`, schema-1 `state.json` (including `leaves`), `adoption.json`, receipts and NDJSON logs are read and written in the existing formats (§16 migration gate). No migration-induced cold starts.
- **The Node test suite is the conformance spec.** Every ported module carries Rust tests derived from the corresponding `*.test.mjs` cases; the P1/P2 fixes in §13–13.2 ship as new tests that fail against the Node behaviour.
- **Bootstrap.** The broker builds Rust but is itself Rust. Releases ship a prebuilt, signed `rustright-broker`/`rustright` pair; the live Node broker remains the build host for RustRight until the Rust broker passes its parity gate on each host, then builds its own successor.
- **Commands.** `rustright cargo …` is canonical. The same binary answers to `rightkit` (argv[0]) during migration. Agent shims (`cargo`, `rustc`, `rustdoc`, `rustup`, …) are links to `rustright` that submit `MANAGED_AGENT` requests and never spawn a real toolchain.
- **No cutover without parity.** The Rust broker replaces the Node runtime on a host only after: the RR1 fixture matrix passes on that host, the §16 migration fixtures show zero migration-induced cold starts, and Adrian approves activation for that exact commit (§12.9).

## Scope of v1 (this port)

In: protocol, config & managed roots, command/environment policy, Cargo config screening, process containment & identity, scheduler (with starvation reservation), thin state (generations, GC, adoption, **unreaped-writer and consumer pins**, missing-root absence grace), sccache gateway (**probe failure ≠ death**), job service (submit/watch/status/cancel/list/drain/storage-gc, coalescing **off by default**), data-root probe (**load-aware**), lifecycle log & heartbeat, temp sweep, client CLI & shims.

Later (ported since; Node broker deleted from RightKit in `8d886e91`): ownership admission & agent policy hooks, remote coordinator/worker, class-1 evidence installation, native OpenSSL artifact cache, runtime cutover/bootstrap installers, storage migration CLI.

Agent hook scripts run inside agent CLIs that are themselves Node; they are not RustRight runtime and are out of the no-Node rule.
