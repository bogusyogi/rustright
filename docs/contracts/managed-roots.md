# Contract: managed root resolution

Owners: the contract and fixtures belong to RustRight; `rightkit/packages/release/managed-roots.mjs` belongs to RightKit (imported by `right-release` and the Node broker). Neither imports the other. Both must pass [`managed-roots.fixtures.json`](managed-roots.fixtures.json) (schema `rustright.managed-roots.fixtures.v2`).

Implementations: `rustright-config::managed_roots` (Rust), `release/managed-roots.mjs` (JS). What RightKit's side must change is listed in [`docs/results/2026-11-04-managed-roots-rightkit-change.md`](../results/2026-11-04-managed-roots-rightkit-change.md).

**Decision (Adrian, 2026-11-04):** "how can we leave it as rightkit when we moved the broker out of rightkit … it should be under d/.rustright". The broker's and the installer's data leave `.rightkit-managed`. RightKit's gate data stays RightKit's, under a root of its own that RightKit renames later.

## The layout

| Root | macOS | Windows | Owner |
|---|---|---|---|
| **data root** (RustRight's) | `/Volumes/D/.rustright` | `D:\.rustright` | the broker and the installer |
| **control root** | `~/Library/Application Support/RustRight/build-control` | `%LOCALAPPDATA%\RustRight\build-control` (#54); the data root on a host not yet on the internal-drive layout | the broker and the installer |
| **runtime root** | `~/Library/Application Support/RustRight` | `%LOCALAPPDATA%\RustRight` (`D:\.rustright` until #54 migrates the host) | the installer |
| **gate root** (RightKit's) | `/Volumes/D/.rightkit-managed` | `D:\.rightkit-managed` | RightKit |

The **data root** holds everything the broker and the installer own:

- `build-control` (renamed from `rightkit-build-control`): targets, compiler cache, `ws`, `global`, `receipts`, `trash`, `queued`, `qualify`, logs and events;
- `state`, `logs`, `receipts`;
- `snapshot-leases`, `snapshot-requests`;
- `attestation`, `tmp`, the data-root probe files (`.rightkit-probe-*`), the sweep holding names (`.rk-sweep-*`), the Dell canary `rk-canary`;
- `agent-bin`, `agent-policy`, `zig`, `ownership-install`;
- on a host whose control root is its data root (Windows before #54): the control files too (`config.json` and its backups, `approval.json`, the launcher and task XML, the watchdog's launcher, task XML and cooldown file, `health.json`, `install-readback.json`, the old `state.db*`).

The **gate root** holds RightKit's: `snapshots`, `build-ownership`, `pins`, `scan-tools`, `trusted-gates`, `checkers`, `credential-provider`, `qa-runners`, `build-helper-trace`, `runs`, and with them `artifacts` (see the open question below). The broker finds snapshots there: `<gateRoot>/snapshots/<key>` is what snapshot binding checks, and `<gateRoot>` is the volume it compares the snapshot's against. Every other entry of the old `.rightkit-managed` (`legion-*`, `mailright-*`, `viewright-*`, retired `checked-trees`, `source-freeze`, `remote-*`, and the rest) is another app's or retired: untouched, and listed in the migration's plan.

The runtime already lives at its final path (`D:\.rustright\runtime` on the Dell, `~/Library/Application Support/RustRight/runtime` on the Mac) and stays there.

**Open question for Adrian: `artifacts` and `runs`.** The list above puts `artifacts` with RustRight and `runs` with RightKit. Both are created by one piece of code, `rustright storage` (`rustright-state::storage`), under one root (`managed_root/runs/<app>`, `managed_root/artifacts/<app>`), and that root is the app storage root the clients name with `RUSTRIGHT_MANAGED_ROOT`. Moving only `artifacts` would strand its retention. Until Adrian answers, both stay in the gate root, which is also the storage root's default (`rustright_config::storage_root`).

## Inputs

`platform` (`darwin`, `win32`, other), `home`, environment, optional explicit `controlRoot` / `dataRoot` / `gateRoot`, `windowsControlDefault` (`legacy` | `localappdata`; the default is `localappdata`, #54), and `layout` (`rustright` | `legacy`; the default is `rustright`).

`layout: legacy` is the layout before the migration: one data root `.rightkit-managed` for everything, the control root under `RightKit`, the build directory `rightkit-build-control`. It exists so a host that has not migrated keeps working (see "Fallback").

## Rules

1. **Data root:** explicit `dataRoot`, else the first non-empty of `DATA_ROOT`, `MANAGED_ROOT`, `EXTERNAL_ROOT` (each as `RUSTRIGHT_<name>`, then the legacy `RIGHTKIT_<name>`), else the platform default. Layout `rustright`: `/Volumes/D/.rustright` on darwin, `D:\.rustright` on win32, and on every other platform (Linux) the account's own state directory `<home>/.local/state/rustright` (no `XDG_STATE_HOME`; an unknown, empty `home` gives the relative `.local/state/rustright`). Layout `legacy`: `/Volumes/D/.rightkit-managed`, `D:\.rightkit-managed`, `<home>/.local/state/rightkit`. A host that is neither Mac nor Windows never defaults to the Mac volume.
2. **Gate root:** layout `legacy`: the data root (one root). Layout `rustright`: explicit `gateRoot`, else non-empty `GATE_ROOT` (`RUSTRIGHT_GATE_ROOT`, then `RIGHTKIT_GATE_ROOT`), else the data root **when one was named** (a lab or a test names one root for everything), else RightKit's own default: `/Volumes/D/.rightkit-managed`, `D:\.rightkit-managed`, `<home>/.local/state/rightkit`. `legacyRoot` in the output stays `/Volumes/D/.rightkit-managed` (`D:\.rightkit-managed` on Windows) on every platform: it is the pinned pre-rename name, not a default.
3. **Control root:** explicit `controlRoot`, else non-empty `CONTROL_ROOT` (`RUSTRIGHT_`, then `RIGHTKIT_`), else the platform default:
   - darwin: `<home>/Library/Application Support/RustRight/build-control` (`.../RightKit/build-control` on layout `legacy`)
   - win32, `localappdata` (the default): `<LOCALAPPDATA or home\AppData\Local>\RustRight\build-control` (`...\RightKit\build-control` on layout `legacy`)
   - win32, `legacy` (explicit only, a host not yet on the internal-drive layout): the data root
   - other: the data root
4. **Derived paths** under the control root: `runtime` (the one fixed live runtime directory; the JSON key stays `runtimeCurrent` for compatibility; no `runtime-current` link and no `runtime-<digest>` folder, decided by Adrian, 2026-10-17: no new id, no new folder; siblings `runtime.next`, `runtime.previous`, `runtime.failed` are installer-owned), `config.json`, `logs`, `agent-bin`, `agent-policy`, `ownership-install`, `signing-agent`; `broker.sock` on non-Windows (`null` on Windows). darwin `signingAgent` is `<home>/Library/Application Support/Orthic Labs/shared/signing-agent`. On win32 `agentBin` is `<data root>\agent-bin`, where agents' PATH and the broker's job PATH name it.
5. **Derived paths** under the data and gate roots: `buildControl` is `<data root>/build-control` (`<data root>/rightkit-build-control` on layout `legacy`); `sharedAgentBin` is `<data root>/agent-bin`, the agent directory the broker puts first on every job's PATH; `forwardedAgentBin` is `<gate root>/agent-bin`, the pre-migration PATH entry every app still names.
6. Empty environment values are treated as unset.

## The build directory name

The broker's data directory is `build-control` in the data root (and, nested, in a control root that is its own directory: `<control root>/build-control` holds `state`, `global/active`, `global/runs`). Before the migration it was `rightkit-build-control`. Every implementation that opens it names it through one function (`rustright_core::layout::build_leaf`): `build-control` when it exists or when neither exists, else `rightkit-build-control` while only that exists. The migration renames it in one step, so a root never holds both.

## Fallback: a host that has not migrated

The fixtures are pure: a resolution never reads the file system. The Rust implementation adds the fallback outside them: `RootOptions::from_process` calls `detect_layout`, which picks `layout: legacy` when `<data root>/build-control` is absent and `<legacy data root>/rightkit-build-control` exists, and `layout: rustright` otherwise. A host that has not run the migration resolves every old path and nothing is stranded; a fresh host starts on the new layout. The broker never takes its roots from this: its config declares `broker.externalRoot`, `broker.controlRoot` and `broker.gateRoot`. An installed broker keeps working on the old layout until its host migrates, and `broker.gateRoot` absent means the gate shares the data root.

Client root discovery (`managed_control_candidates`) tries both layouts, the RustRight roots first, so a client on either side of the migration finds the broker.

## Windows control-root default

(#54) Adrian, 2026-11-02: every app is installed on the internal drive, the broker included; only build data stays on `D:`. The Windows default is therefore `localappdata`, and `legacy` (the data root, where the live XPS broker still keeps its control state) is selectable only by an explicit option. Rust and JS flip together:

1. Rust default and JS default are `localappdata`; both implementations run every fixture case.
2. A host migrates its control state (config, runtime, logs, policy, attestation, ownership state, signing agent; `agent-bin` stays on the data root) from the data root to the control root at its next approved cutover; build data (`ws`, sccache, cargo home, checked trees) stays under the data root.
3. The Windows lead activates and verifies.

The control root is `%LOCALAPPDATA%\RustRight\build-control` since 2026-11-04 (it was `...\RightKit\build-control`): a host that already split renames it in the managed-roots migration below.

A broker never takes its control root from this default: its config declares `broker.controlRoot`, else it is the config's external root (`config.rs`; `broker.rs` `roots_options`), so an installed broker keeps working until its host migrates.

## The managed-roots migration (`rustright-install cutover --migrate-managed-roots`)

Implemented in `crates/rustright-install/src/managed_move.rs`, wired through `layout::MigrationPlan::managed` and `cutover::run_migrating_cutover`. It runs inside the cutover's stop window, never by detection, after the old broker is drained and stopped. `--migrate-roots` (rename a whole root) is retired: it would carry RightKit's data with it.

Invocation: `--external-root` and `--control-root` name the new roots (`/Volumes/D/.rustright` and `~/Library/Application Support/RustRight/build-control`; `D:\.rustright` and, on a host already on the internal-drive layout, `%LOCALAPPDATA%\RustRight\build-control`). The old roots are the defaults of layout `legacy`; `--legacy-external-root` and `--legacy-control-root` name others (a lab). The service keeps its name, label, plist and endpoint.

Steps (every rename is on one volume, atomic, never a copy; a cross-volume move is refused before the stop):

1. **Preflight, read-only, before anything stops** (and again inside the window): every entry to move is a real entry (a link among them refuses), no destination exists, no journal of an earlier run is still `applying`, the old and new roots are separate, and old and new are on one volume. The plan lists every rename, the forwarding links and every entry that stays and why (RightKit gate data, retired classes, other apps' leftovers). On Windows it also requires an elevated process (RedirectionGuard, rustright#9).
2. **Journal.** A copy of the old config and a journal `managed-move-<stamp>.journal.json` are written into the new data root before the first rename; the journal is written again after every step (`applying`, then `committed` or `rolled-back`) and lists each step with its `from`, `to` and `done`.
3. **Control root** (a host whose control root is its own directory): rename the whole directory, `RightKit/build-control` to `RustRight/build-control`, then rename the nested `rightkit-build-control` inside it to `build-control`.
4. **Data entries:** rename each owned entry of the old data root to the new one: `rightkit-build-control` to `build-control`, `state`, `logs`, `receipts`, `snapshot-leases`, `snapshot-requests`, `attestation`, `tmp`, `agent-bin`, `agent-policy`, `zig`, `ownership-install`, `rk-canary`, `.rk-sweep-*`, `.rightkit-probe-*`; and, on a one-root host, the control files. Each directory is verified by its top-level entry count before and after and by the old name being gone.
5. **Forwarding** (see below): a link at `<gate root>/agent-bin` to `<data root>/agent-bin`, and a link at the old control root to the new one.
6. **Config rewrite:** every path that names a moved entry is rebased (`rightkit-build-control` becomes `build-control`); `broker.externalRoot.path` becomes the new data root; **`broker.gateRoot` is set to the old data root** (where `snapshots` stay); `broker.controlRoot` (when stated) becomes the new control root; the endpoint is set. Paths that name entries that stay (`trusted-gates`, `snapshots`) stay.
7. **Activation:** the ordinary one. The service definition (macOS plist; Windows launcher and task XML) is written under the new roots and, on Windows, the task is registered again from it; the new broker is started, probed and read back.
8. **Commit:** the journal is marked `committed`, the links are checked, the receipt lists every rename and link. Nothing is deleted.
9. **Failure at any point after the stop:** every step is reversed by the journal (links first), the config bytes are restored, the old definition is registered again and the old broker starts from its own paths. After a crash in the window, `rustright-install managed-roots-rollback --journal P --apply` (broker stopped) does the same from the journal and puts the config copy back.

A second run on a migrated host changes nothing (nothing left to move, the new build directory present).

### Forwarding for `agent-bin`

Every app's PATH names `<gate root>/agent-bin` (`/Volumes/D/.rightkit-managed/agent-bin`, `D:\.rightkit-managed\agent-bin`). After the migration that path is a **directory link** to the new `agent-bin` (a symlink on macOS, a junction on Windows).

Why a link and not shim files: the directory is shared. `rustright`, the tool shims and `right-ctl` and other tools' own entries live in it, and other apps write into it. A link keeps one set of entries; a directory of forwarding shim files would fork the namespace, and every entry any app adds later would have to be mirrored by hand. Why it is safe: the broker never reads through the link. It resolves `agent-bin` (job PATH), `snapshots`, `snapshot-leases` and `snapshot-requests` from its own config's roots, where its `is_link` checks (`snapshot.rs`, `snapshot_grants.rs`, the lease directory) see real directories. Nothing the broker checks sits behind a link, and `snapshots` and the other checked directories are never forwarded. A trampoline is still refused in either name (`trampoline::managed_directories` lists both). On Windows the junction must be made by an elevated process or RedirectionGuard refuses to traverse it (rustright#9); the migration refuses to start otherwise.

The old control root also keeps a link (macOS; Windows hosts on the internal-drive layout), so a hook that still names `agent-policy` there keeps working. `snapshot-requests` is not forwarded on a one-root host: the gate (RightKit) writes its carriers at the new path from the day it adopts this contract; until then it fails loudly, never silently.

## Changing the contract

Edit the rules here, regenerate the cases (the `legacy layout:` cases from the JS implementation, the `rustright layout:` cases from this contract), and land the Rust and JS changes against the same fixture revision. A fixture failure on either side blocks the change.

## Runtime root (not part of the shared fixtures)

The installer's live runtime does not sit in the control root. It sits at its final RustRight path, in a runtime root of its own (`rustright_config::ManagedRoots::runtime_root`, with `live_runtime` = `<runtime root>/runtime`): explicit `runtimeRoot` option, else non-empty `RUSTRIGHT_RUNTIME_ROOT`, else `<home>/Library/Application Support/RustRight` (darwin) or `<LOCALAPPDATA or home\AppData\Local>\RustRight` (win32), else the control root (other platforms). `runtimeCurrent` keeps its shared meaning, `<control root>/runtime`, which is where a host not yet cut over still has its runtime; the JS implementation has no runtime root and the fixtures do not carry one.
`runtime.next`, `runtime.previous` and `runtime.failed` and the rollback journal are in the runtime root too.

The runtime is already at its final path so the macOS grant never changes again. On Windows the pre-migration runtime root is `D:\.rustright` (`identity::legacy::WINDOWS_RUNTIME_ROOT`): the new data root is the same directory, and the migration renames each data entry into it beside the runtime entries (a name in both refuses before the stop).
