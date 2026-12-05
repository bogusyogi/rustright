# Parity suite: the cutover gate
> **Historical note.** The Node broker side of this suite, the `--brokers` option (only `rust` remains meaningful) and the C1/C2 cutover scenarios are retired: the Node broker is deleted and the Node-to-Rust cutover is done. This page records how the cutover gate was run and is not rewritten; run the Rust-only scenarios.


Approved by Adrian (9 October 2026): the cutover gate on each host is an end-to-end suite that runs real builds through both brokers. Unit tests stay only where they pinpoint failures e2e cannot trigger on demand (PID reuse, lock races, probe timeouts under load).

## After Node is retired (Adrian, 9 October 2026)

Once the Node broker is switched off on both hosts, this suite replaces the unit tests that mirror the implementation. Keep focused unit tests only where they pinpoint what e2e cannot trigger or observe: path semantics, state-file and wire compatibility, PID reuse, lock races, probe timeouts. Until the switch-over, the ported unit corpus stays as the safety net.

## Lab

Every run gets an isolated lab, never the live broker's roots:

- data root: `<data volume>/.rustright-lab/<run-id>/data` (same volume as the live data root, so clonefile/rename semantics match)
- control root: a short managed-volume path (`/Volumes/D/scratch/rustright-lab/rr-lab-<id>` on macOS; `D:\scratch\rustright-lab\<id>` on Windows). Compiler temp and the sccache gateway socket live below it. This preserves the broker's internal-drive refusal without an exception; the Mac socket remains below its 104-byte limit.
- config: derived from the live broker config (tools, digests, shims, external commands, defaults, bounds) with every path, socket/pipe, singleton and sccache gateway port replaced by lab-private values
- brokers under test: the Rust `rustright-broker` binary and the Node broker (`packages/build-control-broker/src/broker.mjs` in RightKit before `8d886e91`), each with its own lab, never both on one lab at once except in the cutover scenario

The harness never touches the live data root, live socket, live sccache gateway or live agent shims. It runs one heavy build at a time unless a scenario needs concurrency.

## Scenarios

| ID | Scenario | Pass condition |
|---|---|---|
| P1 | Build parity per app | Rust and Node: same exit code, same set of output artifacts (hash equality is reported, not required), same Cargo diagnostics (stderr payload, broker diagnostics compared separately) |
| P2 | Warm no-op | Second build of an unchanged app is warm on both (freshness receipt `warm`, no crate recompiled) |
| P3 | Concurrent same-app builds | A different command line for the workspace queues behind the first (workspace exclusion); an identical second request is refused `RK_APP_BUILD_IN_PROGRESS` (interface item 20); both builds succeed; one generation; no interleaved writes |
| R1 | Cancel mid-build | Tree verified dead (`REAPED`), generation retained warm, next build warm |
| R2 | Kill broker (SIGKILL) mid-build, restart | Restart reaps or pins: `REAPED` keeps the generation warm; `REAP_PENDING` rotates + pins; no deletion of the old generation while its writer lives |
| R3 | Client disconnect mid-build | Broker survives; job finishes or is cancelled per policy; receipt written |
| V1 | Data volume missing | A build passes on the mounted volume; detached while idle, `STATUS` reports `DATA_ROOT_UNREADABLE`, a build submitted then is refused with that code before any job starts, and `lifecycle.ndjson` records `DATA_ROOT_UNAVAILABLE`; reattached at the same mountpoint, `DATA_ROOT_RESTORED` is logged and the next build exits 0 |
| V2 | Disk full | Admission below the floor is admitted (no refusal) and logs `STORAGE_LOW` with a receipt `storage` object; a mid-build crossing of the floor cancels nothing, the job ends by its own outcome and a `STORAGE_LOW` event with stage `running` is logged; no false-success receipt |
| C1 | Cutover | Node broker builds every app warm; stop Node; start Rust on the same lab roots; every app's next build is warm (zero migration-induced cold starts); receipts and state readable by both |
| C2 | Rollback | After C1, stop Rust, restart Node on the same roots; builds still warm; Node reads Rust-written state |

V1/V2 use a disposable disk image (macOS `hdiutil` sparse image, Windows VHD) as the lab data volume, so detaching or filling it never affects real disks.

## Known limitation: artifact hashes

`compare_builds` (`crates/rustright-parity/src/scenarios/build.rs`) makes all hash equality non-blocking. Binaries and rlibs embed lab paths and build metadata that differ between the two brokers' target directories, so hashes legitimately differ (observed: 0/26 equal for `cutright`, 4/16 for `genright`). P1 therefore verifies exit code, normalised diagnostics, checkout commit and artifact-set equality only; content equivalence of artifacts is not proven.

## Known limitation: Node side (#51)

The Node broker was deleted from RightKit (`8d886e91`; `64e6b7e9` removed the last Node client lookup) and the Node runtimes are retired on both hosts. The suite's Node side (`crates/rustright-parity/src/broker.rs`) is lab-only: it needs a Node checkout from before `8d886e91` and cannot run against a live Node broker.

## Rust-only mode

`rustright-parity run ... --brokers rust` exercises the Rust broker alone, for hosts without a Node broker. P1 passes when each app builds with exit 0 (the artifact list is recorded); P2, P3, R1, R2, R3, V1 and V2 evaluate the Rust side's pass condition only; C1 and C2 are reported as `skipped: node retired` (`skipped: true` in the report, never a pass). A skipped scenario does not fail the report, but a report where nothing ran does not pass. The default is `--brokers both`.

## Output

`rustright-parity run --host <mac|windows> --apps <apps.json> --scenarios <ids>` writes `parity-report.json` (per scenario: pass/fail, evidence paths, timings, broker/runtime identities, commit) and exits nonzero on any failure. The report is the activation evidence Adrian approves.
