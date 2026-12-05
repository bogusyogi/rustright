# Installing a broker build (local only)

RustRight is private and has no CI (Adrian, 2026-10-17: "move it to private, no more ci allowed on it,
period"). Adrian, 2026-10-31: "the only way to build is through the gate, through the broker on mac and dell ... so always gate, on strict
exception outside the broker but still through the gate." So an installed build is always the gate's compile output, never a build of ours:
the staging scripts compile nothing and run no Cargo, clippy or tests. The four binaries they install (`rustright-broker`, `rustright`,
`rustright-watchdog` and `rustright-install`, dev profile) are the ones `rightkit-gate --to compile` built for the commit at HEAD of the host's primary checkout,
and a script refuses any bytes the gate's receipt for HEAD does not vouch for. The Mac bundle is Developer ID signed locally.

Order, per host (both hosts install the same commit):

1. Gate compile at the commit to install. From the RustRight primary checkout at that commit, run
   `node <rightkit-gate.mjs> --to compile`: the host's trusted gate entry (a request that skips it gets a broker error that names the path),
   through the broker on the Mac and on the Dell. Outside the broker only under a recorded exception of Adrian's
   (`.rightkit/broker-exceptions.json`, `--no-broker <id>`), still through the gate. It builds the commit at HEAD, never the working tree.
   Class A runs first, then the compile stage's scans, the Rust tests among them: a green compile is the check and test gate for this commit, so
   there is no separate local run. It writes `<git common dir>/rightkit-gate/receipts/<HEAD>.json`. Run nothing that writes to the build output afterwards
   (a build, a test run, a gate run for another commit): the staging script refuses, and the fix is to run the gate compile for HEAD again.
2. Mac: from a desktop session (codesign needs the unlocked login keychain), run
   `tools/install/mac-local-stage.sh <scratch dir>`. The checkout must be clean. It checks the gate receipt for HEAD, copies the four binaries
   out of the gate's output, bundles, signs (team `6KLGD3LLKF`, identifier `dev.rightkit.rustright-broker` for the bundle; the watchdog is signed
   loose, outside the bundle, with the same identity, the hardened runtime and its own identifier `dev.rightkit.rustright-watchdog`), stages, approves, rehearses and
   writes the cutover script `<scratch dir>/mac-cutover-<sha7>.sh`.
3. Windows: in `D:\Claude\rustright` at the same commit, from an ordinary, unelevated shell (no step needs elevation: 0edd2b20, ee644df9), run
   `pwsh -NoProfile -NonInteractive -File tools\install\xps-stage.ps1 [-Scratch <dir>]` (default `D:\scratch\rustright-install`). It checks the gate
   receipt for HEAD, copies the four exes into `<Scratch>\activate-<sha7>`, Authenticode signs them, clones HEAD to `<Scratch>\src-<sha7>`, stages, approves and writes
   `<Scratch>\xps-cutover-<sha7>.ps1`. Commit and version come from HEAD, never from the script.
4. Run the cutover script without `--apply` (Windows: without `-Apply`) and read the `drain:` line (it says which drain path `--apply` will take, below); then with `--apply` (`-Apply`), detached.
5. Read back with `mac-verify.sh` or `xps-verify.ps1`, then announce.

A script refuses, and builds nothing, when the gate has not compiled HEAD or the output is no longer the one it recorded. There is no fallback
to a build of our own.

## No Node for the install path

`post-cutover`, `gate-output` and `trusted-gate` are `rustright-install` subcommands (they were `tools/install/*.mjs` scripts, with the same arguments, output and exit statuses), so the install needs no Node on `PATH`. What still runs Node is RightKit's: the gate itself (step 1), the Mac signing agent shim over ssh (`codesign-shim.mjs`), the Windows signer (`sign-windows.mjs`), and `pnpm`, which `trusted-gate` runs. The pin record the cutover rotation writes is written by `rustright-install` itself (`broker_pins.rs`, the bytes the gate's `enrollBrokerPins` writes), not by importing `broker-pins.mjs` from the trusted gate.

## Around every cutover (`rustright-install post-cutover`)

