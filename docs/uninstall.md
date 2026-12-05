# Uninstall RustRight broker

Scope: removes the RustRight broker service, its LaunchAgent or scheduled task, and the RightKit-owned agent shims, so plain `cargo` and `rustc` resolve to the real toolchain again. Tracks bogusyogi/rustright#58.

Source of truth: `crates/rustright-install/src/uninstall.rs` (plan and apply), `crates/rustright-install/src/main.rs` (`cmd_uninstall`, default paths), `crates/rustright-config/src/identity.rs` and `managed_roots.rs` (names and roots).

**Deletions are for Adrian to run.** Nothing in this document is to be executed by an agent or by a script without his go. The steps below are a plan to read and then run by hand.

## What uninstall does and does not do

`rustright-install uninstall` prints a PLAN unless `--apply` is given. Applying it does this, in order:

1. Refuses unless the drain proof is clear (no broker, thin, or client-run request in flight). A dry run shows `NOT CLEAR` if work is running.
2. Stops and disables the service:
   - macOS: `launchctl disable gui/<uid>/dev.rustright.broker`, then `launchctl bootout gui/<uid> <plist>`.
   - Windows: `schtasks /End /TN RustRightBroker`, then `schtasks /Delete /TN RustRightBroker /F`.
   - A service that is not loaded makes these commands fail; that is treated as the desired end state.
3. Removes the service definition file(s):
   - macOS: the plist.
   - Windows: `broker-launch.vbs` and `rustright-broker-task.xml` in the control root.
4. Removes only agent shims that carry the RightKit marker (see below). Foreign files in the shim directory are kept.
5. Removes data only with `--remove-data` (see below).

What uninstall does **not** do:

- It does not remove the runtime root (`runtime`, `runtime.next`, `runtime.previous`, `runtime.failed`). Those are removed by hand, if wanted.
- It does not remove `config.json`, `state`, `logs`, or caches unless `--remove-data` is passed.
- It does not write or revert shell profiles. RustRight tooling never writes them, so there is nothing to revert there. Removing the LaunchAgent removes the environment it carried.

## Paths and names (verified against source)

### macOS

| Item | Path or name | Source |
| --- | --- | --- |
| LaunchAgent label | `dev.rustright.broker` | `identity.rs` `LAUNCHD_LABEL` |
| LaunchAgent plist | `~/Library/LaunchAgents/dev.rustright.broker.plist` | issue #58; `--plist` argument |
| Runtime root | `~/Library/Application Support/RustRight/` holding `runtime/`, `runtime.next/`, `runtime.previous/`, `runtime.failed/` | `identity.rs` `default_runtime_root`; `cutover.rs` |
| Control root | `~/Library/Application Support/RustRight/build-control/` (holds `config.json`, `state/`, `logs/`, `broker.sock`, `agent-bin/`, `agent-policy/`); `.../RightKit/build-control/` on a host that has not run the managed-roots migration (after it, a link to the new one) | `managed_roots.rs` Darwin branch |
| Agent shims (control root) | `~/Library/Application Support/RustRight/build-control/agent-bin/` | `managed_roots.rs` `agent_bin` |
| Agent shims (data root, the `PATH` entry) | `/Volumes/D/.rustright/agent-bin/`; `/Volumes/D/.rightkit-managed/agent-bin/` is a link to it after the managed-roots migration, a real directory before | issue #58; `managed_roots.rs` `shared_agent_bin`, `forwarded_agent_bin` |
| Shim marker | `rightkit.build-control.agent-shims.install.v1` | `bootstrap.rs` `SHIM_MARKER` |
| Shim ownership manifest | `.rightkit-managed-agent-shims.json` in the shim directory | `bootstrap.rs` `SHIM_MANIFEST` |
| Data root | `/Volumes/D/.rustright/` (`/Volumes/D/.rightkit-managed/` before the managed-roots migration; afterwards that is RightKit's gate root and is not RustRight's to remove) | `identity.rs` `renamed` / `legacy` data root |
| Signing agent (not removed) | `~/Library/Application Support/Orthic Labs/shared/signing-agent` | `managed_roots.rs`; shared, not RustRight-owned |

### Windows

