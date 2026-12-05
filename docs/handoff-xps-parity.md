# Handoff: finish the XPS Rust-only parity run

**Outcome (9 October 2026, evening):** done; results and root causes are in [porting-plan.md](porting-plan.md) under "Parity, Windows XPS, Rust only" and known gaps 6 and 9. The stall was a harness defect (Windows pipe reads without a timeout), fixed with three other harness defects in `crates/rustright-parity`. The live broker was untouched (PID 21024 before and after).

For the Windows (XPS) agent. Written 9 October 2026 from the Mac RustRight chat, which is retiring.

## Where things stand

- **RustRight** (`D:\Claude\rustright`, GitHub `bogusyogi/rustright`, branch `master`) is the only build broker on both hosts. The Node broker was deleted from RightKit (`8d886e91`), the last Node client lookup was removed (`64e6b7e9`), and Node runtimes, tasks and launchers on both hosts are moved into `.retired-node-20261009` folders.
- **Live versions:** XPS `rustright-9115215` (task `RightKitManagedAgentBroker`, hidden `broker-launch.vbs`, pipe `\\.\pipe\rightkit-build-control`, managed root `D:\.rightkit-managed`); Mac `rustright-972495a`, Developer-ID signed.
- **Docs:** [porting-plan.md](porting-plan.md) is the source of truth for verification state, known gaps and activation history; [parity-suite.md](parity-suite.md) describes the suite. Everything is committed and pushed to origin.
- **Deferred by Adrian:** V1 (data volume loss; the sccache gateway dies with the volume). Don't work on it unless it becomes a real issue.

## The open task

Adrian asked for the full test matrix on the XPS against the Rust broker, to close the "full RR1 matrix not run on the XPS" gap in porting-plan.md.

**Status at handoff (15:35): nothing is running and no scenario completed.** The run started by `D:\Claude\tmp\run.ps1` stalled and then died:

- The lab broker for the first P1 build (`D:\.rustright-lab\P1-rust-rustright-1791536597211-23940-1`, control `%LOCALAPPDATA%\rustright-lab\1b273b4e`, pipe `rightkit-lab-1b273b4e`) printed `LISTENING` at 14:33:18 and nothing more. There is no `READY`, its stderr log is empty, and `events.ndjson` is 0 bytes.
- The harness waited with no timeout for about an hour. The `rustright-parity` process was gone by 15:34, with no "phase A exit" line in `run.log`. It was probably killed with its ssh session: OpenSSH on Windows kills a session's child processes.
- **First job:** find out why a lab broker started from an ssh (session 0) context reaches LISTENING but never READY. Suspects: the data-root probe, the sccache gateway start, or something that needs the interactive session (the live broker runs in session 1). Then decide whether this is a harness defect or a broker defect.
  - Also add a readiness timeout to the harness, so a stuck broker fails the scenario instead of hanging.
- **Relaunch detached so it survives ssh disconnects:** for example `Invoke-CimMethod Win32_Process -MethodName Create`, or a one-shot scheduled task. Don't use `Start-Process` from an ssh session.

The planned run (`D:\Claude\tmp\run.ps1`):

- Phase A: `rustright` with `--brokers rust --scenarios P1,P2,P3,R1,R2,R3,V2,C1,C2`, output `D:\Claude\tmp\parity-xps\rustright` (log `rustright.log`). C1/C2 report `skipped: node retired` in Rust-only mode.
- Phase B: P1 for every other app found by `rustright-parity discover --root D:\Claude`, output `D:\Claude\tmp\parity-xps\p1-<app>`.
- Progress: `D:\Claude\tmp\parity-xps\run.log` (prints `ALL DONE` at the end). Binaries run from `D:\Claude\tmp\pbin`.
- An earlier attempt was interrupted by a reboot (`D:\Claude\tmp\parity-xps-interrupted`); ignore it.

Rust-only mode came from `ec52e09`, and nested third-party clones were excluded in `b6b9869`.

## What to do

1. Fix the stall above, relaunch detached, then wait for `ALL DONE` in `run.log` or for the process to exit. Don't short-poll; check every few minutes.
2. For each report, tabulate app × scenario as pass / fail / skipped.
3. Root-cause each failure as **broker**, **app** or **harness** (the parity crate).
   - An app that fails the same way through `rustright cargo build` outside the lab is an app issue.
   - Known app issue: `rustright` and `heardright` failed P1 on both brokers this morning (exit 101, a `rightkit-qts-ggml-sys` CMake/ninja try-compile).
4. Fix harness defects in `crates/rustright-parity` only, then re-run the affected scenario. Report broker defects with file:line and evidence; don't change broker crates or the live service without Adrian.
5. V2 needs a VHDX through `diskpart`, which requires elevation. If the ssh or session context isn't elevated, report V2 as blocked with the exact error. Don't try to elevate.
6. Confirm the live broker was untouched: same PID before and after, and `rustright cargo check -p rustright-core` in `D:\Claude\rustright` still works.
7. Update porting-plan.md (Verification state, known gap 6, and "Cutover gate: what actually ran"). Commit with a `Co-Authored-By` trailer and push.

## Earlier XPS evidence (already in porting-plan.md)

`D:\Claude\tmp\parity-win\final-2328cfa` holds the Node-vs-Rust run from before the cutover. For `rustright`, P1, P2, P3, C1, C2, R1 and R3 pass, and R2 passes for Rust (Node fails R2). P1 artifact hashes were equal for 0 of 19 artifacts; that check is non-blocking.

## Constraints and gotchas

- **Builds:** only `rustright cargo …`. Never run cargo, rustc or rustup directly.
- **Git on the XPS:** `git pull` and `git push` over HTTPS hung here earlier (credential prompt). If they hang, kill only your own git processes. Transfer commits through a bundle or patch with the Mac (`ssh mac "…"`; checkout `/Volumes/D/claude/rustright`).
- **Other chats on the Dell:** SwiftRight sessions use the Dell desktop (scheduled tasks `SR0S-Fix-*`, `D:\Claude\sr0s-bridge06`). Headless work is fine.
  - Never touch the desktop, focus or input.
  - When SwiftRight asks for a "quiet window" (timing runs), stop launching new scenarios until it says "done".
- **Broker after reboot:** the live broker task starts only at **interactive logon**, so no builds work until Adrian logs in. This is deliberate: a non-interactive principal produced a pipe DACL that interactive clients could not open.
- **No visible consoles:** launch background work hidden.
- **Leave alone:** RightKit `packages/release/README.md` has a one-line RustRight edit left uncommitted on the Mac, because another chat has that file dirty. Don't commit others' dirty files.
- **Known, accepted:**
  - The legacy field name `nodePath` in shim and config JSON now points at the Rust binary.
  - The remote-worker argument `remote-worker.mjs` is only a marker.
  - Both are kept for wire and format compatibility.