Three things went wrong by hand on 2026-11-03: the gate pin was rotated 15 minutes after the Mac cutover (every Mac gate rejected the new broker's receipts meanwhile), a cutover ran under live gate runs of other chats, and stuck snapshot leases were found one at a time. `rustright-install post-cutover` makes each a step:

- **Before step 4:** `rustright-install post-cutover before --client <the installed rustright: <data root>\agent-bin\rustright or rustright.cmd> [--managed-root <dir>]`. It prints the broker's jobs and build owners, and the gates' own build-ownership records (`<managed root>/build-ownership/<repository key>/owner.json`). It exits 3 while either exists: a gate holds its record from before its snapshot sync to its clean release, so one syncing, running Class A or between broker jobs has a record and no broker job. A record whose gate process is gone was not released cleanly and is judged by hand. Tell those chats, then rerun with `--allow-owners`.
- **Right after the cutover commits, in the same script (both `mac-cutover-<sha7>.sh` and, since 17 November, `xps-cutover-<sha7>.ps1` run it themselves under `--apply` / `-Apply`; exit 7 from either means the broker is installed and only the pin is not rotated):** `rustright-install post-cutover after --platform <darwin|win32> --data-root <managed data root> --control-root <control root> --apply` (`--gate-dir <trusted gate package dir>`, which the Node script needed, is still accepted and no longer read). It exits 4 when the pin is stale and `--apply` was not given, and 5 when it lists stale leases. It rotates the host's gate pin (`<data root>/pins/broker-<platform>.json`) to the installed broker's digest from the install readback (the gate's own `enrollBrokerPins`, same key), then lists every snapshot lease whose recorded process is gone. Without `--apply` it only reports.
- A stale lease is reported, never completed by the script: completing one is a decision made with the process list and the open files of its snapshot in hand (see the 2026-11-03 repairs in docs/BROKER-CONTRACT.md item 19 notes).

## What the staging scripts check (`rustright-install gate-output`)

Both scripts call `rustright-install gate-output --repo <checkout> --bins rustright-broker,rustright,rustright-watchdog,rustright-install --copy-to <dir>`, which
exits 0 only when, in `<git common dir>/rightkit-gate/receipts/<HEAD>.json`:

- `schema` is `rightkit.gate-receipt/1`, `commit` is HEAD, `app` is `.` and `binding.tree` is HEAD's tree;
- `stages.check.ok` and `stages.compile.ok` are true, and `stages.compile.snapshot` is not `intactAfter: false` and names HEAD's tree;
- `stages.compile.outputs` (`dirs`, `entries`, `digest`, `truncated`, `key`) is complete and still stands, the gate's own reuse test: `key` equals the key of the
  running environment (no `CARGO_*` profile or target variables, `RUSTFLAGS` or `RUSTC*` that the gate did not run with), and a fresh census of every recorded
  directory (relative path and size of every file) equals `digest` and `entries`;
- each binary is exactly one file `<recorded dir>/debug/<name>` (`.exe` on Windows). A binary the compile stage did not build is a refusal that names it.
- when the gate could not complete the census (`truncated`, e.g. a broker target past the entry limit), each binary instead needs exactly one
  `outputs.binaries` row (`dir`, `name`, `size`, `sha256`) in a recorded directory, with `outputs.binariesOf` `built-bin-targets/1` (rightkit-gate 0.6.20+; a package with no integration test gets no row), and its sha256 must equal the file before
  and after the copy. A truncated receipt without the rows (an older gate) is refused (#209 item 5).

The receipt records that census, not a digest per binary, so the script hashes each binary itself after the census passed, copies it to a private
folder, hashes the copy, and takes the census again: nothing written to the output in between can reach what is signed and staged. The Mac script then
compares the three executables inside the bundle and the loose watchdog with those digests before it signs anything. A missing watchdog binary is a refusal like
any other: a receipt has to vouch for it. When HEAD's compile answered the watchdog from cache (no row, N8), the receipt of the earlier compile that built it
vouches instead, but only when no input the compiler recorded for it (its dep-info and that of every workspace crate it depends on) and no build file changed
since; the output then carries `vouched.<name>=<commit>` (BROKER-CONTRACT GB-110). Otherwise the stage stops. Read-only dry run, no copy:
`rustright-install gate-output --repo <checkout> --bins rustright-broker,rustright,rustright-watchdog,rustright-install`.

The two staging scripts run it with the `rustright-install` from the gate's own compile output for HEAD (the receipt names its path), because nothing is installed yet on
a first run; `gate-output` proves that file against the receipt like the other three binaries, and everything signed and staged comes from its copy. Set
`RUSTRIGHT_INSTALL` to the path of another `rustright-install` (an earlier verified install) to run the check with that one instead.

Files:

- `rustright-install gate-output`: finds the gate's compile output for HEAD and proves it against the receipt (above).
- `mac-local-stage.sh`: the Mac stage from the gate's compile output; writes `mac-cutover-<sha7>.sh`.
- `xps-stage.ps1`: the Dell stage from the gate's compile output; writes `xps-cutover-<sha7>.ps1` (`-Apply`, `-ConfigNext <absolute file>`).
- `mac-cutover-example.sh`: the Mac cutover command; pass `--apply` to run it for real.
- `mac-armed-example.sh`, `xps-armed-example.sh`: wait until the host has nothing in flight, then cut over.
- `mac-verify.sh`, `xps-verify.ps1`: service state, version, one non-compiling job in a private workspace.
- `xps-cutover-example.ps1`: superseded by `xps-stage.ps1` and inert (it throws); kept as a record of the Windows arguments.

## Changing the shape of the config (`--config-next`)

When a pin in `config.json` changes shape (for example `buildRules.checkAdmission.trustedGate` gaining `treeSha256`), the running
broker refuses the new config and the new installer refuses the old one. Write the candidate config to a file and pass
`--config-next <absolute file>` to the cutover script (the Mac script passes extra arguments through; the Dell script takes `-ConfigNext <absolute file>`). The candidate is validated, the live
config only has to parse; after the old broker stops, the cutover saves the original bytes in its rollback journal and replaces
`config.json` atomically. Any failed cutover restores the original before the old broker restarts, a cutover killed before
`COMMITTED` is undone first by the next cutover (rerun it), and the saved original is deleted at `COMMITTED`. The candidate must keep
`unixSocket`/`windowsPipe`, `broker.externalRoot.path` and `broker.activationFencePath` as they are.

## No backup of the old runtime

Adrian, 2026-10-17: "when installing dev, old copy must never be backedup. we always have older dmgs to install."
`runtime.previous` exists only inside the cutover window: the swap renames `runtime` to `runtime.previous` and
`runtime.next` to `runtime`, so it is atomic and a failure can swap back. As soon as the fence is `COMMITTED` the
cutover removes `runtime.previous` (on the first cutover that is the old runtime moved from the control root or the
legacy `runtime-<digest>`), and any `runtime.failed` an earlier failed cutover kept. A removal failure is printed in
the receipt (`old runtime copies NOT fully removed ... NOTES`) and never fails a committed cutover; remove the
directory by hand. Staging keeps no backup either: a `runtime.next` left by an earlier stage is replaced in place.
To go back, install an older build. A failed cutover still rolls back from `runtime.previous` before it commits, and
keeps its refused candidate as `runtime.failed` for inspection until the next committed cutover removes it.

The health workspace must be a private repository (`cutright` here): the client refuses direct
Cargo in a CI-only repository.

## A cutover always completes (issue #102)

Adrian: a cutover always completes; a long job must not hold it, and queued work must not be lost. What the cutover does
with the drain depends on the **running** broker's `HANDSHAKE` capability `journal-v1`, and it prints which path it took
(a `cutover: drain path: ...` line while it waits, and `drain: ...` in the receipt):

- **`journal-v1` present** (the broker keeps a durable journal). The cutover sets the fence, and the broker enters hold
  mode: it accepts and journals new requests and starts nothing new. The cutover waits for the **running** jobs, the
  `DRAIN_STATUS` `running` count, up to W = `--cutover-grace-ms` (default `1800000`, 30 minutes; the broker has its own
  `bounds.cutoverGraceMs`). Queued work never blocks. Jobs still running at W do **not** refuse or roll back the cutover:
  it proceeds to stop, swap, start and the health check. An idempotent job still running is journaled and re-runs on the
  new broker. A non-idempotent one (run, install, publish, login) must not run twice: one still running at stop ends
  `INTERRUPTED` (never re-run). `--non-idempotent-grace-ms` (default `0`) adds an explicit extra wait for those. Resident apps are stopped, not waited for. Only a failed health check of the new broker rolls the
  cutover back (the old runtime is restored and restarted, and it re-runs the journal).
- **`journal-v1` absent** (the first cutover into this version, from a broker that cannot journal): the legacy drain. The
  broker, thin-request and client-run proofs are retried up to `--drain-timeout-ms` (default 0: one look), and a drain that is
  not clear by then refuses the cutover before anything is stopped. Pass `--drain-timeout-ms` (the example scripts do) to
  wait for the old broker's jobs.
- **No broker listening**: nothing is in flight; the legacy proofs run and pass.

`--cutover-grace-ms` has no effect on the legacy path, and `--drain-timeout-ms` none on the `journal-v1` path. The
`journal-v1` path gates on the broker's running count alone: thin-request markers and client-run leases do not hold it.
A dry run (no `--apply`) reads the broker once and prints the `drain:` line for the path it would take.

## A cutover hands every job to the new broker (interface item 22)

A running broker that advertises `handover-v1` is not drained and stopped. The host has two broker entries that alternate between cutovers (Mac: launchd `dev.rustright.broker` and `dev.rustright.broker.b`; Dell: scheduled tasks `RustRightBroker` and `RustRightBrokerB`), and `liveEntry` in `runtime-manifest.json` names the one the live runtime runs under (none: the first). `--label` and `--task-name` may name either; the installer aims at the live one.

1. The candidate is staged with the other entry as its `liveEntry`.
2. `HANDOVER` goes to the old broker: it admits nothing new, judges each running job (near: past half of its forecast, under 2 minutes from done, or, with no forecast, 5 minutes run; far: anything else), stops the far ones and the queued ones (journaled, any idempotency), keeps the near ones, writes `handover.json`, closes its listener, releases the broker singleton and answers `HANDOVER_READY`.
3. `runtime` is renamed to `runtime.previous` while the old broker still runs from it, and the candidate is swapped into `runtime`.
4. The candidate is probed at the fixed path, the other entry is written and started, and the new broker is proved by its handshake. `runtime.previous` is kept.
5. The new broker re-admits every journaled job except the ones a live old broker finishes, holds back from its token pool the tokens the old broker still uses, and, once the old broker has exited (it exits when its last job ends), removes the old entry and `runtime.previous`.

If the new broker fails, it is stopped, `RESUME` goes to the old broker's resume endpoint (`<endpoint>.resume`, or `<pipe>-resume`), which takes the singleton and the endpoint back and re-admits what it moved, and the fixed path is restored. A cutover refuses to start while the previous handover is still finishing (`handover.json` names a live broker). The first cutover into a version with `handover-v1` finds a broker without it and takes the drain path above.

`tools/install/mac-verify.sh`, `xps-verify.ps1` and the two stage scripts read the live entry from the manifest.

## The broker watchdog

`rustright-install cutover --apply` also registers `rustright-watchdog`, one pass every 60 seconds (its own 300 s restart cooldown spaces out restarts). Mac: a second LaunchAgent, `<broker label>.watchdog` (`dev.rustright.broker.watchdog.plist` beside the broker's), `StartInterval` 60, logging to `watchdog.stdout.log` and `watchdog.stderr.log` in the broker's log directory. Dell: a second scheduled task, `RustRightBrokerWatchdog`, repeating every minute with no end, as the same user (`InteractiveToken`, no stored password), started through `watchdog-launch.vbs` and `wscript.exe //B` so no console shows; the launcher and `rustright-watchdog-task.xml` are in the control root. The first pass comes after the broker's first heartbeat (Mac: one interval after the load; Dell: two minutes after registration).

- Before the cutover stops anything, a registered watchdog is stopped and disabled, so it cannot restart the broker being replaced. After `COMMITTED` it is registered again from the new runtime; after a failed cutover it is resumed as it was. A cutover process that dies in between leaves it disabled until the next cutover.
- The watchdog runs from `<runtime root>/runtime/rustright-watchdog` (`.exe` on the Dell). The cutover registers it only when that file is in the runtime, and prints `watchdog: ... not registered: ... is not in the installed runtime` when it is not. The staging scripts stage the watchdog with `rustright-install stage --watchdog-binary <file> --watchdog-sha256 <digest>` (the written cutover script passes the same pair), so the runtime manifest pins three executables (`brokerBinary`, `clientBinary`, `watchdogBinary`, each with its sha256 and size), `approve` records the watchdog digest in `approval.json`, and the cutover refuses a watchdog whose digest is not the approved one. The two flags come together or not at all. A manifest without a `watchdogBinary` entry (a runtime staged before the watchdog was pinned) still verifies and ships no watchdog, so a cutover from it registers none; an approval without a watchdog digest only accepts a cutover that passes no watchdog. The Mac watchdog is signed with its own identifier `dev.rightkit.rustright-watchdog` and sits loose in the runtime directory beside `rustright`, not inside `RustRight Broker.app`; the Dell watchdog is Authenticode signed with the other three exes.
- The install readback (`install-readback.json`) gains a `watchdog` object after the commit: `registered` (read back from `launchctl print` or `schtasks /Query`), `name`, `executable`, `intervalSecs`.
- `rustright-install uninstall --apply` stops and removes the watchdog before the broker.

## The rename to RustRight (issue #91) and the runtime root

The first install after the rename finds the host under the old names (`dev.rightkit.build-control-managed` or `RightKitManagedAgentBroker`) with its runtime under the control root. The same cutover
command, now written with the new names (`dev.rustright.broker` / `RustRightBroker`, pipe `\\.\pipe\rustright-broker`), moves only what no other tool shares:

- the **runtime** goes to its final path, a runtime root of its own: `~/Library/Application Support/RustRight/runtime` (Mac) and `D:\.rustright\runtime` (Windows), by rename on the same volume. The runtime that was under the control root becomes
  `runtime.previous` there for the swap, and a failed cutover moves it back. `runtime.next` sits beside `runtime`.
- the **service definition** is rewritten under the new label or task name, and the old one is removed after the new one is live.
- `rustright` is written into the control root's `agent-bin` and into the data root's `agent-bin` (the `PATH` entry). A `rightkit` forwarder an earlier install wrote is removed from either; nothing else in either is touched (`right-ctl` stays).

The ordinary cutover does not move the control and data roots; the managed-roots migration below does, only when you ask for it.
The runtime is already at its final path so the macOS grant never changes again.

### The managed-roots migration (`cutover --migrate-managed-roots`; Adrian, 2026-11-04)

"How can we leave it as rightkit when we moved the broker out of rightkit ... it should be under d/.rustright." The broker's and the installer's data leave `.rightkit-managed`; RightKit's gate data stays there.
The contract is `docs/contracts/managed-roots.md`. One cutover, inside the stop window, never by detection:

- Mac: `mac-local-stage.sh` writes `mac-migrate-managed-roots-<sha>.sh` beside the ordinary cutover script. Run it dry first (it prints the plan: every rename, the forwarding links, and every entry of `/Volumes/D/.rightkit-managed` that stays and why), then with `--apply`.
- Dell: `xps-stage.ps1 -MigrateManagedRoots` writes the cutover script; run it from an ELEVATED shell (the junction left at `D:\.rightkit-managed\agent-bin` must be made by an elevated process, or RedirectionGuard refuses to traverse it, rustright#9). Run it before `-SplitControlRoot`.
- Roots, new: Mac `--external-root /Volumes/D/.rustright --control-root "$HOME/Library/Application Support/RustRight/build-control"`; Windows `--external-root D:\.rustright` (`--control-root` the same, or `%LOCALAPPDATA%\RustRight\build-control` on a host already on the internal-drive layout). The old roots are the defaults; a lab names them with `--legacy-external-root` and `--legacy-control-root`.
- Steps: preflight (no link among the entries, no destination, one volume, no unfinished journal); journal and a copy of the old config written into the new data root; rename the control root (`RightKit/build-control` to `RustRight/build-control`, and the nested `rightkit-build-control` to `build-control`); rename each owned data entry (`rightkit-build-control` to `build-control`, `state`, `logs`, `receipts`, `snapshot-leases`, `snapshot-requests`, `attestation`, `tmp`, `agent-bin`, `agent-policy`, `zig`, `ownership-install`, `rk-canary`, `.rk-sweep-*`, `.rightkit-probe-*`), each verified by its entry count; leave `<gate root>/agent-bin` as a link to the new `agent-bin`; rewrite the config (`broker.gateRoot` is the old data root, where `snapshots` stay); activate as an ordinary cutover; mark the journal `committed`. A failure reverses every step by the journal and starts the old broker again. After a crash in the window, with the broker stopped: `rustright-install managed-roots-rollback --journal <data root>/managed-move-<stamp>.journal.json --apply`.
- `--migrate-roots` (a whole-root rename) is retired: it would carry RightKit's data with it.
- RightKit must adopt the contract's new fixtures before the gate can bind snapshots on a migrated host with its own resolver: `docs/results/2026-11-04-managed-roots-rightkit-change.md`.
`mac-local-stage.sh` and `xps-stage.ps1` stage into the runtime root and approve at the control root. Run `xps-stage.ps1` unelevated on the Dell; elevating it makes the source clone Administrator-owned, which git then refuses. The bundle id `dev.rightkit.rustright-broker` is unchanged, so the Mac keeps its Removable Volumes grant.
Until the cutover has run, the verify scripts address a runtime path that does not exist yet.

## Installing the trusted gate (`rustright-install trusted-gate`)

Since interface item 18 (2026-11-03) the broker holds no gate pin and a new gate release needs no cutover. The host gate
(`<managed root>/agent-bin/rightkit-host-gate`; `<managed root>` is RightKit's gate root, `.rightkit-managed`, whose `agent-bin` is a link to the broker's after the managed-roots migration) runs the newest `@rightkit/release` installed under `<managed root>/trusted-gates/`
(`trustedGate()` = `newestInstalledGate() ?? pinnedGate()`); `admission.trustedEntry` is read only when nothing is installed there,
and its presence marks a gate-managed host. Installing a version is RightKit's step, not the installer's. A version comes from a
published `@rightkit/release` (RightKit publishes only from CI after qualification), never from a checkout:

```bash
rustright-install trusted-gate --version <x.y.z> \
  --config "$HOME/Library/Application Support/RustRight/build-control/config.json" \
  --out /Volumes/D/scratch/rustright-install/config-next.json \
  --adapter-script rightkit-dispatch=<qualified RightKit commit's scripts/ci/rightkit-dispatch.mjs>
```

It fetches the version's registry tarball (`pnpm view` names the URL and the integrity, `curl` downloads it), refuses unless the tarball's integrity is the registry's, installs it with `pnpm add` without lifecycle scripts into
`<managed root>/trusted-gates/candidates/<sha256 of its file manifest>` (read-only, with `<name>.manifest.txt` beside it, and `trusted-gate-source.json` inside it recording the archive's npm integrity and sha256), and writes a candidate
config that changes only `admission.trustedEntry` and each named adapter's script pin (a digest-named, read-only copy under
`<data root>/agent-policy`, the broker's, `--data-root`). With `--from-run <id of the RightKit publish.yml run>` in place of a registry download, the candidate is staged from the archive that CI run packed, before the release is published (GB-102): the run, its sealed manifest and the archive's hash authenticate it, and `gh` must be signed in. The installed version is a candidate: the host gate lists only the digest-named folders directly
under `trusted-gates/`, so it is not in use. It becomes the trusted gate, in use from the next gate run, only through `promote` (GB-98, GATE-CONTRACT NN30 and NN31):

```bash
rustright-install trusted-gate promote --sealed <sha256 the install printed as "sealed"> \
  --receipt <contract-test-receipt.<host>.json written by gate-acceptance.mjs for that candidate on this host>
```

To see what `promote` would say without promoting, `rustright-install trusted-gate verify-receipt --sealed <sha256> --receipt <file>` runs every one of its checks, lists every problem at once (by section: `broker`, `gate`, `receipt`, `signedJobs`, `published`) and writes or moves nothing; it exits 0 when `promote` would accept the receipt and 1 when it would not. It works on any receipt, a failing run's included.

`promote` refuses unless the receipt is a `rightkit.contract-test-receipt/1` with a PASS verdict, written on this host (the host name comes from the installer's
build, not from an argument), for a candidate whose `gate.sealedSha256` is that folder, judged by the contract test the candidate ships (`runnerSha256`), by the contract text and budgets that list names, with every file of the test equal to the candidate's sealed copy, run on the broker installed and running on this host (the runtime on disk, the install record and the running broker's handshake must name one broker; no path is taken from an argument), reporting exactly the non-negotiables the candidate's `contract-nn.json` lists with every one passed, and no clause left unchecked without a
waiver by Adrian by name. It also refuses a candidate whose files are no longer the ones its manifest lists, and one whose archive is not what the registry serves for that version (a gate becomes trusted only as the published bytes). It keeps the receipt as
`trusted-gates/<sha256>.contract-test-receipt.json`. A gate that sat directly under `trusted-gates/` before this rule stays where it is. The candidate config is not needed for a
gate release and is not applied. It matters only when an adapter's script pin changes, and then goes with a cutover:
`mac-local-stage.sh … --config-next <candidate>` on the Mac, `xps-stage.ps1 -ConfigNext <candidate>` on the Dell (gate root
`D:\.rightkit-managed`, pass `--managed-root`). The live config is never edited by hand.