| Item | Path or name | Source |
| --- | --- | --- |
| Scheduled task | `RustRightBroker` | `identity.rs` `WINDOWS_TASK_NAME`; `task.rs` `DEFAULT_TASK_NAME` |
| Launcher | `D:\.rustright\broker-launch.vbs` (in the control root; `D:\.rightkit-managed\` before the managed-roots migration) | `task.rs` `LAUNCHER_FILE`; `main.rs` |
| Task definition | `D:\.rustright\rustright-broker-task.xml` (in the control root; `D:\.rightkit-managed\` before the managed-roots migration) | `task.rs` `TASK_XML_FILE` |
| Runtime root | `D:\.rustright\` holding `runtime\`, `runtime.next\`, `runtime.previous\`, `runtime.failed\` | `identity.rs` `default_runtime_root` |
| Control root | `%LOCALAPPDATA%\RustRight\build-control\` by default (`WindowsControlDefault::LocalAppData`; `...\RightKit\build-control` before the managed-roots migration); the data root `D:\.rustright\` (`D:\.rightkit-managed\` before the migration) on a host not yet migrated (#54) | `managed_roots.rs` |
| Agent shims | `D:\.rustright\agent-bin\`; `D:\.rightkit-managed\agent-bin\` is a junction to it after the managed-roots migration | issue #58; `managed_roots.rs` `agent_bin` |
| Shim ownership manifest | `.rightkit-managed-agent-shims.json` in the shim directory | `bootstrap.rs` |

Windows control root caveat: the default is `LocalAppData` (`%LOCALAPPDATA%\RustRight\build-control`), but a host not yet migrated (#54) still has its control root equal to the data root (`D:\.rustright`, or `D:\.rightkit-managed` before the managed-roots migration), where the launcher and task XML are. Read the host's installed config (`broker.controlRoot`) before running anything.

## Warnings

- **`--remove-data` removes the whole control root.** `plan_uninstall` adds `control_root` itself to the data paths, plus `data_root/build-control` (`rightkit-build-control` before the managed-roots migration) and `data_root/receipts`. On Windows with the default `Legacy` control root, the control root is `D:\.rustright`, which is also the data root (and the runtime root). `--remove-data` there deletes the caches and artifacts in that tree too. Do not pass `--remove-data` on Windows unless the caches are disposable.
- **The shim directories are separate.** `uninstall` scans one `--agent-bin` directory (default: `<control-root>/agent-bin`). On macOS the legacy `/Volumes/D/.rightkit-managed/agent-bin` is not covered by the default. Pass it with `--agent-bin` in a second run, or clean it by hand after checking the marker.
- **Pass `--uid` and `--label` on macOS.** Without `--uid` the domain falls back to `system`, which is not the LaunchAgent's domain. Without `--plist` the path defaults to `/dev/null`.

## Keep versus remove

Keep by default (not touched by uninstall without `--remove-data`):

- Runtime root generations: `runtime.previous` (rollback), `runtime.failed` (refused candidate), and any legacy `runtime-<digest>` directories left for the retention collector.
- Control root contents: `config.json`, `state/`, `logs/`, `agent-policy/`.
- Data root caches and artifacts: `artifacts/`, `scratch/`, `tmp/`, compiler and target caches, and everything under `/Volumes/D/.rustright` (macOS) other than the shim directory. `/Volumes/D/.rightkit-managed` is RightKit's gate root after the managed-roots migration: RustRight's uninstall never touches it, and it holds the forwarding link to the shim directory.
- Shared signing agent on macOS.

Remove (by hand, after the uninstall apply):

- The runtime root directories `runtime`, `runtime.next`, `runtime.previous`, `runtime.failed` (macOS `~/Library/Application Support/RustRight/`, Windows `D:\.rustright\`), if no rollback is wanted.
- Any shim that still carries the marker in a shim directory the command did not scan.

Only the owner of the host decides whether to remove data (`--remove-data`) or the runtime root.

## Procedure

Run each step on the host, from a terminal. Replace the placeholders. Do not run the `--apply` step until the dry run is reviewed.

### macOS

1. Confirm no work is running. Dry run (prints PLAN, changes nothing):

   ```
   rustright-install uninstall --platform darwin --control-root "$HOME/Library/Application Support/RustRight/build-control" --data-root /Volumes/D/.rustright --home "$HOME" --plist "$HOME/Library/LaunchAgents/dev.rustright.broker.plist" --uid <uid> --label dev.rustright.broker --agent-bin "$HOME/Library/Application Support/RustRight/build-control/agent-bin"
   ```

   The plan must say `drain clear`. Note the flag names are taken from `cmd_uninstall`; confirm the binary's `--help` before running.

2. Apply, only with Adrian's go: add `--apply`.
3. Repeat with `--agent-bin /Volumes/D/.rustright/agent-bin` if shims were installed there (`/Volumes/D/.rightkit-managed/agent-bin` reaches the same directory through its link; on a host that has not run the managed-roots migration it is the real one).
4. Remove the runtime root by hand if no rollback is wanted: `~/Library/Application Support/RustRight/`.
5. Verify: `launchctl print gui/<uid>/dev.rustright.broker` reports the service is not loaded; `command -v cargo` and `command -v rustc` resolve outside the shim directories.

### Windows (elevated shell)

1. Dry run:

   ```
   rustright-install uninstall --platform win32 --control-root D:\.rustright --data-root D:\.rustright --home C:\Users\<user> --task-name RustRightBroker --agent-bin D:\.rustright\agent-bin
   ```

   Add `--remove-data` only after reading the warning above. Its absence keeps all caches.
2. Apply, only with Adrian's go: add `--apply`. Run elevated, as the scheduled task was registered elevated.
3. Remove the runtime root by hand if no rollback is wanted: `D:\.rustright\`.
4. Verify: `schtasks /Query /TN RustRightBroker` reports the task does not exist; `where cargo` and `where rustc` resolve to the real toolchain, not `D:\.rustright\agent-bin` (or `D:\.rightkit-managed\agent-bin`, its forwarding junction).

## Not verified

- The issue's acceptance criterion says "a tested uninstall on each host". No test run was done for this document. The uninstall unit tests in `uninstall.rs` use fake commands and temp directories only; they do not cover a real host.
- The PATH claim (that removing the LaunchAgent restores the caller's PATH) is taken from the module doc comment, not observed on a host. Whether `agent-bin` was added to a user PATH by hand is unknown; check the user's environment.
- The exact `rustright-install` binary name and its flag set were read from `main.rs` and the module header, not from a running `--help`.
- Behaviour of retained `runtime-<digest>` directories left by an earlier layout is left to the retention collector; not checked here.
