# RustRight

The managed Rust build broker for macOS and Windows: a local-first build, cache, and resource-management layer over unmodified Cargo and rustc. It replaced the Node RightKit broker, which was deleted.

## Names

Adrian, 2026-10-17: RustRight is the proper name. The client is `rustright` (`rustright cargo ...`); the old name `rightkit` is retired (#91): run under that name the binary prints one stderr line, exits 125 and submits nothing to the
broker, the installer no longer writes it, and an upgrade removes the `rightkit` forwarder an earlier install wrote (a file of that name that is not a RustRight shim is left alone). The Mac service is `dev.rustright.broker` and the Windows task is `RustRightBroker` with pipe `\\.\pipe\rustright-broker`.
The live runtime sits at its final RustRight path, apart from the shared roots: `~/Library/Application Support/RustRight/runtime/` on the Mac and `D:\.rustright\runtime\` on the XPS.
The roots are RustRight's (Adrian, 2026-11-04: the broker's data is not RightKit's): data root `/Volumes/D/.rustright` and `D:\.rustright`, Mac control root `~/Library/Application Support/RustRight/build-control`; RightKit's gate data
stays in `.rightkit-managed`. A host moves with `rustright-install cutover --migrate-managed-roots` ([the contract](docs/contracts/managed-roots.md)); until then it keeps the old names and everything reads both.
The runtime is already at its final path so the macOS grant never changes again. The signed bundle keeps its id
`dev.rightkit.rustright-broker` on purpose: macOS privacy grants are keyed to it. See [the architecture](docs/architecture.md) and [using the broker](docs/using-the-broker.md).

**Status:** live on the Mac and the Windows XPS, both `rustright-e1de426` (read back 2 November 2026; see [STATUS.md](STATUS.md)). Verification evidence, known gaps and activation history are in [docs/porting-plan.md](docs/porting-plan.md); no benchmark results or measured savings are claimed.

## Architecture and implementation plan

Read the [full RustRight architecture plan](docs/architecture.md), version 0.2, dated 8 October 2026.

The plan covers storage accounting, isolated managed build directories, sccache integration, build admission and scheduling, safe cleanup, rebuild diagnostics, CLI design, validation, and long-term maintenance.

## Delivery sequence

| Gate | Required outcome |
| --- | --- |
| RR0 | Read-only inventory and representative baseline measurements. |
| RR1 | Transparent Cargo broker with coordinated builds and reliable cancellation. |
| RR2 | Managed storage, compatible artifact paths, and external-volume safeguards. |
| RR3 | Proven-safe reclamation under concurrency and failure conditions. |
| RR4 | Measured improvements in total storage and developer workflow, not just cache-hit rate. |
| RR5 | Validation with independent applications. |

The full plan defines acceptance criteria and safety boundaries for each gate. RustRight's CLI remains independent of [SwiftRight](https://github.com/bogusyogi/swiftright).
